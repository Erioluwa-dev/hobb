#!/usr/bin/env python3
"""Does `hobb limit` keep other work quick, and does `advise` name the
right job? Plants a CPU hog and a quiet decoy in this Claude Code session, then
switches the limit off and on around a small repeated task.

  bench/regulate.py HOBB [--rounds 5] [--seconds 5]
"""
import argparse, json, os, signal, statistics, subprocess, sys, time

ap = argparse.ArgumentParser()
ap.add_argument("hobb")
ap.add_argument("--rounds", type=int, default=5)
ap.add_argument("--seconds", type=float, default=5)
a = ap.parse_args()
if "CLAUDE_PID" not in os.environ:
    sys.exit("run this inside a Claude Code session")
repo = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
HOG = """
import os,sys,time
end=time.time()+300; n=0; me=0
for i in range(1,%d):
    if os.fork()==0: me=i; break
f=open(sys.argv[1]+str(me),'w')
while time.time()<end:
    for _ in range(20000): n+=1
    f.seek(0); f.write(str(n)); f.flush()
""" % os.cpu_count()


def detached(code, *args):
    p = subprocess.Popen(["python3", "-c", "import subprocess,sys;print(subprocess.Popen(sys.argv[1:],start_new_session=True,stdout=subprocess.DEVNULL).pid)",
                          "python3", "-c", code, *args], stdout=subprocess.PIPE, text=True)
    pid = int(p.stdout.readline())
    p.wait()
    return pid


def fp(*args):
    p = subprocess.run([a.hobb, *args], capture_output=True, text=True)
    if p.returncode:
        raise RuntimeError(p.stderr)
    return p.stdout


def probe(seconds):
    """Wall time of a small, real tool call, over and over."""
    out, end = [], time.perf_counter() + seconds
    while time.perf_counter() < end:
        t = time.perf_counter()
        subprocess.run(["git", "-C", repo, "status", "--porcelain"], stdout=subprocess.DEVNULL, check=True)
        out.append((time.perf_counter() - t) * 1000)
        time.sleep(0.03)
    return out


counters = f"/tmp/hobb-bench-{os.getpid()}-"
def work():
    return sum(int(open(counters + str(i)).read() or 0) for i in range(os.cpu_count()))


quiet = probe(a.seconds)
hog = detached(HOG, counters)
decoy = detached("import time\nend=time.time()+300\nwhile time.time()<end: sum(range(20000)); time.sleep(0.05)")
lat, rate, named, asked, wrong, unit = {"off": [], "on": []}, {"off": [], "on": []}, {"off": 0, "on": 0}, {"off": 0, "on": 0}, 0, None
try:
    time.sleep(2)
    for n in range(a.rounds):
        for mode in ("off", "on") if n % 2 == 0 else ("on", "off"):
            if mode == "on" and not unit:
                unit = fp("limit", str(hog), "--yes").rsplit("--undo ", 1)[1].split()[0]
            elif mode == "off" and unit:
                fp("limit", "--undo", unit, "--yes")
                unit = None
            time.sleep(0.5)
            w, t = work(), time.perf_counter()
            lat[mode] += probe(a.seconds)
            rate[mode].append((work() - w) / (time.perf_counter() - t))
            d = json.loads(fp("advise", "--json"))
            if "cpu" in d["short_of"]:
                asked[mode] += 1
                pids = [i.get("pid") for i in d["advice"] if i["resource"] == "cpu"]
                # Once limited it should not be offered for limiting again.
                named[mode] += any(i.get("pid") == hog and i.get("command") for i in d["advice"])
                wrong += decoy in pids
finally:
    for pid in (hog, decoy):
        try:
            os.killpg(pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
    for i in range(os.cpu_count()):
        if os.path.exists(counters + str(i)):
            os.remove(counters + str(i))


def row(name, xs, work_rate):
    q = statistics.quantiles(xs, n=100)
    print(f"| {name} | {len(xs)} | {q[49]:.0f} ms | {q[94]:.0f} ms | {q[98]:.0f} ms | {work_rate} |")


base = statistics.mean(rate["off"])
print(f"{a.rounds} rounds of {a.seconds:.0f} s each way, {os.cpu_count()} CPUs\n")
print("| `git status` while | Runs | p50 | p95 | p99 | Hog's work rate |\n|---|---|---|---|---|---|")
row("no hog", quiet, "-")
row("hog, no limit", lat["off"], "100%")
row("hog, limited", lat["on"], f"{statistics.mean(rate['on']) / base * 100:.0f}%")
print(f"\nadvise, no limit: saw the shortage {asked['off']}/{a.rounds}, named the hog {named['off']}/{asked['off']}")
print(f"advise, limited: offered to limit it again {named['on']} times (want 0). Decoy blamed {wrong} times (want 0)")
