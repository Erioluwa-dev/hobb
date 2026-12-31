# Hobb development logbook

Record the evidence, the decision and the test that could change it. Add new entries at the top. Link the change and its results when a test runs.

## 2026-12-31 | Phase 7 preview builds

We combined the open drafts locally at `f8dc47f`. We built the CLI twice
with Go 1.27.5 on Linux. All six archives had identical SHA-256 digests
across builds. Each contained the expected executable, README and license.
We checked the file format and architecture for each target. The extracted
Linux x64 binary ran `help` and `doctor`. The latter found the system manager
and both CPU and memory controllers.

These are unsigned local previews. Test the other five binaries on their
target systems before publishing. WSL and physical GPUs remain untested.

## 2026-12-31 | Phase 6 queue timings

The [paired trials](../bench/results/queue/README.md) found a one-second
retry delay on short jobs. Retrying after 50 ms and doubling the delay up
to one second more than doubled throughput with eight workers compared
with the previous Hobb version. The unmanaged workload was still faster.
Measure longer builds under memory pressure before changing the defaults
for automatic reservations.

## 2026-12-31 | Phase 4 destination reservations

We ran `118daf4` on two disposable Daytona Debian 13 machines with four
logical CPUs and 4 GiB each. Strict mode refused to launch with exit 69
until the systemd manager could apply the CPU and memory controls.

Two selections on the same pair of reports chose alpha. We submitted two
four-CPU jobs there through the Daytona CLI with strict limits. The first
held all CPUs and the second queued. The second started after the first
finished. All CPUs became available and the queue emptied. See the
[recorded reports and timestamps](../bench/results/fleet/selection.txt).

Hobb did not log in to either machine. A trusted caller chose the destination
from a fixed list and requested a reservation there. Keep remote execution
under the caller's control. Neither machine had a GPU.

## 2026-12-31 | Phase 5 automatic memory reservations

On a four CPU Daytona Linux sandbox, six warm Go test runs with a 96 MiB
allocation suggested 151 MiB. A cold run had no history and refused to start.
We paired fixed 512 MiB reservations with automatic reservations for 80,
96, 112 and 160 MiB allocations. Both policies used a 512 MiB cap. All eight
runs finished. Automatic reservations were 151, 151, 151 and 164 MiB.
After the last run the range was too wide for another suggestion.

Keep this opt-in. The command type alone cannot predict a change in input
size. Test cold builds and multiple projects before considering a default.

## 2026-12-31 | Phase 2 memory estimates

We tried the advisory estimate on Linux at `c171844`. The test allocated
a 96 MiB byte slice and wrote one byte every 4 KiB. We ran
`go test -count=1 .` in a temporary module. The first run warmed the build
cache without `--learn`. The estimate still showed zero samples.

We then recorded six runs with `--learn --cache warm --mem 512M`.
After five runs, Hobb suggested 147 MiB. The sixth run left that suggestion
unchanged. We fixed the reservation at 147 MiB and kept a 512 MiB cap
with `--max 512M` for the next ten runs. All ten succeeded. None exceeded
the reservation. The cold cache group still had zero samples.

| Runs | Peak memory per run in MiB |
| --- | --- |
| Initial six | 114.2, 113.8, 114.3, 115.1, 116.9, 114.6 |
| Next ten | 118.1, 112.6, 113.9, 114.7, 112.3, 113.6, 115.5, 113.9, 114.5, 115.8 |

This exercise used a small test with stable memory demand. It measured no
throughput gain. Before enabling automatic reservations, compare predictions
against fixed reservations on changing workloads, including cold builds,
larger test suites and jobs that hit their caps. Count underestimates and
failed jobs as well as unused reservations.
Before each phase PR and before starting the next phase, report what changed,
what passed, what remains untested and what comes next. Keep PRs in draft.

## 2026-12-31 | Phase 3 installation and platform checks

