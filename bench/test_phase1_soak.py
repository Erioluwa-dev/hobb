#!/usr/bin/env python3
"""Unit tests for the pure and mocked parts of bench/phase1_soak.py.

Nothing here talks to systemd or starts a real hobb job.
"""
import json
import os
import signal
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import phase1_soak as soak


class ScopeVerification(unittest.TestCase):
    def make_scope(self, memory="268435456", weight="100",
                   rel="/hobb.slice/hobb-agent-001-0123abcd.scope"):
        td = tempfile.TemporaryDirectory()
        self.addCleanup(td.cleanup)
        root = os.path.join(td.name, "cgroup")
        path = os.path.join(root, rel.lstrip("/"))
        os.makedirs(path)
        with open(os.path.join(root, "cgroup.controllers"), "w") as f:
            f.write("cpu memory pids\n")
        with open(os.path.join(path, "memory.max"), "w") as f:
            f.write(memory + "\n")
        with open(os.path.join(path, "cpu.weight"), "w") as f:
            f.write(weight + "\n")
        return root, rel

    def test_accepts_matching_memory_max_cpu_weight_and_scope(self):
        root, rel = self.make_scope()
        got = soak.verify_scope_limits(rel, 256 << 20, 100, "agent-001", cgroup_root=root)
        self.assertEqual(got, os.path.join(root, rel.lstrip("/")))

    def test_rejects_wrong_memory_max(self):
        root, rel = self.make_scope(memory="max")
        with self.assertRaises(soak.ChildError):
            soak.verify_scope_limits(rel, 256 << 20, 100, "agent-001", cgroup_root=root)

    def test_rejects_wrong_cpu_weight(self):
        root, rel = self.make_scope(weight="50")
        with self.assertRaises(soak.ChildError):
            soak.verify_scope_limits(rel, 256 << 20, 100, "agent-001", cgroup_root=root)

    def test_rejects_wrong_session_or_missing_hobb_slice(self):
        root, rel = self.make_scope()
        with self.assertRaises(soak.ChildError):
            soak.verify_scope_limits(rel, 256 << 20, 100, "agent-002", cgroup_root=root)
        with self.assertRaises(soak.ChildError):
            soak.verify_scope_limits("/other.slice/hobb-agent-001-0123abcd.scope",
                                     256 << 20, 100, "agent-001", cgroup_root=root)

    def test_unified_cgroup_parser_requires_cgroup_v2(self):
        self.assertEqual(soak.unified_cgroup_path("0::/hobb.slice/x.scope\n"),
                         "/hobb.slice/x.scope")
        for bad in ("", "12:memory:/x\n", "0::relative\n"):
            with self.subTest(bad=bad):
                with self.assertRaises(soak.ChildError):
                    soak.unified_cgroup_path(bad)


class ChildBehaviours(unittest.TestCase):
    def test_exclusive_marker_refuses_a_second_start(self):
        td = tempfile.TemporaryDirectory()
        self.addCleanup(td.cleanup)
        path = os.path.join(td.name, "marker.json")
        soak.create_exclusive_marker(path, {"session": "agent-001"})
        with self.assertRaises(soak.ChildError):
            soak.create_exclusive_marker(path, {"session": "agent-001"})
        with open(path) as f:
            self.assertEqual(json.load(f), {"session": "agent-001"})

    def test_marker_is_not_visible_at_final_path_during_fsync(self):
        td = tempfile.TemporaryDirectory()
        self.addCleanup(td.cleanup)
        path = os.path.join(td.name, "marker.json")
        real_fsync = os.fsync
        seen = []

        def spy(fd):
            seen.append(os.path.exists(path))
            return real_fsync(fd)

        with mock.patch.object(soak.os, "fsync", side_effect=spy):
            soak.create_exclusive_marker(path, {"session": "agent-001"})
        self.assertEqual(seen, [False])
        self.assertEqual(soak.read_marker(path), {"session": "agent-001"})

    def test_interruption_during_fsync_leaves_no_marker_or_temp(self):
        td = tempfile.TemporaryDirectory()
        self.addCleanup(td.cleanup)
        path = os.path.join(td.name, "marker.json")

        def interrupt(fd):
            raise KeyboardInterrupt

        with mock.patch.object(soak.os, "fsync", side_effect=interrupt):
            with self.assertRaises(KeyboardInterrupt):
                soak.create_exclusive_marker(path, {"session": "agent-001"})
        self.assertFalse(os.path.exists(path))
        self.assertEqual(os.listdir(td.name), [])

    def test_interruption_after_publication_keeps_marker(self):
        td = tempfile.TemporaryDirectory()
        self.addCleanup(td.cleanup)
        path = os.path.join(td.name, "marker.json")
        real_link = os.link

        def link_then_interrupt(src, dst, *args, **kwargs):
            real_link(src, dst, *args, **kwargs)
            raise KeyboardInterrupt

        with mock.patch.object(soak.os, "link", side_effect=link_then_interrupt):
            with self.assertRaises(KeyboardInterrupt):
                soak.create_exclusive_marker(path, {"session": "agent-001"})
        self.assertEqual(soak.read_marker(path), {"session": "agent-001"})
        self.assertEqual(os.listdir(td.name), ["marker.json"])

    def test_duplicate_does_not_overwrite_or_leave_temp_files(self):
        td = tempfile.TemporaryDirectory()
        self.addCleanup(td.cleanup)
        path = os.path.join(td.name, "marker.json")
        soak.create_exclusive_marker(path, {"session": "first"})
        with self.assertRaises(soak.ChildError):
            soak.create_exclusive_marker(path, {"session": "second"})
        self.assertEqual(soak.read_marker(path), {"session": "first"})
        self.assertEqual(os.listdir(td.name), ["marker.json"])

    def test_touch_memory_commits_every_page_in_range(self):
        size = 16 * 4096
        buf = soak.touch_memory(size)
        self.assertEqual(len(buf), size)
        self.assertTrue(all(buf[i] == 1 for i in range(0, size, 4096)))


