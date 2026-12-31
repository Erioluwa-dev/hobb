#!/usr/bin/env python3
"""Linux soak test for real hobb systemd scopes.

Runs four parallel `hobb run --require-limits --mem 256M --cpus 1` jobs in
separate sessions. Each child verifies its cgroup v2 limits, touches 32 MiB,
creates an exclusive marker and sleeps briefly. Every twentieth start is
interrupted after its marker appears. An unrelated sentinel process and the
isolated reservation ledger are checked after every batch.

This script only takes real systemd scopes. It refuses non-Linux hosts, hosts
without cgroup v2/systemd, hosts with live hobb.slice jobs, and hosts without
room for all four jobs. Use it on a disposable/isolated Linux host.

  python3 bench/phase1_soak.py --hobb ~/.local/bin/hobb --seconds 1800
"""
import argparse
import json
import math
import os
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import time
from pathlib import Path

MEM = "256M"
MEM_BYTES = 256 << 20
CPUS = 1
CPU_WEIGHT = min(CPUS * 100, 10000)
PARALLEL = 4
TOUCH_BYTES = 32 << 20
SLEEP_SECONDS = 1.5
INTERRUPT_EVERY = 20
BATCH_TIMEOUT = 180.0
STALE_TIMEOUT = 10.0
COMMAND_TIMEOUT = 20.0
SENTINEL_INTERVAL = 0.1
CGROUP_ROOT = "/sys/fs/cgroup"

SENTINEL_CODE = """
import json, os, sys, time
path = sys.argv[1]
seq = 0
while True:
    seq += 1
    tmp = f"{path}.{os.getpid()}.tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump({"seq": seq, "pid": os.getpid()}, f)
        f.flush()
    os.replace(tmp, path)
    time.sleep(@INTERVAL@)
""".replace("@INTERVAL@", repr(SENTINEL_INTERVAL))


class SoakError(Exception):
    """A clear, user-facing failure of the soak or host precondition."""


class ChildError(Exception):
    """A failure reported by one job child."""


def batch_sessions():
    return tuple(f"agent-{i:03d}" for i in range(1, PARALLEL + 1))


def should_interrupt(start_index):
    return start_index > 0 and start_index % INTERRUPT_EVERY == 0


def launch_command(hobb, session, marker, python, script):
    return [
        hobb, "run", "--require-limits", "--mem", MEM, "--cpus", str(CPUS),
        "--session", session, "--",
        python, script, "--child", str(marker), str(MEM_BYTES), str(CPU_WEIGHT),
        session, str(SLEEP_SECONDS),
    ]


# Kept as a descriptive alias for tests and readers.
build_launch_command = launch_command


def unified_cgroup_path(text):
    paths = []
    for line in text.splitlines():
        parts = line.split(":", 2)
        if len(parts) == 3 and parts[0] == "0" and parts[1] == "":
            paths.append(parts[2])
    if len(paths) != 1 or not paths[0].startswith("/"):
        raise ChildError("not running in a cgroup v2 unified hierarchy (no 0:: path in /proc/self/cgroup)")
    return paths[0]


def verify_scope_limits(rel, expected_mem, expected_weight, session, cgroup_root=CGROUP_ROOT):
    parts = [p for p in rel.split("/") if p]
    if "hobb.slice" not in parts:
        raise ChildError(f"cgroup {rel} is not inside hobb.slice")
    name = parts[-1] if parts else ""
    want = re.compile(r"^hobb-" + re.escape(session) + r"-[0-9a-f]{8}\.scope$")
    if not want.match(name):
        raise ChildError(f"scope {name!r} is not a transient hobb scope for session {session}")
    root = Path(cgroup_root)
    if not (root / "cgroup.controllers").is_file():
        raise ChildError(f"cgroup v2 hierarchy is not mounted at {cgroup_root}")
    path = root / rel.lstrip("/")
    try:
        memory = (path / "memory.max").read_text(encoding="utf-8").strip()
    except OSError as e:
        raise ChildError(f"cannot read {path}/memory.max: {e}") from e
    if memory != str(expected_mem):
        raise ChildError(f"memory.max is {memory!r}, expected {expected_mem}")
    try:
        weight = (path / "cpu.weight").read_text(encoding="utf-8").strip()
    except OSError as e:
        raise ChildError(f"cannot read {path}/cpu.weight: {e}") from e
    if weight != str(expected_weight):
        raise ChildError(f"cpu.weight is {weight!r}, expected {expected_weight}")
    return str(path)


