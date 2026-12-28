#!/usr/bin/env python3
"""Does `hobb admit` help when many agents start at once?

A starts N simulated agents at once. B starts the same N, but each asks
`hobb admit` first: it retries after retry_ms, starts anyway after a
deadline, and releases its lease once it is up. Pairs run AB, BA, AB, ...
An agent is a CPU burst plus touched memory, then small steady steps. No AI
calls and no network. Linux only (it reads /proc).

An agent stays alive, holding its memory, until every agent of the run is up,
as a real one would: the queue must not lower the peak by letting the first
agents leave before the last arrive.

  bench/admit.py HOBB [--pairs 6] [--out admit-bench.json] [--quick]
"""
import argparse, json, math, os, platform, shutil, signal, statistics, subprocess, sys, tempfile, threading, time

MIN_PAIRS = 6
INTERPRETER_MB = 25      # what an agent holds besides what it is told to touch
MEMORY_SHARE = 0.40      # of MemAvailable at the start, for all agents together
MIN_AVAILABLE_MB = 2048  # admit itself waits below 1536 MB
BUSY = {"cpu_some_avg10": 20.0, "cpu_some_avg60": 30.0, "mem_full_avg10": 1.0}
BUSY_LOAD = 0.75         # load per CPU, checked before the first run only
PROBE_EVERY = 0.1
PROBE_TIMEOUT = 10.0

# name, label, whether a run with unfinished agents counts as worse whatever it measured
METRICS = [
    ("all_done_s", "all agents done, s", True),
    ("ready_median_s", "start to ready, median agent, s", True),
    ("ready_worst_s", "start to ready, worst agent, s", True),
    ("wait_median_s", "wait incl. queue, median agent, s", True),
    ("wait_worst_s", "wait incl. queue, worst agent, s", True),
    ("probe_p50_ms", "git status p50, ms", True),
    ("probe_worst_ms", "git status worst, ms", True),
    ("peak_mem_mb", "peak memory of the agents, MB", True),
    ("cpu_stall_ms", "CPU pressure, whole machine, stalled ms", True),
    ("mem_stall_ms", "memory pressure, whole machine, stalled ms", True),
    ("oom_kills", "out-of-memory kills (machine)", False),
    ("unfinished", "agents that did not finish", False),
]

# argv: cpu seconds, MB, steps, step interval, step CPU seconds, longest life
AGENT = """
import os,signal,sys,time
cpu,mb,steps,every,step,life=float(sys.argv[1]),int(sys.argv[2]),int(sys.argv[3]),float(sys.argv[4]),float(sys.argv[5]),int(sys.argv[6])
signal.alarm(life)
def burn(s):
    end=time.process_time()+s
    while time.process_time()<end: sum(range(2000))
buf=bytearray(mb<<20)
pages=len(range(0,len(buf),4096))
buf[::4096]=b'x'*pages
burn(cpu)
print('ready',flush=True)
parent=os.getppid()
for n in range(steps):
    time.sleep(every)
    if os.getppid()!=parent: sys.exit(1)
    for i in range(n%16*4096,len(buf),16*4096): buf[i]=n&255
    burn(step)
sys.stdin.read()
"""


# --- pure parts -----------------------------------------------------------

def pair_order(pairs):
    return [("A", "B") if i % 2 == 0 else ("B", "A") for i in range(pairs)]