We started this phase on main at `260edae` so it can be reviewed independently
of the Phase 2 draft. We installed Hobb under a temporary Linux home, ran
`hobb doctor --json` with and without Git and systemctl on PATH, then removed
the install. Both reports parsed. Neither created a state directory or claimed
that the machine had enforced limits.

Linux tests and race checks passed. A slow directory read sometimes left
`hobb reclaim` reporting a complete result after the deadline. The regression
test passed 15 consecutive runs after the fix.

The CLI compiled for Linux, Windows and macOS on x64 and ARM64. These were
temporary builds. Windows installer and upgrade tests need a Windows runner.
Native macOS and WSL testing, package managers and release binaries remain open.

## 2026-12-31 | Final milestone after Phase 4

Build versioned Hobb binaries so developers can install the CLI without Go.
Start with Linux and Windows on x86-64. Target ARM64 on both systems and
macOS on Apple silicon and Intel where native testing is available.

Build each archive from the same commit. Include the license, installation
instructions and a list of supported commands. Generate SHA-256 checksums.
On each target, verify the download, unpack it on a clean machine without Go,
run `hobb help` and test the commands advertised for that platform. Record
any gaps, especially where systemd or Linux resource controls are unavailable.

Prepare a draft GitHub release with the tested archives, checksums and upgrade
instructions. Keep publication separate from building the binaries.

## 2026-12-31 | Interrupting a job during a marker write

The first 24-hour attempt stopped at start 240. The test read a marker
while the child was still flushing it to disk. The test sent SIGINT, and
the interrupted writer removed the marker. We reproduced that sequence
locally. The missing file did not prove that the job had failed to start.

Commit `6c110ba` writes to a temporary file and closes it before publishing
the marker with an exclusive hard link. A second writer cannot overwrite it.
The test now checks the interrupted process's exit status as well.

We restarted the 24-hour test on a fresh two-core Daytona sandbox with
4 GiB of RAM and real systemd. The pilot and the aborted attempt do not
count toward the new run.

## 2026-12-30 | Phase 1 strict limits and replay results

This entry documents the optional
`hobb run --require-limits` mode and updates the synthetic decision results.

### What changed

* `hobb run --require-limits` is optional. Without the flag, hobb warns and runs the
  command without limits as before.
* With the flag, a limit setup failure prints `NOT started` and exits 69. Exit 75
  still means no room within `--wait` and the command did not start. hobb does not
  retry automatically. If the command starts, its own exit code is returned,
  including arbitrary child codes.
* Limit verification reads `memory.max` and `cpu.weight` from the job's cgroup
  and rejects missing or different values. It does not verify a hard CPU quota.

### Observed results

* `hobb run --mem 1G --cpus 1 -- go test -v ./internal/replay` passed: all 55
  synthetic situations matched, including 13 of 13 alert cases, with 0 false
  alarms, 0 misses and 0 known misses. This is a synthetic decision suite. It does
  not measure real reliability, failure rates, host behavior or cleanup safety.
### Daytona pilot on December 30

A Debian 13 sandbox had two cores, four logical CPUs and 4 GiB of RAM.
We started a real systemd manager in its own PID and cgroup namespaces.
The manager accepted settings even when Linux had no controller files for
the job. We enabled CPU and memory control before testing.

* A 30-minute pilot on `6b98c74` started 732 jobs across four simulated agents.
  Each child checked a 256 MiB cap and CPU weight 100, touched 32 MiB and
  wrote an exclusive marker. We killed 37 launchers after their markers appeared.
  After each batch the budget showed no holders or waiters. An unrelated
  process stayed alive. The pilot did not run models or real builds.
* The pilot checked limits inside each child. In `c0d96c1` Hobb checked
  before launch. With no manager, and again with the controller files hidden
  from Hobb, strict mode exited 69 without writing the marker. With the
  controllers visible, a 160 MiB allocation under a 96 MiB cap ended with
  exit 137. Hobb reported the job's own cap and the reservation cleared.
