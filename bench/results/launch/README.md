# Linux launch costs

We used one disposable Daytona Debian 13 sandbox with four logical CPUs,
4 GiB of RAM, systemd and cgroup v2. Both Hobb binaries used Go 1.27.5 with
CGO disabled. The baseline was the combined phase draft at `b7671ee`.

## Cost of a strict launch

We timed 40 launches of `/usr/bin/true` per build and condition, alternating
which build ran first. Both requested one CPU and 256 MiB with verified limits.
The candidate at `9cbfbc1` follows the caller's parent chain when identifying
an agent. It still checks the full table if the chain is incomplete.

| Extra idle processes | Baseline median | Candidate median |
| ---: | ---: | ---: |
| 0 | 20.41 ms | 20.18 ms |
| 200 | 23.76 ms | 20.31 ms |

With 200 sleeping processes, median launch time fell 14.5%. The idle processes
increase the cost of scanning the process table without adding CPU pressure.
See [launch samples](startup.jsonl).

## Throughput on a lightly loaded host

We tested the parent lookup change at `bb3a51d` before the final reduction in
queue lookups. We used the [Go fixture](../queue/work_test.go.txt) with Go
1.24.4 and a warm build cache. Each batch ran eight jobs. For each allocation
and worker count, we ran all six orders of direct, baseline and candidate
execution. Both managed builds requested one CPU and 512 MiB with strict
limits. All 1,152 timed jobs completed and the final budget had no holders
or waiters. The table shows median successful jobs per hour projected from
short batches. Change compares the two Hobb builds.

| MiB per test | Workers | Direct | Baseline | Candidate | Change |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 96 | 1 | 31,285 | 25,697 | 25,563 | -0.5% |
| 96 | 2 | 52,322 | 46,319 | 45,761 | -1.2% |
| 96 | 4 | 70,279 | 61,995 | 62,023 | +0.0% |
| 96 | 8 | 72,446 | 47,463 | 48,000 | +1.1% |
| 320 | 1 | 25,444 | 21,565 | 21,530 | -0.2% |
| 320 | 2 | 43,335 | 38,491 | 39,560 | +2.8% |
| 320 | 4 | 59,979 | 55,824 | 55,384 | -0.8% |
| 320 | 8 | 64,197 | 44,959 | 45,364 | +0.9% |

The differences are small. This trial does not establish a general throughput
gain. Linux now signals child exit through a process file descriptor when
available. The earlier [queue trial](../queue/README.md) used Python's timed
wait, which can add polling delays. Avoid comparing absolute rates between
the two trials.

## Repeat the test

Use an isolated Linux host. The direct jobs have no Hobb limits. Build both
versions as separate binaries. In an empty directory, save the fixture as
`work_test.go`, run `go mod init example.org/trial` and `go test -count=1 .`.
Run the following with absolute paths and Python 3.12.

```bash
python3 /path/to/bench/results/launch/compare.py /path/to/before /path/to/after > jobs.jsonl
python3 /path/to/bench/results/launch/startup.py /path/to/before /path/to/after > startup.jsonl
```

[Raw batch and job timings](jobs.jsonl)