def memory_budget(available_mb, agents, mem_mb=None):
    """MB each agent touches; ValueError when the agents would not fit the share."""
    room = int(available_mb * MEMORY_SHARE)
    if mem_mb is None:
        mem_mb = min(200, room // agents - INTERPRETER_MB)
    if mem_mb < 1 or agents * (mem_mb + INTERPRETER_MB) > room:
        raise ValueError(f"{agents} agents of {max(mem_mb, 1)} MB do not fit in "
                         f"{MEMORY_SHARE:.0%} of the {available_mb} MB available")
    return mem_mb


def default_agents(cpus):
    return max(4, min(16, 2 * cpus))


def busy_reasons(now, need_mb, check_load):
    """Why this machine is not fit to measure on; empty when it is."""
    out = [f"{k} is {now[k]:.1f}, limit {v:g}" for k, v in BUSY.items() if now[k] > v]
    if check_load and now["load1"] > BUSY_LOAD * now["cpus"]:
        out.append(f"load is {now['load1']:.1f} on {now['cpus']} CPUs, limit {BUSY_LOAD * now['cpus']:g}")
    if now["available_mb"] < need_mb:
        out.append(f"only {now['available_mb']} MB available, need {need_mb}")
    return out


def paired(a_runs, b_runs, key, unfinished_is_worse):
    """Per pair: (B minus A, or None; -1 B lower, 1 B higher, 0 neither)."""
    out = []
    for a, b in zip(a_runs, b_runs):
        x, y = a.get(key), b.get(key)
        bad_a, bad_b = a.get("unfinished", 0) > 0, b.get("unfinished", 0) > 0
        if unfinished_is_worse and (bad_a or bad_b):
            out.append((None, (bad_b > bad_a) - (bad_b < bad_a)))
        elif x is None or y is None:
            out.append((None, 0))
        else:
            out.append((y - x, (y > x) - (y < x)))
    return out


def verdict(signs):
    """Lower is better for every metric. Clear only with MIN_PAIRS and when chance
    alone would agree this often in under 5% of tries (a two-sided sign test):
    all of 6, or all but one of 9. A tie counts against either side."""
    n = len(signs)
    if n < MIN_PAIRS:
        return "no clear difference (too few pairs)"
    for name, agree in (("B better", sum(s < 0 for s in signs)), ("B worse", sum(s > 0 for s in signs))):
        if 2 * sum(math.comb(n, k) for k in range(agree, n + 1)) < 0.05 * 2 ** n:
            return name
    return "no clear difference"


def summarize(runs):
    """One row per metric over the pairs that have both runs."""
    by = {}
    for r in runs:
        by.setdefault(r["pair"], {})[r["arm"]] = r
    both = [by[k] for k in sorted(by) if len(by[k]) == 2]
    a, b = [p["A"] for p in both], [p["B"] for p in both]

    def median(xs):
        xs = [x for x in xs if x is not None]
        return statistics.median(xs) if xs else None

    rows = []
    for key, label, strict in METRICS:
        d = paired(a, b, key, strict)
        signs = [s for _, s in d]
        rows.append({"metric": key, "label": label, "a": median(r.get(key) for r in a),
                     "b": median(r.get(key) for r in b), "diff": median(x for x, _ in d),
                     "compared": sum(x is not None for x, _ in d),
                     "b_lower": sum(s < 0 for s in signs), "b_higher": sum(s > 0 for s in signs),
                     "same": sum(s == 0 for s in signs), "verdict": verdict(signs)})
    return rows


def table(rows):
    def num(x, sign=""):
        return "-" if x is None else f"{x:{sign}.2f}".rstrip("0").rstrip(".")
    out = ["| Measure (lower is better) | A median | B median | Median of B-A | B lower / higher / same | Verdict |",
           "|---|---|---|---|---|---|"]
    for r in rows:
        out.append(f"| {r['label']} | {num(r['a'])} | {num(r['b'])} | {num(r['diff'], '+')} "
                   f"| {r['b_lower']} / {r['b_higher']} / {r['same']} | {r['verdict']} |")
    return "\n".join(out)


# --- the machine ----------------------------------------------------------

def read(path):
    with open(path) as f:
        return f.read()


def pressure(resource):
    out = {}
    for line in read(f"/proc/pressure/{resource}").splitlines():
        kind, *fields = line.split()
        out[kind] = {k: float(v) for k, v in (x.split("=") for x in fields)}
    return out


def meminfo(name):
    for line in read("/proc/meminfo").splitlines():
        if line.startswith(name + ":"):
            return int(line.split()[1]) // 1024
    raise OSError(f"no {name} in /proc/meminfo")


def machine_now():
    cpu, mem = pressure("cpu"), pressure("memory")
    return {"cpu_some_avg10": cpu["some"]["avg10"], "cpu_some_avg60": cpu["some"]["avg60"],
            "mem_full_avg10": mem["full"]["avg10"], "load1": os.getloadavg()[0],
            "cpus": os.cpu_count(), "available_mb": meminfo("MemAvailable")}


def counters():
    cpu, mem = pressure("cpu"), pressure("memory")
    oom = next((int(l.split()[1]) for l in read("/proc/vmstat").splitlines() if l.startswith("oom_kill ")), 0)
    return {"cpu_some": cpu["some"]["total"], "mem_some": mem["some"]["total"],
            "mem_full": mem["full"]["total"], "oom": oom}


def anon_kb(pid):
    try:
        for line in read(f"/proc/{pid}/status").splitlines():
            if line.startswith("RssAnon:"):
                return int(line.split()[1])
    except OSError:
        pass
    return 0


class Children:
    """Every child gets its own process group and is stopped by its recorded pid."""

    def __init__(self):
        self.lock, self.live, self.closed = threading.RLock(), {}, False

    def spawn(self, argv, **kw):
        with self.lock:
            if self.closed:
                raise RuntimeError("stopping")
            p = subprocess.Popen(argv, start_new_session=True, **kw)
            self.live[p.pid] = p
            return p

    def reap(self, p, timeout=None):
        p.wait(timeout)
        with self.lock:
            self.live.pop(p.pid, None)

    def run(self, argv, timeout, **kw):
        """(returncode, stdout); the child is gone when this returns."""
        p = self.spawn(argv, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True, **kw)
        try:
            out, _ = p.communicate(timeout=timeout)
        except subprocess.TimeoutExpired:
            self.kill(p)
            out, _ = p.communicate()
        finally:
            if p.returncode is None:
                self.kill(p)
            self.reap(p)
        return p.returncode, out

    def kill(self, p):
        with self.lock:
            if p.returncode is None:  # not reaped, so the pid is still ours
                try:
                    os.killpg(p.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass

    def stop_all(self):
        with self.lock:
            self.closed = True
            procs = list(self.live.values())
            for p in procs:
                self.kill(p)
        for p in procs:
            try:
                self.reap(p, 10)
            except subprocess.TimeoutExpired:
                print(f"pid {p.pid} did not exit", file=sys.stderr)


# --- one run --------------------------------------------------------------

class AllUp:
    """Set once every agent of a run is up or has given up."""

    def __init__(self, n):
        self.lock, self.left, self.event = threading.Lock(), n, threading.Event()

    def arrive(self):
        with self.lock:
            self.left -= 1
            if not self.left:
                self.event.set()

def admit(children, a, env, ident, rec, stop):
    """Ask as a caller should; returns the lease, or None when it starts without one."""
    end = time.monotonic() + a.deadline
    while not stop.is_set():
        code, out = children.run([a.hobb, "admit", "--json", "--pid", str(os.getpid()), "--id", ident], 5, env=env)
        try:
            ans = json.loads(out) if code == 0 else None
            decision = ans["decision"]
        except (ValueError, KeyError, TypeError):
            rec["admit_errors"] += 1
            decision, ans = "wait", {}
        if decision == "start":
            return ans["lease"]
        if ans:
            reason = ans.get("reason", "?")
            rec["waits"][reason] = rec["waits"].get(reason, 0) + 1
        left = end - time.monotonic()
        if left <= 0:
            rec["forced"] = True
            break
        stop.wait(min(ans.get("retry_ms", 2000) / 1000, left))
    return None


def agent(children, a, env, arm, i, go, t0, rec, stop, up):
    go.wait()
    p = lease = None
    arrived = False
    try:
        if arm == "B":
            lease = admit(children, a, env, f"bench-{i}", rec, stop)
        if stop.is_set():
            return
        spawned = time.monotonic()
        p = children.spawn([sys.executable, "-I", "-c", AGENT, str(a.cpu_seconds), str(a.mem_mb), str(a.steps),
                            str(a.step_every), str(a.step_cpu), str(int(a.limit) + 5)],
                           stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
        rec["pid"] = p.pid
        if p.stdout.readline() == "ready\n":
            now = time.monotonic()
            rec["start_to_ready_s"], rec["total_wait_s"] = now - spawned, now - t0[0]
        if lease:
            code, out = children.run([a.hobb, "admit", "--json", "--release", lease], 5, env=env)
            lease = None
            rec["released"] = code == 0 and json.loads(out).get("released", False)
        arrived = True
        up.arrive()
        up.event.wait()
        p.stdin.close()
        p.stdout.read()
        children.reap(p)
        rec["exit"] = p.returncode
        rec["done_s"] = time.monotonic() - t0[0]
    except (RuntimeError, ValueError, OSError, subprocess.SubprocessError) as e:
        if not stop.is_set():
            rec["error"] = type(e).__name__
    finally:
        if not arrived:
            up.arrive()


def probe(children, repo, env, stop, out, pids):
    """A tiny foreground job every 100 ms, and the agents' memory beside it."""
    due = time.monotonic()
    while not stop.is_set():
        t = time.perf_counter()
        try:
            code, _ = children.run(["git", "-C", repo, "status", "--porcelain"], PROBE_TIMEOUT, env=env)
        except RuntimeError:
            break
        if stop.is_set():
            break
        out["ms"].append((time.perf_counter() - t) * 1000)
        out["failed"] += code != 0
        out["peak_kb"] = max(out["peak_kb"], sum(anon_kb(r["pid"]) for r in pids if "pid" in r and "exit" not in r))
        due = max(due + PROBE_EVERY, time.monotonic())
        stop.wait(due - time.monotonic())


def one_run(children, a, tmp, repo, env, arm):
    home = tempfile.mkdtemp(dir=tmp, prefix="home-")
    env = dict(env, HOBB_HOME=home)
    recs = [{"admit_errors": 0, "waits": {}, "forced": False} for _ in range(a.agents)]
    go, stop, probed = threading.Event(), threading.Event(), {"ms": [], "failed": 0, "peak_kb": 0}
    t0, up = [0.0], AllUp(a.agents)
    threads = [threading.Thread(target=agent, args=(children, a, env, arm, i, go, t0, r, stop, up), daemon=True)
               for i, r in enumerate(recs)]
    watcher = threading.Thread(target=probe, args=(children, repo, env, stop, probed, recs), daemon=True)
    before, pre = machine_now(), counters()
    timed_out = False
    try:
        for t in threads:
            t.start()
        t0[0] = time.monotonic()
        watcher.start()
        go.set()
        for t in threads:
            t.join(max(0, t0[0] + a.limit - time.monotonic()))
            if t.is_alive():
                timed_out = True
                break
        took = time.monotonic() - t0[0]
        post = counters()
    finally:
        stop.set()
        go.set()
        up.event.set()
        with children.lock:
            for p in list(children.live.values()):
                children.kill(p)
        for t in threads + [watcher]:
            if t.ident:
                t.join(10)
    shutil.rmtree(home, ignore_errors=True)

    ready = [r["start_to_ready_s"] for r in recs if "start_to_ready_s" in r]
    waited = [r["total_wait_s"] for r in recs if "total_wait_s" in r]
    ms = sorted(probed["ms"])
    for r in recs:
        r.pop("pid", None)
    return {
        "arm": arm, "timed_out": timed_out, "machine_before": before,
        "all_done_s": took,
        "ready_median_s": statistics.median(ready) if ready else None, "ready_worst_s": max(ready, default=None),
        "wait_median_s": statistics.median(waited) if waited else None, "wait_worst_s": max(waited, default=None),
        "probe_p50_ms": statistics.median(ms) if ms else None, "probe_worst_ms": ms[-1] if ms else None,
        "probes": len(ms), "probes_failed": probed["failed"],
        "peak_mem_mb": probed["peak_kb"] / 1024,
        "cpu_stall_ms": (post["cpu_some"] - pre["cpu_some"]) / 1000,
        "mem_stall_ms": (post["mem_some"] - pre["mem_some"]) / 1000,
        "mem_full_stall_ms": (post["mem_full"] - pre["mem_full"]) / 1000,
        "oom_kills": post["oom"] - pre["oom"],
        "unfinished": sum(r.get("exit") != 0 or "start_to_ready_s" not in r for r in recs),
        "forced_starts": sum(r["forced"] for r in recs),
        "admit_errors": sum(r["admit_errors"] for r in recs),
        "agents": recs,
    }


# --- the benchmark --------------------------------------------------------

def options(argv):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("hobb")
    ap.add_argument("--quick", action="store_true", help="small, 2 pairs, under a minute; a check that it works, not a result")
    ap.add_argument("--pairs", type=int)
    ap.add_argument("--agents", type=int)
    ap.add_argument("--mem-mb", type=int, help="memory each agent touches")
    ap.add_argument("--cpu-seconds", type=float, help="CPU time of an agent's start")
    ap.add_argument("--steps", type=int, help="steady steps after the start")
    ap.add_argument("--step-every", type=float, default=0.2, help="seconds of sleep before each step")
    ap.add_argument("--step-cpu", type=float, default=0.02, help="CPU seconds of each step")
    ap.add_argument("--deadline", type=float, help="seconds an agent queues before it starts anyway")
    ap.add_argument("--limit", type=float, help="hard limit of one run, seconds")
    ap.add_argument("--settle", type=float, help="shortest pause between runs, seconds")
    ap.add_argument("--settle-max", type=float, help="longest wait for the machine to be quiet again")
    ap.add_argument("--out", default="admit-bench.json")
    a = ap.parse_args(argv)
    cpus = os.cpu_count()
    full = {"pairs": 6, "agents": default_agents(cpus), "cpu_seconds": 3.0, "steps": 75,
            "deadline": 60.0, "limit": 180.0, "settle": 10.0, "settle_max": 120.0}
    quick = {"pairs": 2, "agents": 4, "mem_mb": 32, "cpu_seconds": 0.5, "steps": 10,
             "deadline": 15.0, "limit": 30.0, "settle": 2.0, "settle_max": 4.0}
    for k, v in (quick if a.quick else full).items():
        if getattr(a, k) is None:
            setattr(a, k, v)
    if a.pairs < 1 or a.agents < 1 or a.limit <= 0:
        ap.error("--pairs, --agents and --limit must be above zero")
    return a


class Stop(BaseException):
    def __init__(self, signum):
        self.signum = signum


def save(path, doc):
    with open(path + ".part", "w") as f:
        json.dump(doc, f, indent=1)
    os.replace(path + ".part", path)


def main(argv=None):
    a = options(argv)
    a.hobb = os.path.abspath(a.hobb)
    if not os.access(a.hobb, os.X_OK):
        sys.exit("not an executable hobb binary")
    if not shutil.which("git"):
        sys.exit("git is needed for the probe")
    try:
        start = machine_now()
        counters()
    except OSError:
        sys.exit("needs Linux with /proc/pressure")
    try:
        a.mem_mb = memory_budget(start["available_mb"], a.agents, a.mem_mb)
    except ValueError as e:
        sys.exit(f"refusing to start: {e}")
    need_mb = max(MIN_AVAILABLE_MB, int(a.agents * (a.mem_mb + INTERPRETER_MB) / MEMORY_SHARE))
    why = busy_reasons(start, need_mb, check_load=True)
    if why:
        sys.exit("refusing to start, this machine is not quiet: " + "; ".join(why))

    doc = {"trial": a.quick,
           "machine": {"cpus": os.cpu_count(), "memory_mb": meminfo("MemTotal"),
                       "available_mb_at_start": start["available_mb"], "kernel": platform.release()},
           "options": {k: v for k, v in vars(a).items() if k not in ("hobb", "out")},
           "runs": [], "stopped_early": None}

    def on_signal(signum, _frame):
        for s in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            signal.signal(s, signal.SIG_IGN)  # let the cleanup finish
        raise Stop(signum)
    for s in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        signal.signal(s, on_signal)

    children, tmp, code = Children(), None, 0
    try:
        tmp = tempfile.mkdtemp(prefix="admit-bench-")
        repo = os.path.join(tmp, "repo")
        os.mkdir(repo)
        env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": tmp, "LANG": "C.UTF-8",
               "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
               "HOBB_HOME": os.path.join(tmp, "preflight")}
        if children.run(["git", "init", "-q", repo], 30, env=env)[0] != 0:
            sys.exit("git init failed")
        for i in range(20):
            with open(os.path.join(repo, f"file{i}"), "w") as f:
                f.write("x\n")
        if children.run(["git", "-C", repo, "add", "."], 30, env=env)[0] != 0:
            sys.exit("git add failed")
        rc, out = children.run([a.hobb, "admit", "--json", "--pid", str(os.getpid()), "--id", "preflight"], 10, env=env)
        if rc != 0 or '"decision"' not in out:
            sys.exit("this hobb does not answer `admit --json`")

        first = True
        for pair, arms in enumerate(pair_order(a.pairs)):
            for arm in arms:
                if not first:
                    time.sleep(a.settle)
                    end = time.monotonic() + a.settle_max
                    while busy_reasons(machine_now(), need_mb, False) and time.monotonic() < end:
                        time.sleep(1)
                first = False
                now = machine_now()
                if now["available_mb"] < need_mb:  # safety before completeness
                    doc["stopped_early"] = f"only {now['available_mb']} MB available, need {need_mb}"
                    break
                print(f"pair {pair + 1}/{a.pairs}, {arm}", file=sys.stderr, flush=True)
                r = one_run(children, a, tmp, repo, env, arm)
                r["pair"] = pair
                r["started_busy"] = busy_reasons(r["machine_before"], need_mb, False)
                doc["runs"].append(r)
                save(a.out, doc)
            if doc["stopped_early"]:
                break
    except Stop as e:
        doc["stopped_early"], code = f"signal {e.signum}", 128 + e.signum
    finally:
        children.stop_all()
        if tmp:
            shutil.rmtree(tmp, ignore_errors=True)

    doc["summary"] = summarize(doc["runs"])
    save(a.out, doc)
    report(a, doc)
    return code


def report(a, doc):
    runs, m = doc["runs"], doc["machine"]
    pairs = len({r["pair"] for r in runs if sum(o["pair"] == r["pair"] for o in runs) == 2})
    if doc["trial"]:
        print("TRIAL (--quick): shows that the benchmark works, not a result\n")
    print(f"{pairs} pairs, {a.agents} agents of {a.mem_mb} MB and {a.cpu_seconds:g} CPU-s start, "
          f"{m['cpus']} CPUs, {m['memory_mb']} MB, kernel {m['kernel']}")
    print("A = all start at once. B = each asks `hobb admit` first.\n")
    print(table(summarize(runs)))
    b = [r for r in runs if r["arm"] == "B"]
    waits = {}
    for r in b:
        for rec in r["agents"]:
            for k, v in rec["waits"].items():
                waits[k] = waits.get(k, 0) + v
    print(f"\nB runs: wait answers {waits or 'none'}, started anyway after the deadline "
          f"{sum(r['forced_starts'] for r in b)}, admit errors {sum(r['admit_errors'] for r in b)}")
    print(f"runs that hit the time limit {sum(r['timed_out'] for r in runs)}, "
          f"started on a busy machine {sum(bool(r['started_busy']) for r in runs)}, "
          f"failed probes {sum(r['probes_failed'] for r in runs)}")
    if doc["stopped_early"]:
        print(f"STOPPED EARLY: {doc['stopped_early']}")
    print(f"every run is in {os.path.basename(a.out)}")


if __name__ == "__main__":
    sys.exit(main())
