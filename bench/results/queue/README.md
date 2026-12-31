# What happens when eight workers share four CPUs?

We ran a warm Go test on a Debian 13 Daytona sandbox with four logical CPUs,
4 GiB of RAM and real systemd scopes. Each test allocated 96 MiB and wrote
one byte per page. The workers are processes. No model calls are involved.

We ran eight jobs per batch at each worker count. Each of four pairs swapped
the order of unmanaged execution and `hobb run --require-limits` with one
CPU and 256 MiB per job. We ran the original version first, then the shorter
queue retry, each against its own unmanaged baseline. Both builds used
`2ad0661`. The second build overlaid the new Linux wait loop.
The table reports median successful jobs per hour, extrapolated from short
batches. This measures launch and queue costs on a small job. Larger builds
and machines under memory pressure need separate tests.

| Workers | Original Hobb | Original unmanaged | New Hobb | New unmanaged |
|---|---:|---:|---:|---:|
| 1 | 24,248 | 31,236 | 21,924 | 31,150 |
| 2 | 43,722 | 53,427 | 42,201 | 43,068 |
| 4 | 63,331 | 73,910 | 59,788 | 65,138 |
| 8 | 22,675 | 77,030 | 46,426 | 68,212 |

All 512 jobs finished. With eight workers, Hobb improved 105% over its
original rate and remained 32% below unmanaged execution. With fewer workers
the new run was slower. These sequential trials cannot isolate changes in
host load. They do not establish a general speedup. The job timeout includes
queueing. The memory reservation was also the hard cap. No job reached it.

See the [original timings](old.json) and [new timings](new.json).
To repeat on an isolated Linux machine with Go and systemd, copy
[the test](work_test.go.txt) into an empty directory as `work_test.go`.
Run the following there with absolute paths to the benchmark and Hobb.

```bash
go mod init example.org/trial
go test -count=1 .
python3 /path/to/bench/throughput.py --jobs 8 --pairs 4 --timeout 45 --mem 256M /path/to/hobb -- go test -count=1 .
```

The benchmark writes command arguments to JSON. Keep secrets out of the
command. Use a disposable machine because the unmanaged jobs have no caps.

## Comparing scan time

We also timed 15 JSON scans per tool after one warm-up on a shared Linux
host. Each tool had an empty temporary home at the start. We rotated the
order each round and discarded the output after parsing it. Median times
were 32.79 ms for abtop, 229.66 ms for Hobb and 452.68 ms for agtop.
Hobb used `agents --json` with default sampling at `118daf4`. The other
tools used `--json`. See [the timings](scan.json). This test measures
latency only. Without a verified live Claude session we could not repeat
the ownership test. The tools collect different information.