def touch_memory(size):
    buf = bytearray(size)
    for offset in range(0, size, 4096):
        buf[offset] = 1
    return buf


def create_exclusive_marker(path, data):
    parent = os.path.dirname(path)
    if parent:
        os.makedirs(parent, exist_ok=True)
    directory = parent or "."
    fd, tmp = tempfile.mkstemp(prefix=".marker-", suffix=".tmp", dir=directory)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            json.dump(data, f, sort_keys=True)
            f.write("\n")
            f.flush()
            os.fsync(f.fileno())
        try:
            os.link(tmp, path)
        except FileExistsError as e:
            raise ChildError(f"exclusive marker already exists: {path}") from e
    finally:
        try:
            os.unlink(tmp)
        except OSError:
            pass


def proc_start_ticks(pid):
    try:
        raw = Path(f"/proc/{pid}/stat").read_text(encoding="utf-8")
    except OSError:
        return None
    close = raw.rfind(")")
    if close < 0:
        return None
    fields = raw[close + 2:].split()
    if len(fields) < 20 or fields[0] in ("Z", "X"):
        return None
    try:
        return int(fields[19])
    except ValueError:
        return None


def pid_is_same(pid, start_ticks):
    return isinstance(pid, int) and isinstance(start_ticks, int) and proc_start_ticks(pid) == start_ticks


def child_main(argv):
    if len(argv) != 5:
        raise ChildError("child needs: marker memory_bytes cpu_weight session sleep_seconds")
    marker, memory_s, weight_s, session, sleep_s = argv
    expected_mem, expected_weight, sleep_for = int(memory_s), int(weight_s), float(sleep_s)
    rel = unified_cgroup_path(Path("/proc/self/cgroup").read_text(encoding="utf-8"))
    verify_scope_limits(rel, expected_mem, expected_weight, session)
    buf = touch_memory(TOUCH_BYTES)
    started = proc_start_ticks(os.getpid())
    create_exclusive_marker(marker, {
        "pid": os.getpid(),
        "start_ticks": started,
        "session": session,
        "cgroup": rel,
        "memory_max": expected_mem,
        "cpu_weight": expected_weight,
        "touched_bytes": len(buf),
        "at": time.time(),
    })
    try:
        time.sleep(sleep_for)
    except KeyboardInterrupt:
        return 130
    _ = buf[0]
    return 0


def run_child_cli(argv):
    try:
        return child_main(argv)
    except KeyboardInterrupt:
        return 130
    except ChildError as e:
        print(f"phase1_soak child: {e}", file=sys.stderr, flush=True)
        return 2


def stale_reservations(budget, sessions):
    wanted = set(sessions)
    out = []
    for field in ("holding", "waiting"):
        entries = budget.get(field) or []
        if not isinstance(entries, list):
            continue
        for entry in entries:
            if isinstance(entry, dict) and entry.get("session") in wanted:
                out.append((field, entry))
    return out


def check_self_cgroup(rel):
    if "hobb.slice" in [p for p in rel.split("/") if p]:
        raise SoakError(
            f"this soak process is already inside hobb.slice ({rel}); "
            "start it from a normal login/agent scope so real new scopes are created")


def check_no_live_hobb_slices(paths):
    if paths:
        raise SoakError(
            "host is not isolated: hobb.slice already has live processes or reservations at "
            + ", ".join(paths) + "; use a disposable/isolated Linux host")


