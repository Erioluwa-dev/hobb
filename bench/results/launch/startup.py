"""Measure launch cost with idle processes on a disposable Linux host."""
import json
import statistics
import subprocess
import sys
import time

def sample(binary):
    start = time.perf_counter_ns()
    subprocess.run([binary, "run", "--mem", "256M", "--cpus", "1",
                    "--require-limits", "--", "/usr/bin/true"], check=True)
    return (time.perf_counter_ns() - start) / 1e6


def measure(before, after):
    for count in (0, 200):
        children = []
        try:
            for _ in range(count):
                children.append(subprocess.Popen(["sleep", "180"]))
            sample(before)
            sample(after)
            times = {"before": [], "after": []}
            for i in range(40):
                order = [("before", before), ("after", after)]
                for name, path in (order if i % 2 == 0 else reversed(order)):
                    times[name].append(sample(path))
            if any(child.poll() is not None for child in children):
                raise RuntimeError("idle process exited early")
            print(json.dumps({"idle": count, "samples_ms": times,
                              "median_ms": {k: statistics.median(v) for k, v in times.items()}}))
        finally:
            for child in children:
                child.terminate()
            for child in children:
                child.wait()


if __name__ == "__main__":
    measure(*sys.argv[1:])
