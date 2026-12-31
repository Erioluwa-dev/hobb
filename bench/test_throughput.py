#!/usr/bin/env python3
"""Unit tests for the pure and tiny mocked parts of bench/throughput.py.

Nothing here needs a real hobb binary or starts a real capped job.
"""
import contextlib
import io
import json
import os
import shlex
import shutil
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import throughput as t


class Order(unittest.TestCase):
    def test_alternates_arms(self):
        self.assertEqual(
            t.pair_order(3),
            [("unmanaged", "hobb"), ("hobb", "unmanaged"), ("unmanaged", "hobb")])


class HobbArgv(unittest.TestCase):
    def test_hobb_arm_requires_limits_and_keeps_argv_list(self):
        cmd = t.build_hobb_argv("/opt/hobb", ["python3", "-c", "pass"], mem="256M", cpus=1)
        self.assertEqual(cmd[:8],
                         ["/opt/hobb", "run", "--require-limits", "--mem", "256M", "--cpus", "1", "--"])
        self.assertEqual(cmd[8:], ["python3", "-c", "pass"])

    def test_unmanaged_arm_is_the_command_argv_itself(self):
        command = ["python3", "-c", "pass"]
        self.assertEqual(t.build_argv("unmanaged", "/opt/hobb", command, mem="256M", cpus=1), command)


class Agents(unittest.TestCase):
    def test_parses_positive_counts(self):
        self.assertEqual(t.parse_agents("1, 2,4 ,8"), [1, 2, 4, 8])

    def test_rejects_nonpositive_and_junk(self):
        for bad in ("", "0", "-1", "1,x", "4,,8", "1,1"):
            with self.subTest(bad=bad):
                with self.assertRaises(ValueError):
                    t.parse_agents(bad)


class RunJob(unittest.TestCase):
    @unittest.skipUnless(hasattr(os, "pidfd_open"), "pidfd_open not available")
    def test_short_job_exit_is_detected_without_polling_delay(self):
        sh = shutil.which("sh")
        date = shutil.which("date")
        if not sh or not date:
            self.skipTest("sh or date command not found")
        td = tempfile.TemporaryDirectory()
        self.addCleanup(td.cleanup)
        stampfile = os.path.join(td.name, "exit")
        script = f"sleep 0.032; {shlex.quote(date)} +%s.%N > {shlex.quote(stampfile)}"
        stop = threading.Event()
        latencies = []
        for _ in range(5):
            if os.path.exists(stampfile):
                os.unlink(stampfile)
            rc, timed_out, _ = t.run_job([sh, "-c", script], 5, os.environ, stop)
            ended = time.time()
            self.assertEqual((rc, timed_out), (0, False))
            with open(stampfile) as f:
                exited = float(f.read())
            latencies.append(ended - exited)
        self.assertLess(min(latencies), 0.015, latencies)

    def test_stop_event_interrupts_and_reaps_the_process_group(self):
        td = tempfile.TemporaryDirectory()
        self.addCleanup(td.cleanup)
        pidfile = os.path.join(td.name, "pid")
        script = (f"import os, time\n"
                  f"open({pidfile!r}, 'w').write(str(os.getpid()))\n"
                  f"time.sleep(30)\n")
        stop = threading.Event()
        result = []

        def target():
            result.append(t.run_job([sys.executable, "-c", script], 30, os.environ, stop))

        th = threading.Thread(target=target, daemon=True)
        th.start()
        deadline = time.monotonic() + 5
        while not os.path.exists(pidfile) and time.monotonic() < deadline:
            time.sleep(0.005)
        self.assertTrue(os.path.exists(pidfile), "child did not start")
        with open(pidfile) as f:
            pid = int(f.read())
        stop.set()
        th.join(timeout=5)
        self.assertFalse(th.is_alive(), "run_job did not honor stop")
        rc, timed_out, duration = result[0]
        self.assertTrue(timed_out)
        self.assertLess(duration, 5)
        with self.assertRaises(ProcessLookupError):
            os.kill(pid, 0)

    def test_falls_back_when_pidfd_is_unavailable(self):
        stop = threading.Event()
        with mock.patch.object(t.os, "pidfd_open", None, create=True):
            rc, timed_out, _ = t.run_job(
                [sys.executable, "-c", "pass"], 5, os.environ, stop)
        self.assertEqual((rc, timed_out), (0, False))
        with mock.patch.object(t.os, "pidfd_open", side_effect=OSError("unsupported"), create=True):
            started = time.monotonic()
            rc, timed_out, _ = t.run_job(
                [sys.executable, "-c", "import time; time.sleep(30)"], 0.2, os.environ, stop)
            elapsed = time.monotonic() - started
        self.assertTrue(timed_out)
        self.assertEqual(rc, -9)
        self.assertLess(elapsed, 5)