class LaunchPlan(unittest.TestCase):
    def test_four_parallel_jobs_use_separate_sessions(self):
        self.assertEqual(soak.batch_sessions(), ("agent-001", "agent-002", "agent-003", "agent-004"))

    def test_interrupts_every_twentieth_start_only(self):
        self.assertEqual([i for i in range(1, 41) if soak.should_interrupt(i)], [20, 40])

    def test_launch_command_has_strict_limits_and_sessions(self):
        cmd = soak.build_launch_command(
            hobb="/opt/hobb", session="agent-003",
            marker="/tmp/soak/m.json", python="/usr/bin/python3",
            script="/repo/bench/phase1_soak.py")
        self.assertEqual(cmd[:11], [
            "/opt/hobb", "run", "--require-limits", "--mem", "256M",
            "--cpus", "1", "--session", "agent-003", "--", "/usr/bin/python3"])
        self.assertEqual(cmd[11:], [
            "/repo/bench/phase1_soak.py", "--child", "/tmp/soak/m.json",
            str(256 << 20), "100", "agent-003", "1.5"])
        self.assertNotIn("--outside", cmd)
        self.assertNotIn("--wait", cmd)

    def test_child_and_sentinel_sources_compile(self):
        compile(soak.SENTINEL_CODE, "sentinel", "exec")


class FakeLauncher:
    def __init__(self, returncode):
        self.returncode = returncode
        self.polls = 0
        self.signals = []

    def poll(self):
        self.polls += 1
        return None if self.polls == 1 else self.returncode

    def send_signal(self, signum):
        self.signals.append(signum)

    def wait(self, timeout=None):
        return self.returncode


class InterruptedExitCodes(unittest.TestCase):
    def run_interrupted(self, returncode):
        td = tempfile.TemporaryDirectory()
        self.addCleanup(td.cleanup)
        s = soak.Soak("hobb", td.name, {})
        marker = s.markers / f"{20:06d}-agent-001.json"
        soak.create_exclusive_marker(str(marker), {
            "session": "agent-001",
            "memory_max": soak.MEM_BYTES,
            "cpu_weight": soak.CPU_WEIGHT,
            "touched_bytes": soak.TOUCH_BYTES,
            "pid": 999999,
            "start_ticks": 1,
        })
        fake = FakeLauncher(returncode)
        with mock.patch.object(soak.subprocess, "Popen", return_value=fake):
            interrupted, _ = s.run_batch(20, ("agent-001",), sys.executable, "script")
        self.assertEqual(fake.signals, [signal.SIGINT])
        return interrupted

    def test_accepts_sigint_or_130_for_interrupted_start(self):
        for rc in (-signal.SIGINT, 130):
            with self.subTest(returncode=rc):
                self.assertEqual(self.run_interrupted(rc), 1)

    def test_rejects_other_interrupted_exits(self):
        for rc in (0, 1, -signal.SIGTERM, 137):
            with self.subTest(returncode=rc):
                with self.assertRaises(soak.SoakError):
                    self.run_interrupted(rc)


class StaleReservations(unittest.TestCase):
    def test_finds_only_test_session_entries(self):
        budget = {
            "holding": [
                {"session": "agent-002", "memory_bytes": 1},
                {"session": "unrelated-sentinel", "memory_bytes": 1},
            ],
            "waiting": [{"session": "agent-004", "memory_bytes": 1}],
        }
        stale = soak.stale_reservations(budget, soak.batch_sessions())
        self.assertEqual([u["session"] for _, u in stale], ["agent-002", "agent-004"])

    def test_clean_budget_has_no_stale_test_entries(self):
        budget = {"holding": [{"session": "unrelated-sentinel"}], "waiting": []}
        self.assertEqual(soak.stale_reservations(budget, soak.batch_sessions()), [])


class HostSafety(unittest.TestCase):
    def test_self_inside_hobb_slice_is_refused(self):
        with self.assertRaises(soak.SoakError):
            soak.check_self_cgroup("/hobb.slice/hobb-agent-001-0123abcd.scope")
        soak.check_self_cgroup("/user.slice/user-1000.slice/session-2.scope")

    def test_existing_live_hobb_slice_refused(self):
        with self.assertRaises(soak.SoakError):
            soak.check_no_live_hobb_slices(["/sys/fs/cgroup/hobb.slice"])
        soak.check_no_live_hobb_slices([])

    def test_budget_must_hold_four_parallel_jobs(self):
        good = {"memory_free_bytes": 4 * (256 << 20), "cpus_free": 4}
        soak.check_budget_room(good)
        with self.assertRaises(soak.SoakError):
            soak.check_budget_room({"memory_free_bytes": 4 * (256 << 20) - 1, "cpus_free": 4})
        with self.assertRaises(soak.SoakError):
            soak.check_budget_room({"memory_free_bytes": 4 * (256 << 20), "cpus_free": 3})


if __name__ == "__main__":
    unittest.main()
