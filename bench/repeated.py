#!/usr/bin/env python3
"""Paired latency comparison of two hobb binaries over persistent MCP stdio.

python3 bench/repeated.py --before PATH --after PATH [--runs 15]

agents and advise: one paired call per run, 600 ms between pairs.
budget: one burst of back-to-back calls per binary per run, 600 ms before each.
The order of the two binaries alternates. Only timings are printed.
"""
import argparse
import json
import math
import statistics
import subprocess
import threading
import time

PAUSE = 0.6
BURST = 10
TIMEOUT = 30


class Server:
    def __init__(self, path):
        self.proc = subprocess.Popen(
            [path, "mcp"], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL, text=True, encoding="utf-8")
        self.last_id = 0
        try:
            self.request("initialize", {
                "protocolVersion": "2025-06-18", "capabilities": {},
                "clientInfo": {"name": "bench", "version": "1"}})
            self.send({"method": "notifications/initialized"})
        except BaseException:
            self.close()
            raise

    def send(self, message):
        self.proc.stdin.write(json.dumps({"jsonrpc": "2.0", **message}) + "\n")
        self.proc.stdin.flush()

    def request(self, method, params):
        """Return the result and the milliseconds from send to parsed reply."""
        self.last_id += 1
        watchdog = threading.Timer(TIMEOUT, self.proc.kill)
        watchdog.start()
        try:
            start = time.perf_counter()
            self.send({"id": self.last_id, "method": method, "params": params})
            while True:
                line = self.proc.stdout.readline()
                if not line:
                    raise SystemExit(f"{method}: server closed or timed out")
                reply = json.loads(line)
                if reply.get("id") == self.last_id and "method" not in reply:
                    break
            elapsed = (time.perf_counter() - start) * 1000
        finally:
            watchdog.cancel()
        if "error" in reply:
            raise SystemExit(f"{method}: protocol error")
        return reply["result"], elapsed

    def call(self, tool):
        result, elapsed = self.request("tools/call", {"name": tool, "arguments": {}})
        if result.get("isError"):
            raise SystemExit(f"{tool}: tool error")
        return elapsed

    def close(self):
        self.proc.stdin.close()
        try:
            self.proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            self.proc.kill()
            self.proc.wait()


def measure(servers, tool, runs, burst):
    for server in servers.values():
        server.call(tool)  # warm up, not recorded
    times = {name: [] for name in servers}
    for run in range(runs):
        order = list(servers)
        if run % 2:
            order.reverse()
        if burst == 1:
            time.sleep(PAUSE)
        for name in order:
            if burst > 1:
                time.sleep(PAUSE)
            times[name] += [servers[name].call(tool) for _ in range(burst)]
    return times


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--before", required=True)
    parser.add_argument("--after", required=True)
    parser.add_argument("--runs", type=int, default=15)
    args = parser.parse_args()
    if args.runs < 1:
        parser.error("--runs must be at least 1")

    servers = {}
    try:
        for name in ("before", "after"):
            servers[name] = Server(getattr(args, name))
        print(f"{'tool':<8}{'binary':<8}{'calls':>6}{'median ms':>12}{'p95 ms':>10}")
        for tool, burst in (("agents", 1), ("advise", 1), ("budget", BURST)):
            for name, times in measure(servers, tool, args.runs, burst).items():
                p95 = sorted(times)[math.ceil(len(times) * 0.95) - 1]
                print(f"{tool:<8}{name:<8}{len(times):>6}"
                      f"{statistics.median(times):>12.2f}{p95:>10.2f}")
    finally:
        for server in servers.values():
            server.close()


if __name__ == "__main__":
    main()