class Case(unittest.TestCase):
    def test_counts_successes_and_raw_timings(self):
        rec = t.run_case("unmanaged", [sys.executable, "-c", "pass"],
                         agents=2, jobs=4, timeout=5, pair=0)
        self.assertEqual((rec["agents"], rec["arm"], rec["pair"]), (2, "unmanaged", 0))
        self.assertEqual(
            (rec["jobs_total"], rec["jobs_ok"], rec["jobs_failed"], rec["timed_out"]),
            (4, 4, 0, 0))
        self.assertEqual(len(rec["jobs"]), 4)
        for j in rec["jobs"]:
            self.assertEqual((j["ok"], j["returncode"], j["timed_out"]), (True, 0, False))
            self.assertGreaterEqual(j["duration_s"], 0)
            self.assertGreaterEqual(j["start_s"], 0)
            self.assertIn(j["worker"], (0, 1))
        self.assertGreater(rec["wall_s"], 0)
        self.assertAlmostEqual(rec["jobs_per_hour"], 4 / rec["wall_s"] * 3600, places=6)

    def test_failures_and_timeouts_are_counted_and_bounded(self):
        failed = t.run_case("unmanaged", [sys.executable, "-c", "import sys; sys.exit(3)"],
                            agents=1, jobs=2, timeout=5)
        self.assertEqual(
            (failed["jobs_ok"], failed["jobs_failed"], failed["timed_out"]), (0, 2, 0))
        self.assertEqual({j["returncode"] for j in failed["jobs"]}, {3})
        started = time.monotonic()
        slow = t.run_case("unmanaged", [sys.executable, "-c", "import time; time.sleep(30)"],
                          agents=1, jobs=1, timeout=0.3)
        elapsed = time.monotonic() - started
        self.assertLess(elapsed, 5)
        self.assertEqual(
            (slow["jobs_ok"], slow["jobs_failed"], slow["timed_out"]), (0, 1, 1))
        self.assertTrue(slow["jobs"][0]["timed_out"])

    def test_argv_is_not_shell_interpreted(self):
        script = "import sys; sys.exit(0 if sys.argv[1:] == ['a', 'b; c'] else 7)"
        rec = t.run_case("unmanaged", [sys.executable, "-c", script, "a", "b; c"],
                         agents=1, jobs=1, timeout=5)
        self.assertEqual((rec["jobs_ok"], rec["jobs"][0]["returncode"]), (1, 0))


def make_run(agents, arm, pair, rate, wall, ok, failed=0, timed_out=0):
    return {"agents": agents, "arm": arm, "pair": pair, "wall_s": wall,
            "jobs_per_hour": rate, "jobs_total": ok + failed, "jobs_ok": ok,
            "jobs_failed": failed, "timed_out": timed_out, "jobs": []}


class Summary(unittest.TestCase):
    def test_medians_ratios_and_failure_totals_per_agent_count(self):
        runs = [
            make_run(1, "unmanaged", 0, 100.0, 10.0, 8, failed=1),
            make_run(1, "hobb", 0, 150.0, 20.0, 12, failed=2, timed_out=1),
            make_run(1, "hobb", 1, 100.0, 20.0, 4, failed=0),
            make_run(1, "unmanaged", 1, 200.0, 5.0, 9, failed=3),
        ]
        rows = t.summarize(runs)
        self.assertEqual([r["agents"] for r in rows], [1])
        row = rows[0]
        self.assertEqual(row["pairs"], 2)
        self.assertEqual(row["unmanaged"]["median_jobs_per_hour"], 150.0)
        self.assertEqual(row["hobb"]["median_jobs_per_hour"], 125.0)
        self.assertEqual(row["unmanaged"]["median_wall_s"], 7.5)
        self.assertEqual(row["hobb"]["median_wall_s"], 20.0)
        self.assertEqual(row["pair_ratios"], [1.5, 0.5])
        self.assertEqual(row["median_ratio"], 1.0)
        self.assertAlmostEqual(row["ratio_of_medians"], 125.0 / 150.0)
        self.assertEqual(row["unmanaged"]["jobs_failed"], 4)
        self.assertEqual(row["hobb"]["jobs_failed"], 2)
        self.assertEqual(row["hobb"]["timed_out"], 1)
        self.assertEqual(row["unmanaged"]["jobs_ok"], 17)

    def test_separates_agent_counts_and_ignores_missing_or_zero_baseline(self):
        runs = [
            make_run(4, "unmanaged", 0, 0.0, 1.0, 0, failed=1),
            make_run(4, "hobb", 0, 40.0, 1.0, 1),
            make_run(8, "unmanaged", 0, 80.0, 1.0, 2),
            make_run(2, "hobb", 0, 10.0, 1.0, 1),
        ]
        rows = {r["agents"]: r for r in t.summarize(runs)}
        self.assertEqual(sorted(rows), [2, 4, 8])
        four = rows[4]
        self.assertEqual(four["pairs"], 1)
        self.assertEqual(four["pair_ratios"], [None])
        self.assertIsNone(four["median_ratio"])
        self.assertIsNone(four["ratio_of_medians"])
        self.assertEqual(rows[2]["pairs"], 0)
        self.assertIsNone(rows[2]["unmanaged"]["median_jobs_per_hour"])
        self.assertEqual(rows[2]["hobb"]["median_jobs_per_hour"], 10.0)
        self.assertEqual(rows[8]["hobb"]["jobs_ok"], 0)


