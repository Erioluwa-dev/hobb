#!/usr/bin/env python3
"""Paired throughput benchmark: unmanaged vs `hobb run --require-limits`.

Runs a fixed number of jobs per case at 1, 2, 4 and 8 agents, alternating
unmanaged and hobb arms. Writes raw per-job timings, failures, successful
jobs per hour and ratios to JSON.

  bench/throughput.py HOBB [--agents 1,2,4,8] [--pairs 3] [--jobs 16]
                          [--timeout 120] [--mem 256M] [--cpus 1]
                          [--out throughput-bench.json] -- COMMAND [ARG...]
"""
import argparse
import json
import math
import os
import platform
import select
import shlex
import shutil
import signal
import statistics
import subprocess
import sys
import tempfile
import threading
import time


def pair_order(pairs):
    return [("unmanaged", "hobb") if i % 2 == 0 else ("hobb", "unmanaged")
            for i in range(pairs)]


def build_hobb_argv(hobb, command, mem="256M", cpus=1):
    return [hobb, "run", "--require-limits", "--mem", str(mem), "--cpus", str(cpus), "--", *command]


def build_argv(arm, hobb, command, mem="256M", cpus=1):
    if arm == "unmanaged":
        return list(command)
    if arm == "hobb":
        return build_hobb_argv(hobb, command, mem=mem, cpus=cpus)
    raise ValueError(f"unknown arm: {arm}")


def parse_agents(text):
    parts = [part.strip() for part in text.split(",")]
    if not parts or any(not part for part in parts):
        raise ValueError(f"invalid agent counts: {text!r}")
    out = []
    for part in parts:
        try:
            n = int(part)
        except ValueError:
            raise ValueError(f"invalid agent count: {part!r}") from None
        if n < 1:
            raise ValueError(f"agent count must be positive: {n}")
        if n in out:
            raise ValueError("agent counts must be unique")
        out.append(n)
    return out


def _open_pidfd(pid):
    opener = getattr(os, "pidfd_open", None)
    if opener is None:
        return None
    try:
        return opener(pid)
    except OSError:
        return None


def _wait_exit(proc, deadline, stop, pidfd):
    """Wait for exit until deadline or stop; return True once the process exited."""
    if pidfd is not None:
        poller = select.poll()
        poller.register(pidfd, select.POLLIN)
        while True:
            if stop.is_set():
                return False
            left = deadline - time.monotonic()
            if left <= 0:
                return False
            ready = poller.poll(math.ceil(min(left, 0.05) * 1000))
            if ready:
                return True
    while True:
        if stop.is_set():
            return False
        left = deadline - time.monotonic()
        if left <= 0:
            return False
        try:
            proc.wait(timeout=min(left, 0.05))
            return True
        except subprocess.TimeoutExpired:
            continue