* The [repeatable test](../bench/phase1_soak.py) adds a heartbeat and interrupts
  launchers with SIGINT. Its separate trial on `c0d96c1` passed 32 starts in
  15 seconds. On an isolated Linux host with systemd and four free logical
  CPUs, run it outside an existing Hobb job so it can create its own scopes.

```sh
python3 bench/phase1_soak.py --hobb /path/to/hobb --seconds 1800
```

Record the 24-hour result separately. These trials test reservation recovery,
not the accuracy of automatic cleanup or the speed of a project build.

## 2026-12-30 | Can an agent tell whether its job is protected?

**Decision proposed.** Give an agent a way to require resource limits before it starts a job. Then teach it how much to reserve. A good memory estimate cannot protect a shared machine if the operating system never applies the limit.

### What the review said

The developer evaluation supplied on December 30 rated Hobb B+. The reviewer could read the repository and CI results but a certificate error prevented a local run. These scores reflect one reviewer's judgment. They do not measure failure rates.

| Area | Score out of 10 |
| --- | ---: |
| Overall | 7.5 |
| Relevance to AI development | 9.3 |
| Core usefulness | 8.7 |
| Technical design | 8.2 |
| Open source potential | 8.8 |
| Developer experience | 7.5 |
| Reliability | 6.5 |
| General applicability | 6.1 |
| Production readiness | 5.5 |
| Agent development | 8.8 |
| Long term potential | 9.2 |

The reviewer saw the strongest fit on shared machines, especially small servers running several agents. The review compared Hobb's job ownership and reservations with session analytics in abtop and agtop, system monitoring in htop and btop, and resource controls in systemd and Docker. It cited [our own comparison](details.md#compared-with-abtop-and-agtop). The reviewer did not repeat that test.

### What we can verify in the repo