def check_budget_room(budget):
    try:
        free_mem = int(budget["memory_free_bytes"])
        free_cpus = int(budget["cpus_free"])
    except (KeyError, TypeError, ValueError) as e:
        raise SoakError("hobb budget --json is missing memory_free_bytes or cpus_free") from e
    need_mem = PARALLEL * MEM_BYTES
    need_cpus = PARALLEL * CPUS
    if free_mem < need_mem or free_cpus < need_cpus:
        raise SoakError(
            f"host lacks room for {PARALLEL} parallel {MEM}/{CPUS}-cpu jobs: "
            f"budget shows {free_mem >> 20} MiB and {free_cpus} cpus free, "
            f"need {need_mem >> 20} MiB and {need_cpus} cpus")


def find_live_hobb_slices(cgroup_root=CGROUP_ROOT):
    root = Path(cgroup_root)
    candidates = [root / "hobb.slice"]
    try:
        candidates.extend(root.glob("user.slice/user-*.slice/user@*.service/hobb.slice"))
    except OSError:
        pass
    live = []
    seen = set()
    for path in candidates:
        key = str(path)
        if key in seen or not path.is_dir():
            continue
        seen.add(key)
        try:
            procs = (path / "cgroup.procs").read_text(encoding="utf-8").strip()
            events_path = path / "cgroup.events"
            events = events_path.read_text(encoding="utf-8") if events_path.is_file() else ""
        except OSError as e:
            raise SoakError(f"cannot inspect {path}: {e}") from e
        if procs or "populated 1" in events.splitlines():
            live.append(key)
    return live


def preflight_static(hobb):
    if not sys.platform.startswith("linux"):
        raise SoakError("Linux only: this soak requires real systemd scopes and cgroup v2")
    if not Path("/run/systemd/system").is_dir():
        raise SoakError("systemd is not running (/run/systemd/system is missing); real systemd scopes are required")
    if not Path(CGROUP_ROOT, "cgroup.controllers").is_file():
        raise SoakError(f"cgroup v2 unified hierarchy is not mounted at {CGROUP_ROOT}")
    try:
        self_rel = unified_cgroup_path(Path("/proc/self/cgroup").read_text(encoding="utf-8"))
    except (OSError, ChildError) as e:
        raise SoakError(f"cannot determine this process's cgroup v2 path: {e}") from e
    check_self_cgroup(self_rel)
    check_no_live_hobb_slices(find_live_hobb_slices())
    resolved = shutil.which(hobb)
    if not resolved:
        raise SoakError(f"--hobb is not an executable file: {hobb}")
    return resolved


def read_budget(hobb, env):
    try:
        p = subprocess.run(
            [hobb, "budget", "--json"], env=env, capture_output=True, text=True,
            timeout=COMMAND_TIMEOUT, stdin=subprocess.DEVNULL)
    except (OSError, subprocess.TimeoutExpired) as e:
        raise SoakError(f"cannot run `{hobb} budget --json`: {e}") from e
    if p.returncode != 0:
        said = (p.stderr or p.stdout).strip()
        raise SoakError(f"`hobb budget --json` failed with exit {p.returncode}: {said[:600]}")
    try:
        data = json.loads(p.stdout)
    except json.JSONDecodeError as e:
        raise SoakError(f"`hobb budget --json` returned invalid JSON: {e}: {p.stdout[:200]!r}") from e
    if not isinstance(data, dict):
        raise SoakError("`hobb budget --json` did not return a JSON object")
    return data


def read_heartbeat(path):
    try:
        with open(path, encoding="utf-8") as f:
            data = json.load(f)
        return int(data["seq"])
    except (OSError, ValueError, KeyError, TypeError, json.JSONDecodeError):
        return None


def read_marker(path):
    try:
        with open(path, encoding="utf-8") as f:
            data = json.load(f)
    except (OSError, ValueError, json.JSONDecodeError):
        return None
    return data if isinstance(data, dict) else None