def run_job(argv, timeout, env, stop):
    """Run one job to completion or its timeout; return (returncode, timed_out, duration_s)."""
    started = time.monotonic()
    proc = subprocess.Popen(
        argv, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
        env=env, start_new_session=True, shell=False)
    deadline = started + timeout
    pidfd = _open_pidfd(proc.pid)
    timed_out = False
    try:
        if _wait_exit(proc, deadline, stop, pidfd):
            proc.wait()
        else:
            timed_out = True
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            try:
                proc.communicate(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.communicate()
        return proc.returncode, timed_out, time.monotonic() - started
    finally:
        if pidfd is not None:
            os.close(pidfd)


def run_case(arm, argv, agents, jobs, timeout, pair=None, env=None):
    """Run `jobs` copies of argv across `agents` workers; return raw timings and counts."""
    if not isinstance(argv, (list, tuple)) or not argv:
        raise ValueError("command argv must be a non-empty list")
    if agents < 1 or jobs < 1 or timeout <= 0:
        raise ValueError("agents, jobs and timeout must be positive")
    argv = list(argv)
    env = dict(os.environ) if env is None else dict(env)
    lock = threading.Lock()
    stop = threading.Event()
    go = threading.Event()
    t0 = [0.0]
    next_job = 0
    records = []

    def worker(worker_id):
        nonlocal next_job
        go.wait()
        while True:
            with lock:
                idx = next_job
                if stop.is_set() or idx >= jobs:
                    return
                next_job += 1
                start_s = time.monotonic() - t0[0]
            try:
                rc, timed_out, duration = run_job(argv, timeout, env, stop)
                rec = {"index": idx, "worker": worker_id, "start_s": start_s,
                       "duration_s": duration, "returncode": rc,
                       "ok": rc == 0 and not timed_out, "timed_out": timed_out}
            except (OSError, ValueError) as e:
                rec = {"index": idx, "worker": worker_id, "start_s": start_s,
                       "duration_s": time.monotonic() - t0[0] - start_s,
                       "returncode": None, "ok": False, "timed_out": False,
                       "error": str(e)}
            with lock:
                records.append(rec)

    threads = [threading.Thread(target=worker, args=(i,), daemon=True) for i in range(agents)]
    started_at = time.time()
    try:
        for th in threads:
            th.start()
        t0[0] = time.monotonic()
        go.set()
        while any(th.is_alive() for th in threads):
            for th in threads:
                th.join()
    finally:
        stop.set()
        go.set()
        for th in threads:
            if th.ident is not None:
                th.join()
    if len(records) != jobs:
        raise RuntimeError("worker failed before recording all jobs")
    wall_s = time.monotonic() - t0[0]
    records.sort(key=lambda r: r["index"])
    ok_count = sum(1 for r in records if r["ok"])
    return {
        "agents": agents, "arm": arm, "pair": pair, "started_at": started_at,
        "wall_s": wall_s, "jobs_total": jobs, "jobs_ok": ok_count,
        "jobs_failed": jobs - ok_count,
        "timed_out": sum(1 for r in records if r["timed_out"]),
        "jobs_per_hour": ok_count / wall_s * 3600 if wall_s > 0 else 0.0,
        "jobs": records,
    }


def median(values):
    values = [v for v in values if v is not None]
    return statistics.median(values) if values else None


def arm_stats(runs):
    return {
        "median_wall_s": median([r["wall_s"] for r in runs]),
        "median_jobs_per_hour": median([r["jobs_per_hour"] for r in runs]),
        "jobs_ok": sum(r["jobs_ok"] for r in runs),
        "jobs_failed": sum(r["jobs_failed"] for r in runs),
        "timed_out": sum(r["timed_out"] for r in runs),
    }


def summarize(runs):
    """One row per agent count: arm medians, failure totals and hobb/unmanaged ratios."""
    rows = []
    for agents in sorted({r["agents"] for r in runs}):
        group = [r for r in runs if r["agents"] == agents]
        arms = {arm: [r for r in group if r["arm"] == arm] for arm in ("unmanaged", "hobb")}
        by_pair = {}
        for r in group:
            by_pair.setdefault(r["pair"], {})[r["arm"]] = r
        pair_ratios = []
        for pair in sorted(by_pair, key=lambda p: (p is None, p)):
            both = by_pair[pair]
            if "unmanaged" in both and "hobb" in both:
                base = both["unmanaged"]["jobs_per_hour"]
                pair_ratios.append(both["hobb"]["jobs_per_hour"] / base if base > 0 else None)
        unmanaged = arm_stats(arms["unmanaged"])
        hobb = arm_stats(arms["hobb"])
        base_median = unmanaged["median_jobs_per_hour"]
        hobb_median = hobb["median_jobs_per_hour"]
        rows.append({
            "agents": agents,
            "pairs": len(pair_ratios),
            "unmanaged": unmanaged,
            "hobb": hobb,
            "pair_ratios": pair_ratios,
            "median_ratio": median(pair_ratios),
            "ratio_of_medians": hobb_median / base_median
                               if base_median and hobb_median is not None else None,
        })
    return rows


def options(argv=None):
    argv = list(sys.argv[1:] if argv is None else argv)
    if "--" in argv:
        at = argv.index("--")
        head, command = argv[:at], argv[at + 1:]
    else:
        head, command = argv, []
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("hobb", help="path to the hobb binary")
    ap.add_argument("--agents", help="comma-separated agent counts (default: 1,2,4,8)")
    ap.add_argument("--pairs", type=int, help="paired repetitions per agent count (default: 4)")
    ap.add_argument("--jobs", type=int, help="fixed total jobs per case (default: 16)")
    ap.add_argument("--timeout", type=float, help="timeout including queue wait, seconds (default: 120)")
    ap.add_argument("--mem", default="256M", help="memory reservation and hard cap passed to hobb run (default: 256M)")
    ap.add_argument("--cpus", type=int, default=1, help="cpus passed to hobb run (default: 1)")
    ap.add_argument("--out", default="throughput-bench.json", help="JSON output file")
    ap.add_argument("--quick", action="store_true",
                    help="trial: agents 1,2; 1 pair; 4 jobs; 30s timeout")
    a = ap.parse_args(head)
    full = {"agents": "1,2,4,8", "pairs": 4, "jobs": 16, "timeout": 120.0}
    quick = {"agents": "1,2", "pairs": 1, "jobs": 4, "timeout": 30.0}
    for key, value in (quick if a.quick else full).items():
        if getattr(a, key) is None:
            setattr(a, key, value)
    try:
        a.agents = parse_agents(a.agents)
    except ValueError as e:
        ap.error(str(e))
    if a.pairs < 1:
        ap.error("--pairs must be at least 1")
    if a.jobs < 1:
        ap.error("--jobs must be at least 1")
    if not math.isfinite(a.timeout) or a.timeout <= 0:
        ap.error("--timeout must be a positive number")
    if a.cpus < 1:
        ap.error("--cpus must be at least 1")
    if not command:
        ap.error("a command argv is required after `--`, e.g. -- python3 -c pass")
    a.command = command
    return a


def save(path, doc):
    with open(path + ".part", "w") as f:
        json.dump(doc, f, indent=1)
    os.replace(path + ".part", path)


def report(doc, out):
    print(f"command: {shlex.join(doc['command'])}")
    print(f"{len(doc['runs'])} runs, {doc['machine']['cpus']} CPUs, kernel {doc['machine']['kernel']}\n")
    print("| Agents | Arm | Median jobs/hour | Median wall s | Jobs ok | Failed | Timed out |")
    print("|---|---|---|---|---|---|---|")
    for row in doc["summary"]:
        for arm in ("unmanaged", "hobb"):
            st = row[arm]
            rate = "-" if st["median_jobs_per_hour"] is None else f"{st['median_jobs_per_hour']:.2f}"
            wall = "-" if st["median_wall_s"] is None else f"{st['median_wall_s']:.3f}"
            print(f"| {row['agents']} | {arm} | {rate} | {wall} | {st['jobs_ok']} "
                  f"| {st['jobs_failed']} | {st['timed_out']} |")
        ratio = "-" if row["median_ratio"] is None else f"{row['median_ratio']:.3f}"
        med = "-" if row["ratio_of_medians"] is None else f"{row['ratio_of_medians']:.3f}"
        print(f"| {row['agents']} | hobb/unmanaged ratio | median {ratio} | of medians {med} "
              f"| {row['pairs']} pairs | | |")
    print(f"\nraw timings and failures are in {os.path.basename(out)}")


def main(argv=None):
    a = options(argv)
    a.hobb = os.path.abspath(a.hobb)
    if not os.access(a.hobb, os.X_OK):
        sys.exit("not an executable hobb binary")
    tmp = tempfile.mkdtemp(prefix="throughput-bench-")
    state = os.path.join(tmp, "state")
    os.makedirs(state, mode=0o700)
    env = dict(os.environ, HOBB_HOME=state)
    doc = {
        "command": a.command,
        "hobb": a.hobb,
        "machine": {"cpus": os.cpu_count(), "kernel": platform.release()},
        "options": {k: v for k, v in vars(a).items() if k not in ("hobb", "command", "out")},
        "runs": [],
        "summary": [],
    }
    try:
        for agents in a.agents:
            for pair, arms in enumerate(pair_order(a.pairs)):
                for arm in arms:
                    print(f"agents {agents}, pair {pair + 1}/{a.pairs}, {arm}",
                          file=sys.stderr, flush=True)
                    job_argv = build_argv(arm, a.hobb, a.command, mem=a.mem, cpus=a.cpus)
                    rec = run_case(arm, job_argv, agents, a.jobs, a.timeout, pair=pair, env=env)
                    doc["runs"].append(rec)
                    doc["summary"] = summarize(doc["runs"])
                    save(a.out, doc)
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
    doc["summary"] = summarize(doc["runs"])
    save(a.out, doc)
    report(doc, a.out)
    return 0


if __name__ == "__main__":
    sys.exit(main())
