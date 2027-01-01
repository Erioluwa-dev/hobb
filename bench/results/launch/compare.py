"""Run in the fixture directory on an isolated Linux host. See README.md."""
import itertools
import json
import os
from pathlib import Path
import sys
import tempfile

sys.path.insert(0, str(Path(__file__).resolve().parent.parent.parent))
from throughput import build_hobb_argv, run_case


def compare(before, after):
    command = ["go", "test", "-count=1", "."]
    with tempfile.TemporaryDirectory() as state:
        for mib in (96, 320):
            env = dict(os.environ, MIB=str(mib), HOBB_HOME=state)
            variants = {"direct": command, "before": build_hobb_argv(before, command, "512M"),
                        "after": build_hobb_argv(after, command, "512M")}
            for key, argv in variants.items():
                if run_case(key, argv, 1, 1, 45, env=env)["jobs_failed"]:
                    raise SystemExit(f"warmup failed for {key}")
            for workers in (1, 2, 4, 8):
                for pair, order in enumerate(itertools.permutations(variants)):
                    for key in order:
                        result = run_case(key, variants[key], workers, 8, 45, pair, env)
                        result["allocation_mib"] = mib
                        print(json.dumps(result, separators=(",", ":")), flush=True)


if __name__ == "__main__":
    if len(sys.argv) != 3:
        raise SystemExit("usage: compare.py BEFORE AFTER")
    compare(*sys.argv[1:])