def log_tail(path, limit=1200):
    try:
        text = Path(path).read_text(encoding="utf-8", errors="replace").strip()
    except OSError:
        return "(no log)"
    if len(text) > limit:
        text = "..." + text[-limit:]
    return text or "(empty log)"


def stop_process_group(proc, grace=3.0):
    if proc is None or proc.poll() is not None:
        return
    try:
        os.killpg(proc.pid, signal.SIGTERM)
    except (ProcessLookupError, PermissionError, OSError):
        pass
    try:
        proc.wait(timeout=grace)
        return
    except subprocess.TimeoutExpired:
        pass
    try:
        os.killpg(proc.pid, signal.SIGKILL)
    except (ProcessLookupError, PermissionError, OSError):
        pass
    try:
        proc.wait(timeout=grace)
    except subprocess.TimeoutExpired:
        pass


def stop_verified_pid(pid, start_ticks, grace=2.0):
    if not pid_is_same(pid, start_ticks):
        return
    try:
        os.kill(pid, signal.SIGTERM)
    except (ProcessLookupError, PermissionError, OSError):
        return
    end = time.monotonic() + grace
    while time.monotonic() < end:
        if not pid_is_same(pid, start_ticks):
            return
        time.sleep(0.05)
    if pid_is_same(pid, start_ticks):
        try:
            os.kill(pid, signal.SIGKILL)
        except (ProcessLookupError, PermissionError, OSError):
            pass


class Running:
    def __init__(self, index, session, marker, interrupt, cmd, proc, log):
        self.index = index
        self.session = session
        self.marker = Path(marker)
        self.interrupt = interrupt
        self.cmd = cmd
        self.proc = proc
        self.log = log
        self.log_path = Path(log.name)
        self.signaled = False
        self.returncode = None


