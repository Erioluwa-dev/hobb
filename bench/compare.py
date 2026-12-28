#!/usr/bin/env python3
"""Compare hobb with abtop and agtop on this machine.

Run it from inside a Claude Code session: it plants jobs owned by that session
and asks each tool whose they are. Snapshots stay in memory, since abtop and
agtop put conversation text in theirs.

  bench/compare.py --hobb PATH [--abtop PATH] [--agtop PATH] [--runs 15]
"""
import argparse, json, os, statistics, subprocess, sys, time

ap = argparse.ArgumentParser()
for t in ("hobb", "abtop", "agtop"):
    ap.add_argument("--" + t)
ap.add_argument("--runs", type=int, default=15)
ap.add_argument("--path", default="/usr/bin:/bin", help="PATH for the tools; leave claude off it")
a = ap.parse_args()
sid = os.environ.get("CLAUDE_CODE_SESSION_ID") or sys.exit("run this inside a Claude Code session")
me = int(os.environ["CLAUDE_PID"])

cmds = {}
if a.hobb:
    cmds["hobb"] = [a.hobb, "agents", "--json"]
    cmds["hobb, no CPU sample"] = [a.hobb, "agents", "--json", "--sample", "0"]
if a.abtop:
    cmds["abtop"] = [a.abtop, "--json"]
if a.agtop:
    cmds["agtop"] = [a.agtop, "--json"]
tool_env = {"PATH": a.path, "HOME": os.environ["HOME"], "LANG": "C.UTF-8"}

LISTEN = "import socket,time;s=socket.socket();s.bind(('127.0.0.1',0));s.listen();print(s.getsockname()[1],flush=True);time.sleep(170)"
clean = {"PATH": "/usr/bin:/bin"}


def plant(env, *extra, detach):
    """Start a listener; detached ones are reparented away from the session."""
    argv = ["python3", "-c", LISTEN, *extra]
    if not detach:
        p = subprocess.Popen(argv, env=env, stdout=subprocess.PIPE, text=True)
        return p.pid, int(p.stdout.readline())
    fork = "import subprocess,sys;p=subprocess.Popen(sys.argv[1:],start_new_session=True);print(p.pid,flush=True)"
    p = subprocess.Popen(["python3", "-c", fork, *argv], env=env, stdout=subprocess.PIPE, text=True)
    pid, port = sorted((int(p.stdout.readline()), int(p.stdout.readline())), key=lambda n: not os.path.exists(f"/proc/{n}"))
    p.wait()
    return pid, port


jobs = {
    "child of the session": plant(os.environ, detach=False),
    "detached, environment kept": plant(os.environ, detach=True),
    "detached, environment wiped, session id in arguments": plant(clean, f"/tmp/{sid}/job", detach=True),
    "detached, no trace of the session": plant(clean, detach=True),
}


def ps_sessions():
    """Ground truth from ps alone: agent processes that are not hosts or helpers."""
    out = subprocess.run(["ps", "-eo", "pid=,ppid=,args="], capture_output=True, text=True).stdout
    procs = {int(l.split(None, 2)[0]): (int(l.split(None, 2)[1]), l.split(None, 2)[2]) for l in out.splitlines() if len(l.split(None, 2)) == 3}
    def kind(args):
        first = args.split()[0]
        if "/claude/versions/" in first or os.path.basename(first) == "claude":
            return None if " remote-control" in args else "claude"
        return "codex" if os.path.basename(first) == "codex" else None
    return {p for p, (pp, args) in procs.items() if kind(args) and kind(procs.get(pp, (0, "-"))[1]) != kind(args)}


def view(tool, d):
    """(session pids, {job pid or port: owning session pid}) as the tool sees it."""
    owner, pids = {}, set()
    if tool.startswith("hobb"):
        for s in d["sessions"]:
            if s["status"] in ("server", "ended"):
                continue
            pids.add(s["pid"])
            for j in s["jobs"]:
                owner[j["pid"]] = s["pid"]
                owner.update({p: s["pid"] for p in j["ports"]})
    elif tool == "abtop":
        for s in d["sessions"]:
            pids.add(s["pid"])
            for c in s["children"]:
                owner[c["pid"]] = s["pid"]
                if c.get("port"):
                    owner[c["port"]] = s["pid"]
    else:
        for g in d["agents"]:
            pids.add(g["pid"])
            owner.update({c[0]: g["pid"] for c in g["children"]})
    return pids, owner


times = {t: [] for t in cmds}
cpu = {t: [] for t in cmds}
peak = {t: 0 for t in cmds}  # MB of the largest process
last = {}
for _ in range(a.runs):
    for t, c in cmds.items():  # alternated, so load changes hit all tools alike
        t0 = time.perf_counter()
        p = subprocess.Popen(c, env=tool_env, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
        out = p.stdout.read()
        _, status, used = os.wait4(p.pid, 0)  # this run alone, with what it started
        p.returncode = os.waitstatus_to_exitcode(status)
        times[t].append(time.perf_counter() - t0)
        cpu[t].append(used.ru_utime + used.ru_stime)
        peak[t] = max(peak[t], used.ru_maxrss / 1024)
        if p.returncode:
            sys.exit(f"{t} failed with exit code {p.returncode}")
        last[t] = json.loads(out)

truth = ps_sessions()
print(f"{a.runs} alternated runs, load {os.getloadavg()[0]:.1f} on {os.cpu_count()} CPUs, "
      f"{sum(n.isdigit() for n in os.listdir('/proc'))} processes, {len(truth)} live sessions by ps\n")
print("| Tool | Median time | Slowest | CPU time | Peak memory | Sessions found | False sessions |")
print("|---|---|---|---|---|---|---|")
for t in cmds:
    pids, _ = view(t, last[t])
    print(f"| {t} | {statistics.median(times[t])*1000:.0f} ms | {max(times[t])*1000:.0f} ms | {statistics.median(cpu[t])*1000:.0f} ms | {peak[t]:.0f} MB "
          f"| {len(pids & truth)}/{len(truth)} | {len(pids - truth)} |")
print("\n| Planted job credited to its session | " + " | ".join(cmds) + " |")
print("|---|" + "---|" * len(cmds))
for name, (pid, port) in jobs.items():
    row = []
    for t in cmds:
        _, owner = view(t, last[t])
        got = owner.get(pid, owner.get(port))
        row.append("yes" if got == me else "no" if got is None else f"wrong ({got})")
    print(f"| {name} | " + " | ".join(row) + " |")
for pid, _ in jobs.values():
    os.kill(pid, 15)
