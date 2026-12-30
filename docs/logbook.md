# Hobb development logbook

Record the evidence, the decision and the test that could change it. Add new entries at the top. Link the change and its results when a test runs.

## 2026-12-30 | Phase 1 strict limits and replay results

**Recorded.** Base commit `af398bf`. This entry documents the optional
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
* December 30 Daytona observation: systemd accepted the limit settings while the
  cgroup controllers were disabled. The test is still ongoing, so no result is
  claimed.

### Next entry

Repeat the limit setup failure check on the Daytona host and record the commit,
OS, observed systemd and cgroup state, expected result and decision.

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