class EndToEnd(unittest.TestCase):
    def fake_hobb(self, td, body):
        path = os.path.join(td, "hobb")
        with open(path, "w") as f:
            f.write(f"#!{sys.executable}\n" + body)
        os.chmod(path, 0o755)
        return path

    def test_tiny_benchmark_writes_raw_json_and_alternates(self):
        td = tempfile.TemporaryDirectory()
        self.addCleanup(td.cleanup)
        log = os.path.join(td.name, "calls.log")
        hobb = self.fake_hobb(td.name, f"""
import os, sys
args = sys.argv[1:]
with open({log!r}, "a") as f:
    f.write(" ".join(args) + "\\n")
if args[:2] != ["run", "--require-limits"]:
    sys.exit(67)
i = args.index("--")
os.execvp(args[i+1], args[i+1:])
""")
        out = os.path.join(td.name, "out.json")
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            rc = t.main([hobb, "--agents", "1,2", "--pairs", "2", "--jobs", "2",
                         "--timeout", "15", "--out", out, "--",
                         sys.executable, "-c", "pass"])
        self.assertEqual(rc, 0)
        with open(out) as f:
            doc = json.load(f)
        pairs = [(r["agents"], r["pair"], r["arm"]) for r in doc["runs"]]
        self.assertEqual(pairs, [
            (1, 0, "unmanaged"), (1, 0, "hobb"), (1, 1, "hobb"), (1, 1, "unmanaged"),
            (2, 0, "unmanaged"), (2, 0, "hobb"), (2, 1, "hobb"), (2, 1, "unmanaged")])
        for r in doc["runs"]:
            self.assertEqual((r["jobs_total"], r["jobs_ok"], r["jobs_failed"]), (2, 2, 0))
            self.assertEqual(len(r["jobs"]), 2)
            self.assertTrue(all("duration_s" in j and "start_s" in j for j in r["jobs"]))
        self.assertEqual([s["agents"] for s in doc["summary"]], [1, 2])
        for s in doc["summary"]:
            self.assertEqual(len(s["pair_ratios"]), 2)
            self.assertIsNotNone(s["median_ratio"])
        with open(log) as f:
            calls = f.read().splitlines()
        self.assertEqual(len(calls), 8)
        self.assertTrue(all(c.startswith("run --require-limits --mem 256M --cpus 1 -- ")
                            for c in calls))

    def test_records_hobb_failures_without_crashing(self):
        td = tempfile.TemporaryDirectory()
        self.addCleanup(td.cleanup)
        hobb = self.fake_hobb(td.name, "import sys\nsys.exit(69)\n")
        out = os.path.join(td.name, "out.json")
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            rc = t.main([hobb, "--agents", "1", "--pairs", "1", "--jobs", "1",
                         "--timeout", "15", "--out", out, "--",
                         sys.executable, "-c", "pass"])
        self.assertEqual(rc, 0)
        with open(out) as f:
            doc = json.load(f)
        row = doc["summary"][0]
        self.assertEqual((row["unmanaged"]["jobs_ok"], row["hobb"]["jobs_ok"]), (1, 0))
        self.assertEqual(row["hobb"]["jobs_failed"], 1)
        self.assertEqual(row["pair_ratios"], [0.0])
        self.assertEqual(row["median_ratio"], 0.0)


if __name__ == "__main__":
    unittest.main()