class Soak:
    def __init__(self, hobb, tmp, env):
        self.hobb = hobb
        self.tmp = Path(tmp)
        self.env = env
        self.markers = self.tmp / "markers"
        self.logs = self.tmp / "logs"
        self.markers.mkdir(parents=True, exist_ok=True)
        self.logs.mkdir(parents=True, exist_ok=True)
        self.active = []
        self.sentinel = None
        self.sentinel_log = None
        self.heartbeat = None
        self.last_seq = 0

    def start_sentinel(self):
        self.heartbeat = self.tmp / "sentinel.json"
        self.sentinel_log = open(self.logs / "sentinel.log", "wb")
        try:
            self.sentinel = subprocess.Popen(
                [sys.executable, "-c", SENTINEL_CODE, str(self.heartbeat)],
                stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                stderr=self.sentinel_log, env=self.env, start_new_session=True)
        except OSError as e:
            self.sentinel_log.close()
            self.sentinel_log = None
            raise SoakError(f"cannot start unrelated sentinel: {e}") from e
        end = time.monotonic() + 5.0
        while time.monotonic() < end:
            if self.sentinel.poll() is not None:
                raise SoakError(
                    f"unrelated sentinel exited during startup with code {self.sentinel.returncode}: "
                    + log_tail(self.logs / "sentinel.log"))
            seq = read_heartbeat(self.heartbeat)
            if seq and seq > 0:
                self.last_seq = seq
                return
            time.sleep(0.05)
        raise SoakError("unrelated sentinel did not write its first heartbeat within 5s")

    def verify_sentinel(self):
        if self.sentinel is None or self.sentinel.poll() is not None:
            code = None if self.sentinel is None else self.sentinel.returncode
            raise SoakError(
                f"unrelated sentinel exited during soak (code {code}): "
                + log_tail(self.logs / "sentinel.log"))
        end = time.monotonic() + 2.0
        while time.monotonic() < end:
            seq = read_heartbeat(self.heartbeat)
            if seq is not None and seq > self.last_seq:
                self.last_seq = seq
                return
            time.sleep(0.05)
        raise SoakError(f"unrelated sentinel heartbeat stalled at sequence {self.last_seq}")

    def run_batch(self, start_base, sessions, python, script):
        runnings = []
        ok = False
        try:
            for offset, session in enumerate(sessions):
                index = start_base + offset
                marker = self.markers / f"{index:06d}-{session}.json"
                cmd = launch_command(self.hobb, session, marker, python, script)
                log_path = self.logs / f"{index:06d}-{session}.log"
                log = open(log_path, "wb")
                try:
                    proc = subprocess.Popen(
                        cmd, stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT,
                        env=self.env, start_new_session=True)
                except OSError as e:
                    log.close()
                    raise SoakError(f"cannot start hobb launcher for start {index} ({session}): {e}") from e
                r = Running(index, session, marker, should_interrupt(index), cmd, proc, log)
                runnings.append(r)
                self.active.append(r)

            deadline = time.monotonic() + BATCH_TIMEOUT
            while any(r.proc.poll() is None for r in runnings):
                for r in runnings:
                    if r.interrupt and not r.signaled and read_marker(r.marker) is not None:
                        try:
                            r.proc.send_signal(signal.SIGINT)
                        except ProcessLookupError:
                            pass
                        r.signaled = True
                if time.monotonic() >= deadline:
                    alive = [f"{r.index}/{r.session}" for r in runnings if r.proc.poll() is None]
                    raise SoakError(
                        f"batch starting at start {start_base} timed out after {BATCH_TIMEOUT:g}s; "
                        f"still running: {', '.join(alive)}")
                time.sleep(0.02)

            for r in runnings:
                r.returncode = r.proc.wait(timeout=5)
                if not r.log.closed:
                    r.log.close()

            interrupted = 0
            for r in runnings:
                if r.interrupt:
                    if not r.signaled:
                        raise SoakError(
                            f"start {r.index} ({r.session}) was due to be interrupted, but ended before its marker appeared "
                            f"(exit {r.returncode}); log: {log_tail(r.log_path)}")
                    interrupted += 1
                    if r.returncode not in (-signal.SIGINT, 130):
                        raise SoakError(
                            f"interrupted launcher for start {r.index} ({r.session}) exited {r.returncode}; "
                            "expected SIGINT (-2) or 130")
                elif r.returncode != 0:
                    raise SoakError(
                        f"launcher for start {r.index} ({r.session}) failed with exit {r.returncode}; "
                        f"log: {log_tail(r.log_path)}")

                data = read_marker(r.marker)
                if data is None:
                    raise SoakError(
                        f"start {r.index} ({r.session}) left no readable exclusive marker at {r.marker}; "
                        f"exit {r.returncode}; log: {log_tail(r.log_path)}")
                if (data.get("session") != r.session or data.get("memory_max") != MEM_BYTES
                        or data.get("cpu_weight") != CPU_WEIGHT or data.get("touched_bytes") != TOUCH_BYTES):
                    raise SoakError(
                        f"start {r.index} ({r.session}) marker does not match expected session/limits/touch: {data}")
                pid, ticks = data.get("pid"), data.get("start_ticks")
                if not isinstance(pid, int) or not isinstance(ticks, int):
                    raise SoakError(f"start {r.index} ({r.session}) marker has no pid/start_ticks: {data}")
                end = time.monotonic() + 3.0
                while pid_is_same(pid, ticks) and time.monotonic() < end:
                    time.sleep(0.05)
                if pid_is_same(pid, ticks):
                    raise SoakError(
                        f"child of start {r.index} ({r.session}, pid {pid}) still running after its launcher exited")
            ok = True
            return interrupted, runnings
        finally:
            for r in runnings:
                if not r.log.closed:
                    r.log.close()
            if ok:
                self.active = [r for r in self.active if r not in runnings]

    def wait_no_stale(self, sessions):
        deadline = time.monotonic() + STALE_TIMEOUT
        while True:
            budget = read_budget(self.hobb, self.env)
            stale = stale_reservations(budget, sessions)
            if not stale:
                return budget
            if time.monotonic() >= deadline:
                shown = ", ".join(
                    f"{field}:{entry.get('session')} pid={entry.get('pid')} scope={entry.get('scope')}"
                    for field, entry in stale)
                raise SoakError(f"stale test reservations remain after batch: {shown}")
            time.sleep(0.2)

    def run(self, seconds, sessions, python, script):
        started = time.monotonic()
        deadline = started + seconds
        cycles = starts = interrupts = 0
        last_progress = 0.0
        while time.monotonic() < deadline:
            cycles += 1
            base = starts + 1
            count, _ = self.run_batch(base, sessions, python, script)
            interrupts += count
            starts += len(sessions)
            self.wait_no_stale(sessions)
            self.verify_sentinel()
            elapsed = time.monotonic() - started
            if cycles == 1 or starts % INTERRUPT_EVERY == 0 or elapsed - last_progress >= 30.0:
                print(
                    f"phase1_soak: {elapsed:.1f}s cycles={cycles} starts={starts} "
                    f"interrupted={interrupts} sentinel_seq={self.last_seq}",
                    flush=True)
                last_progress = elapsed
        if cycles == 0:
            raise SoakError("--seconds is too small to run a batch")
        return cycles, starts, interrupts, time.monotonic() - started

    def cleanup(self):
        for r in self.active:
            stop_process_group(r.proc)
            data = read_marker(r.marker)
            if data:
                stop_verified_pid(data.get("pid"), data.get("start_ticks"))
            if not r.log.closed:
                r.log.close()
        self.active = []
        if self.sentinel is not None:
            stop_process_group(self.sentinel)
            self.sentinel = None
        if self.sentinel_log is not None and not self.sentinel_log.closed:
            self.sentinel_log.close()
        self.sentinel_log = None
        if self.tmp.exists():
            shutil.rmtree(self.tmp, ignore_errors=True)


