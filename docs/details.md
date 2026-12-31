# hobb in detail

The rules, limits and measurements behind the [README](../README.md).

## Which commands get grouped, and permission modes

Heavy commands are grouped by themselves in auto and bypass permission modes. In
every other mode, the default one included, the added line would make Claude Code
ask, so hobb leaves the command as it was until your **user** settings
(`~/.claude/settings.json`) allow both of these, with the full path of your
program:

```json
{"permissions": {"allow": ["Bash(/home/you/.local/bin/hobb enter:*)", "Bash(exit 75)"]}}
```

Allow rules in a project's settings do not count, because Claude Code ignores
them in a folder you have not trusted. A deny or ask rule that catches either
line, or a settings file (yours or the project's) that cannot be read, also
leaves commands as they were, in every mode. A new
session says when heavy commands are not capped.

If you pasted the output of `hobb hooks print` into your settings before the
plugin existed, remove it, or every hook runs twice.

## One budget for every agent

```bash
hobb budget
hobb run --mem 3G --cpus 2 --for 20m -- blender -b film.blend -a
```

`hobb run` works in any agent that can run a shell command, and for you. It writes
down what the job needs, waits its turn, and starts it in a group of its own:

- What a job was given stays kept for it until its last process ends, also while it
  has not used it yet. Nobody else is promised the same memory or cores.
- `--mem` is a cap as well: a job that outgrows it is killed alone, and `hobb run`
  says so. Without `--mem`, 1 GB is kept, and the cap is the loose one any heavy
  command gets.
- When the peak varies, `--mem 3G --max 5G` keeps 3 GB and kills only past 5. What it
  takes past 3 is not promised: others may have it by then.
- `--cpus` is a share. A job may use idle cores beyond it, and yields them.
- Sessions take turns. A job that does not fit yet may be passed by smaller ones
  three times, or for ten minutes. Then nobody passes it for ten minutes, and so on in
  turn, so that a long render ahead of it does not hold up everyone else.
- No room within `--wait` (90 seconds): it says `NOT started` and exits 75.
- With `--require-limits`, a limit setup failure says `NOT started` and exits
  69. This is a setup failure, not a busy machine. hobb does not retry it
  automatically. Without the flag, hobb warns and runs the command as before.
- A command that starts returns its own exit code, which can be any child
  code, not only 69 or 75.
- Afterwards it says when the job needed much more or much less than was kept, or
  hardly worked at all: a command that only waits for others needs no `hobb run`.

There is nothing to keep running: each `hobb run` reads the same locked file and
applies the same rules. The file holds the program's name, never its arguments.
An eighth of the memory is left to everything else. Heavy work started around hobb is
seen in what is free now, but not in how far it will still grow.

In a sandbox such as Codex's, `hobb run` cannot reach systemd. It then asks the watcher
(`hobb watch --act`), which queues for it and moves it into its group. Without the
watcher it runs the command as it is, and says so.

The file is found through `HOME`, so a script that changes `HOME` for its job should do
that after the `--`: `hobb run --mem 3G -- env HOME=/some/where <command>`.

If hobb cannot set the limits (no systemd, or a job in a service that is not its agent's),
it says so and runs the command as it is. With `--require-limits`, it refuses with
exit 69 instead. Limit verification reads `memory.max` and `cpu.weight` from the
job's cgroup and rejects missing or different values. It does not verify a hard
CPU quota. In the [Daytona pilot](logbook.md#daytona-pilot-on-december-30),
systemd accepted the settings even when Linux had no controller files for the job.

## Fleet capacity

`hobb fleet` is an advisory helper for choosing among a few trusted machines.
It only looks and suggests a host. It does not start jobs, copy hobb or install
anything. Every host must already have hobb installed, and nothing is reserved
until you start a job there with `hobb run`.

```bash
hobb fleet snapshot --host NAME [--gpu] [--disk]
hobb fleet choose --mem 1G --cpus 1 [--gpu-mem 1G] [--json]
```

### Snapshot

`hobb fleet snapshot --host NAME` reports the local machine as one minimal JSON
line. `--host` sets the label used in the output; it is not a lookup. A
snapshot has these fields:

| JSON field | Meaning |
| --- | --- |
| `host` | label passed with `--host` |
| `at` | time the snapshot was taken |
| `memory_free_bytes` | free memory in bytes |
| `memory_total_bytes` | total memory in bytes |
| `cpus_free` | available logical CPUs |
| `cpus` | total logical CPUs |
| `waiting` | jobs waiting for room on this host |
| `gpu_free_bytes` | largest free memory on one GPU, or `null` |
| `disk_read_bytes_per_sec` | recent disk read rate, or `null` |
| `disk_write_bytes_per_sec` | recent disk write rate, or `null` |

Missing optional readings are `null`, not zero. `--gpu` asks an optional
`nvidia-smi` probe for free memory per GPU and reports the largest single
device, never the sum across devices. Without `--gpu`, without `nvidia-smi`, or
when the probe fails or times out, `gpu_free_bytes` is `null`. `--disk` samples
Linux `/proc/diskstats` briefly and reports read and write bytes per second;
elsewhere or on failure both rates are `null`. Disk rates are information only:
`choose` ignores them, and hobb does not reserve or limit disk I/O.

### Choose

`hobb fleet choose` reads one snapshot JSON line per host from stdin and prints
the selected host name. With `--json`, it prints the result as JSON instead.
It exits 75 and prints no host when none fit.

A snapshot is ignored when it is older than 30 seconds. Timestamps up to 2
seconds ahead of the local clock are tolerated; further ahead is rejected.
Hosts with `waiting` above zero are skipped, so queued hosts are not offered.
A host fits when it has at least the requested free memory and free CPUs, and,
when `--gpu-mem` is set, at least that much free memory on a single GPU. A
missing (`null`) GPU reading does not satisfy a GPU request.

Among fitting hosts, `choose` picks the greatest free memory, then the greatest
free CPU count, then the name alphabetically. It reserves nothing. The result
is a hint only: another job may take the room before your job starts.

### Safe use

Only collect snapshots from a fixed list of trusted local names and SSH
aliases. Put those fixed names in the command; do not use `eval`, and do not
build shell commands from names read from snapshots. For example:

```bash
{
  hobb fleet snapshot --host local --gpu
  ssh buildbox hobb fleet snapshot --host buildbox --gpu
} | hobb fleet choose --mem 1G --cpus 1 --gpu-mem 1G
```

The SSH command runs the hobb already installed on that host. Nothing is
copied or installed. `choose` never launches a job. After it prints a host,
start the job there yourself and check capacity and limits again at the
destination:

```bash
hobb run --mem 1G --cpus 1 --require-limits -- <command>
```

For a remote host, run that through the same fixed SSH alias. `--require-limits`
exits 69 without starting the job if hobb cannot apply and verify limits; exit
75 still means no room within `--wait`.

### Shared interface

The snapshot shape and selection live in package `internal/fleet`:

```go
type Snapshot struct {
	Host string
	At time.Time
	Memory, Total uint64
	Cores, CPUs int
	Waiting int
	GPUFree *uint64
	DiskRead, DiskWrite *uint64
}

func Choose(in []Snapshot, now time.Time, memory uint64, cpus int, gpu uint64) (string, error)
func GPUAvailable() *uint64
func DiskRate() (*uint64, *uint64)
```

JSON names are `host`, `at`, `memory_free_bytes`, `memory_total_bytes`,
`cpus_free`, `cpus`, `waiting`, `gpu_free_bytes`,
`disk_read_bytes_per_sec` and `disk_write_bytes_per_sec`. `Choose` returns the
chosen host, or an empty string and a nil error when none fit. `GPUAvailable`
returns the largest single-device free bytes, and `DiskRate` returns recent
read and write bytes per second; each returns nil when the reading is
unavailable. Callers supply the snapshots, current time, requests and probes.

## Watching it live

`hobb top` shows the machine on one screen and refreshes every 2 seconds. It only
looks: nothing on it stops, limits or archives anything.

```text
hobb  on   2 waiting   disk 87%
! disk space is low
! archive status unavailable
CPU ▂▃▄▆▅▄▂  2.1 of 4 cores     MEM ██████░░░░░░ 5.5 of 9.8 GB
─ AGENTS ───────────────────────────────────────────────────────────────────────
  STATE   AGENT    NAME                            CPU      MEM QUIET PORTS
> busy    worker   map-maker                      182%   3.6 GB   now 3000
                   └ next build                   180%   3.4 GB       3000
  idle    worker   Update the admin page            0%   347 MB    2d 3110 +1
  waiting worker   A long agent name for a tas…     0%     0 MB   now
  shell   worker   地図作成                         0%     0 MB   now
  5 more below
─ ROOM ─────────────────────────────────────────────────────────────────────────
 STATE AGENT        JOB               MEM CORES   TIME  SHORT
 hold  map-maker    next build     3.0 GB     2     1h
 hold  elm          tests          1.0 GB     1     1m
 wait  reader       cargo test     3.0 GB     2     5m  1.0 GB and 1 core
 wait  pine         build          4.0 GB     3     1m  2.0 GB and 2 cores
─ WHAT HOBB DID ────────────────────────────────────────────────────────────────
10:54  job 0 stopped because its memory limit was reached
10:53  job 1 stopped because its memory limit was reached
10:52  job 2 stopped because its memory limit was reached
10:51  job 3 stopped because its memory limit was reached
enter jobs  / filter  s sort  p pause  ? help  q quit
```

- The first lines say what is wrong now. Each problem starts with `!`.
- AGENTS lists the busy ones first, each with its three biggest jobs. QUIET is how
  long ago the session last did something.
- ROOM shows who holds memory and CPUs from `hobb run`, and who waits. SHORT is
  what a waiting job still needs.
- WHAT HOBB DID is the end of `hobb actions`.

Keys: arrows to choose an agent, `enter` for all its jobs, `/` to filter, `s` to
sort, `p` to pause, `?` for help, `q` to quit. `--interval 5s` looks less often,
`--once` prints one screen and leaves, and `--no-color` or `NO_COLOR` turns colour
off. It works on Linux.

## Which sessions are never archived

One that is working, has a job running, has a terminal attached, holds a port
through something it started, is on your keep list, or that hobb cannot
check. A session you only look at from your phone, without typing, counts as
unused: `hobb archive keep <folder>` protects it.

## Whose job is it

Agents start work that outlives its shell or moves into a system service, so
the process tree alone loses it. `agents` ties a job to a session by, in order:

1. the process tree;
2. the session id the agent put in the job's environment;
3. a full session id in the command line.

A job with none of these cannot be tied to anyone. It still shows in
`hobb ps`, and nothing here will stop it as part of a session.

A session is called unused only when its own record says idle, it has no jobs,
no session it launched is in use, and every process of this user could be read.
A quiet Codex thread is never called unused, because it may be waiting for an
approval; `archive session --force` stops one you know is done.

It reads process facts and session metadata, never conversation text.

## Making a job yield

```bash
hobb advise                      # short of anything? whose job? room for more?
hobb limit <job pid>             # show the plan; --yes makes the job yield CPU
hobb limit --undo <id> --yes     # take it off again
```

A limited job runs at full speed while the machine is free and gets a small
share when other work waits. It is never moved or stopped, and the limit is gone
after a reboot. `advise` goes by how long work waited, not by load, so a busy
machine where nothing waits is left alone. `watch` raises it after five minutes.
CPU use is the average since the last look, 15 seconds in the default watch, so
a short burst counts for little.

- A job that is all of its own systemd service gets a lower CPU weight there,
  and with `--quota` a ceiling. It then yields to other services, not to work in
  login sessions. A stricter setting already there is kept.
- Any other job is raised to nice 15 where it runs. This needs root, because
  Linux lets any user slow a job but not undo it. It then yields to work in
  the same service or login only, and `--quota` is refused.
- `--undo` puts back the values from before, also after a crash or a service
  restart. What someone else changed since is left alone and named.
- Undo cannot find a child that left the job's process group and session and
  then lost every parent; it stays at nice 15. Nor does it know which thread of
  a mixed job started a child, so that child gets the main thread's value.
- A limit does not touch memory. A heavy command that the hooks started has a
  memory cap; other jobs do not. Without swap a capped job hangs or dies instead
  of slowing down, so `advise` offers unused sessions to archive instead.
- Disk is not limited: IO weights need a scheduler many VPSs do not use.

`bench/regulate.py`, 2026-12-24, 4 cores: a 4-core hog in the same login against
a repeated `git status`, 5 rounds of 4 s each way, run twice.

| `git status` while | p50 | p95 | p99 | Hog's work rate |
|---|---|---|---|---|
| no hog | 7 / 6 ms | 22 / 9 ms | 39 / 18 ms | - |
| hog, no limit | 10 / 10 ms | 14 / 14 ms | 29 / 33 ms | 100% |
| hog, limited | 7 / 7 ms | 13 / 10 ms | 23 / 20 ms | 84 / 99% |

The median came back to that without a hog both times. p95 and p99 of so few runs
are too noisy to claim anything. Work hardly waited in these runs, so `advise`
never saw a shortage and they say nothing about whether it names the right job.

## History

`hobb watch --history` keeps numbers, off unless you ask for it, and
`hobb history` answers from them: CPU and memory per project, when a disk
fills up, what a kind of job needs, how long work waited, and how many starts
had to wait. Where there is too little to go by it says "not enough data yet".

- Kept in the state folder, readable by you only: minutes for two days, days for
  90, 32 MB at most. Older lines go when new ones are written; to drop it all,
  delete the `history` folder there.
- Never kept: commands, paths, branches, session ids, environment. A project is a
  keyed hash; its name shows only while hobb can still see the project. A
  job is one of a fixed list of kinds, such as `go test`, or `other`.
- It counts what is running when it looks, every 15 seconds. Programs that start
  and end in between are missed, so a build of many short steps reads too low.

## Repeated agent requests

On a shared four-core Linux machine, we compared two persistent MCP servers.
One ran commit `7391196`. The other ran `21ab792`, which added CPU sample
reuse. Times include sending the request and parsing the reply.

| Tool | Calls per build | Median before | Median after | 95th percentile before | 95th percentile after |
|---|---:|---:|---:|---:|---:|
| `agents` | 15 | 254 ms | 26 ms | 1,252 ms | 60 ms |
| `advise` | 15 | 358 ms | 28 ms | 655 ms | 740 ms |
| `budget` | 150 | 326 ms | 16 ms | 471 ms | 326 ms |

[The benchmark](../bench/repeated.py) warms up each tool once and alternates
which build goes first. It waits 600 ms between pairs for `agents` and
`advise`. For `budget` it sends 15 bursts of 10 requests to each build,
with 600 ms before each burst. With only 15 calls the 95th percentile is
the slowest call. The slowest `advise` call took longer in the new build.

`agents` and `advise` measure CPU use since the last reading when it is
between half a second and two minutes old. `budget` reads current reservations
every time. It can reuse CPU counters from 300 to 500 ms ago if the reservations
still match. Without a suitable reading, hobb takes a fresh sample. A new
command-line process starts without that history.

To repeat the comparison, run these commands from a checkout with the full
Git history. The second binary uses the code you have checked out.

```bash
tmp=$(mktemp -d)
mkdir "$tmp/base"
git archive 7391196 | tar -x -C "$tmp/base"
(cd "$tmp/base" && go build -o "$tmp/before" ./cmd/hobb)
go build -o "$tmp/after" ./cmd/hobb
python3 bench/repeated.py --before "$tmp/before" --after "$tmp/after" --runs 15
```

## Compared with abtop and agtop

Next to the two closest tools, on a 4-core VPS with 12 live agent sessions and
167 processes. Median of 30 alternated runs, done twice (first / second time).

| | hobb | [abtop](https://github.com/graykode/abtop) 0.5.5 | [agtop](https://github.com/MBrassey/agtop) 2.5.2 |
|---|---|---|---|
| Time for one full look | **274 / 261 ms** | 360 / 360 ms | 718 / 737 ms |
| the same without measuring CPU use | **54 / 43 ms** | - | - |
| CPU time it costs | **96 / 80 ms** | 383 / 396 ms | 316 / 333 ms |
| Peak memory | 15 / 16 MB | 15 / 16 MB | 37 / 36 MB |
| Live sessions found | **12 of 12** | 11 of 12 | 4 of 12 |
| Listed as a session but is not one | 0 | 0 | 2 |
| Planted jobs tied to their session | **3 of 4** | 1 of 4 | 0 of 4 |

200 ms of hobb's look is waiting, to measure CPU use. Left on all day,
`hobb watch` takes about 0.7% of one core and 14 MB on the same VPS, measured on
2026-12-29 for 90 seconds while little ran. The version before it took 0.9% next to
it, and had averaged 3.2% over 13 hours of real work with many agents. Looking every
2 seconds, the new one took 2.4% where the old one took 11.4%. `hobb top` takes about
4% of one core while it is open.

To be fair to the others: abtop and agtop also read transcripts to show tokens,
cost and context use, which hobb does not do and which costs them time. The
planted jobs are ours and favour what hobb is built for: one child of the
session, one detached, one detached with a wiped environment, and one with no
trace at all, which no tool can credit. hobb's program file is the largest,
7.9 MB against 2.6 and 4.8. This is one machine on one morning, 2026-12-24; run
`bench/compare.py` on yours.

## How often it is right

`go test -v ./internal/replay` runs 55 made-up situations through the real
decision code and compares the answers with what we wrote down beforehand. About
a third are there to catch a tool that cries wolf, or one that never speaks.

| Decision | Right |
|---|---|
| Whose job holds the machine up | 15 of 15 |
| Is there room to start another agent | 11 of 11 |
| When to alert, and when it is over | 13 of 13 |
| Which sessions are unused | 16 of 16 |

All 55 synthetic situations now match. These are made-up cases written with the
code at hand, separate from real reliability. They show that the decision code
does what we mean, not how it behaves on your machines.

## With the dami stack

`agents` lists runs the dami hub thinks are live and marks those whose process
is gone. `hobb mcp` serves `agents`, `health` and `advise` to every agent
dami connects, so one can ask for room before a build or a new run; `hobb mcp print` prints the config.

`hobb admit --json --pid <n> --id <text>` answers a program that is about to
start an agent: `start` with a lease, or `wait` with the reason (`cpu`, `memory`
or `starting`). Starts in flight are limited to half the CPUs, each with its own
memory to spare, because the load of a fresh agent does not show yet. The lease
ends with `--release`, with the process, or after 15 seconds. dami uses it with
`DAMI_QUEUE=1`.

### What waiting for room costs

`bench/admit.py`, 2026-12-24, 4 cores: 8 stand-in agents, each 200 MB and 3
CPU-seconds to start, all at once or each asking `admit` first. 6 pairs, medians;
every pair agreed.

| | All at once | Asking first |
|---|---|---|
| Until all 8 are done | 23.3 s | 30.6 s |
| Asked to ready, median agent | 6.5 s | 8.6 s |
| One agent's own start | 6.5 s | 3.2 s |
| `git status` meanwhile, median | 6.7 ms | 5.3 ms |
| Time in which work waited for CPU | 6.4 s | 0.7 s |

So for a burst that fits, asking first is slower: it buys a machine that stays
responsive, not finished work sooner. Slowest `git status`, peak memory and
out-of-memory kills showed no clear difference. Memory was never short here, so
this says nothing about the case where the burst does not fit.