* [The shared budget](../README.md#when-two-agents-see-the-same-free-memory) distinguishes a busy machine from a machine that cannot apply limits. A busy machine can return exit code 75 without starting the job. By default, a limit setup failure can start the job after a warning; the optional `--require-limits` mode in the entry above exits 69 instead.
* [Agent setup](../README.md#other-agents) uses hooks for Claude Code. Other agents can skip the instructions. Even a strict option on `hobb run` would only cover commands that use it.
* Hobb found 12 of 12 sessions and attributed 3 of 4 planted jobs. An unmatched job and a job assigned to the wrong agent carry different risks. Record them separately before allowing automatic cleanup.
* The [decision tests](../internal/replay/replay_test.go) got 55 of 55 synthetic cases right, including 13 of 13 alert cases. These are synthetic decision tests, separate from real reliability and not a measure of failure rates.
* [Repeated MCP budget checks](details.md#repeated-agent-requests) took 16 ms at the median, down from 326 ms. The slowest 5% of advice requests still need investigation. The 95th percentile rose from 655 to 740 ms in a small sample. These tests measured requests, not completed builds.

### First experiments, in order

| Priority | Change to test | Evidence needed |
| --- | --- | --- |
| 1 | Add an opt-in `hobb run --require-limits` mode. Keep today's default. | Simulate missing systemd, denied permissions and partial setup. A test command that writes a file must never run on failure. Release the reservation. Give agents a distinct reason so they do not retry a setup error as if the machine were busy. |
| 2 | Recheck ownership immediately before cleanup or throttling. Audit existing checks first. | Reuse a process ID, exit the parent, restart the agent and share a listener. Record correct, unknown and wrong owners. No test may interrupt an unrelated process. |
| 3 | Test recovery and agent coverage for 24 hours on a disposable Linux host. | Kill waiting and running clients, restart the watcher and interrupt sampling. Check for stale reservations, duplicate starts and missed alerts. Count commands that bypass Hobb for each agent. Include an unrelated job that must keep running. |
| 4 | Make installation and platform limits reproducible. | Test a versioned binary, checksum, upgrade and rollback on a clean host. Publish which commands can observe, reserve and enforce on Linux, Windows, WSL and macOS. Leave untested cells marked unknown. |

Start with the command that writes a file. A warning alone cannot tell an agent whether it is safe to retry a command with side effects. If Hobb cannot establish whether a job started, report that uncertainty explicitly.

### How much should an agent reserve?

These commands are proposals. The [existing optional history](details.md#history) records project usage. A project total cannot tell us how much memory one test command needs.

1. Collect opt-in measurements per project and command type. Keep peak memory, CPU time, elapsed time, outcome and sample count. Exclude command arguments, secrets and environment values. Separate cold builds from warm builds. A job killed at its cap gives a lower bound on demand.
2. Try `hobb estimate -- go test ./...` in advisory mode. Show the sample count, expected range and uncertainty. Ask for an explicit reservation if the evidence is weak. Compare each prediction with the next run before learning from it.
3. Try `hobb run --auto -- go test ./...` only after estimates beat a fixed reservation on unseen runs without increasing failed builds. Keep the memory reservation separate from the hard cap. Recheck capacity at launch.
4. Offer waiting time estimates and explain wasted reservations. Suggest lower concurrency or smaller batches only for supported tools. Ask before changing a command. An agent can work on another task while it waits.

Defer cloud execution and scheduling across machines until local recovery works. Investigate container ownership before controlling processes inside containers. Track disk I/O and GPU demand separately before proposing limits. The review gave these needs priority over a GUI.

### How we will test the 2x goal

Run the same build and test queue with 1, 2, 4 and 8 agents on an isolated host. Compare unmanaged runs, explicit Hobb reservations and eventually automatic reservations. Fix the hardware, code revision and cache state. Alternate run order. Repeat each case and publish raw results, including timeouts and failures.

Count successful jobs per hour. Count each job once even if it retries. Compare each agent count with its own unmanaged baseline. Report queue time, peak memory, cap kills, resource failures and unrelated process interruptions alongside throughput. Ask an outside developer to repeat the test on different hardware.

| Proposed target | How to score it |
| --- | --- |
| Twice the throughput | Divide successful jobs per hour by the baseline rate. |
| 50% less unused reservation | Compare unused reserved memory over time per successful job. |
| 90% fewer resource failures | Compare the share of submitted jobs that fail for resource reasons. Report counts when the baseline is zero. |
| Median repeated budget check under 10 ms | Repeat [the paired benchmark](../bench/repeated.py) and publish the 95th percentile too. |
| Memory prediction error below 15% | Report median absolute percentage error on unseen successful runs. Report underestimates and cap kills separately. |
| No host freezes | Monitor a heartbeat outside the test host. Investigate every gap and report total hours observed. |

These are goals. The current request benchmarks cannot establish any of them.

### Next entry

Record the date, commit, OS, agent, workload, expected result, observed result and decision. Include the failing case and a link to the raw data. Start with the limit setup failure test.

### 2026-12-31. Phase 4 host selection

On Linux at `986fb73`, I compared a live local report with a simulated
second machine. The local machine had one free CPU and about 2.9 GiB free.
The simulated machine had four free CPUs and 8 GiB free. For a job that
needed one CPU and 1 GiB, Hobb picked the second machine as expected.

A missing queue count used to look like an empty queue. Hobb now rejects
incomplete reports. In the command test, duplicate names, a missing queue
count and a future timestamp returned 2. A stale report, a queued host
and a GPU request with no reading each returned 75 when tested alone.
The [input tests](../internal/fleet/decode_test.go) cover ambiguous fields.

Keep selection advisory. Two agents can pick the same host before either
reserves it. Next, test simultaneous requests on two real machines and
verify that the destination queues the second job when only one fits.
Check GPU readings against a physical device before relying on them.