def parse_args(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--seconds", type=float, default=1800,
                        help="how long to soak, in seconds (default: 1800)")
    parser.add_argument("--hobb", required=True, help="path to the hobb binary")
    args = parser.parse_args(argv)
    if not math.isfinite(args.seconds) or args.seconds <= 0:
        parser.error("--seconds must be a positive number")
    return args


def install_signal_handlers():
    def handler(signum, frame):
        raise KeyboardInterrupt
    signal.signal(signal.SIGTERM, handler)


def run_soak(args):
    hobb = preflight_static(args.hobb)
    tmp = Path(tempfile.mkdtemp(prefix="hobb-phase1-soak-"))
    state = tmp / "state"
    state.mkdir(mode=0o700)
    env = os.environ.copy()
    env["HOBB_HOME"] = str(state)
    soak = Soak(hobb, tmp, env)
    try:
        budget = read_budget(hobb, env)
        check_budget_room(budget)
        print(
            f"phase1_soak: hobb={hobb} seconds={args.seconds:g} state={state}",
            flush=True)
        soak.start_sentinel()
        cycles, starts, interrupts, elapsed = soak.run(
            args.seconds, batch_sessions(), sys.executable, str(Path(__file__).resolve()))
        print(
            f"phase1_soak: OK cycles={cycles} starts={starts} interrupted={interrupts} "
            f"elapsed={elapsed:.1f}s sentinel_seq={soak.last_seq}",
            flush=True)
        return 0
    finally:
        soak.cleanup()


def main(argv=None):
    if argv is None:
        argv = sys.argv[1:]
    if argv and argv[0] == "--child":
        return run_child_cli(argv[1:])
    try:
        args = parse_args(argv)
        install_signal_handlers()
        return run_soak(args)
    except SoakError as e:
        print(f"phase1_soak: error: {e}", file=sys.stderr, flush=True)
        return 1
    except KeyboardInterrupt:
        print("phase1_soak: interrupted; cleaned up", file=sys.stderr, flush=True)
        return 130


if __name__ == "__main__":
    sys.exit(main())
