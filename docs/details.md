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
- With `--auto`, if no reservation can be picked, it says `NOT started` and
  exits 78. See [automatic reservations](#automatic-reservations-and-queue-estimates).
- A command that starts returns its own exit code, which can be any child
  code, not only 69, 75 or 78.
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

## Command memory estimates

`hobb estimate` is an advisory forecast of memory for a command, based on
earlier runs recorded by `hobb run --learn`. Estimate learning is off by
default: without `--learn`, `hobb run` stores no estimate samples.
`hobb estimate` only reads the stored numbers. It never runs the command, and
it never writes files or folders.

```bash
hobb run --learn --cache warm --mem 512M --require-limits -- go test -count=1 .
hobb estimate --json --cache warm -- go test -count=1 .
```

The first command runs under the shared budget with a 512 MB cap and records
one sample when the job ends, including a failed job. `--require-limits` makes
hobb refuse to start (exit 69) if it cannot apply and verify the limits. A run
that hobb could not cap, or that reuses an outer scope, is not recorded.

Learning currently requires Linux, a reachable systemd manager and the
kernel's cgroup v2 `memory.peak` file. On other systems or without the manager,
`--learn` records nothing and `hobb estimate` only reads whatever samples
already exist.

### Automatic reservations and queue estimates

After five valid runs, `hobb estimate` reports median unused reserved memory
and suggests a CPU count by rounding up the 90th percentile of CPU time
divided by elapsed time. Check `has_usage_history` before using the unused
byte count. A zero CPU suggestion means there is no recommendation.
The operator still sets `--cpus`.

See [the opt-in example](../README.md#reserve-memory-automatically-on-linux).
Use `--cache warm` or `--cache cold`. The command checks the estimate once
before it queues. A reservation can be smaller than the hard limit. Changes
in arguments can change demand even when the command type stays the same.
A job can still hit its cap.

`--auto` prints `NOT started` and exits 78 when it cannot pick a reservation:

- the working directory is unknown
- the command type is not supported
- the recorded history cannot be read
- there is no trusted estimate
- the estimate is above `--max`

Pass `--mem` instead of `--auto` and `--cache` to run without an estimate. Keep
`--cache` if you add `--learn` to record the run. For the last case
you can also raise `--max`. Wrong flag use exits 2, no room within `--wait`
exits 75 and limits that cannot be set or verified exit 69. A command that
starts returns its own code, which can be any number, including 78.

When holders provide `--for`, `hobb budget` can estimate when enough CPU
and memory will be free for the first waiting job. JSON reports
`first_wait_estimate_ns` in nanoseconds. Hobb omits the estimate if a
duration is missing or overdue, or the releases cannot explain the wait.
This assumes no other job passes the waiter and no new pressure appears.

### Grouping and the cache state

- The key is a hash of three things: the absolute cleaned working directory,
  the command type and the selected cache state. Raw paths, arguments and the
  environment are not stored.
- The supported command types are `go test`, `go build`, `cargo test`,
  `cargo build`, `npm test`, `npm run build`, `npm run test`, `yarn test`,
  `yarn build`, `yarn run build`, `pnpm test`, `pnpm build`, `pnpm run build`,
  `bun test` and `bun run build`. Any other command is refused.
- The program name must match exactly. Full paths, wrappers such as `bash -c`
  or `env`, and other subcommands are refused.
- Flags and arguments after the command type are not part of the key. For
  example, `go test -race ./...` and `go test -count=1 .` in the same folder
  and cache state share one history. Different folders, command types or
  cache states do not.
- `--cache` accepts only `unknown`, `cold` or `warm`. It defaults to `unknown`,
  works with `--learn` or `--auto`, and must match between the run and the
  estimate. Hobb does not infer it, and one state never reads another state's
  samples.
- That hash is an unsalted SHA-256 of the cleaned directory, command type
  and cache state. Anyone who can read the `estimate` folder can hash a guessed
  directory to confirm it was used; the hash hides nothing from them.
- The directory is made absolute and cleaned, not resolved through symlinks.
  Path aliases such as a symlink, bind mount or different mount path therefore
  produce different keys and split one directory's history.

### What a sample holds

Each sample is one JSON line with these fields: `peak`, `reserved`, `cap`,
`cpu`, `elapsed`, `success` and `capped`. The file holds numbers and booleans
only: no command text, arguments, paths, environment or session ids.

- `peak`, `reserved` and `cap` are byte counts. `peak` is the job's memory
  high-water mark from the kernel's cgroup `memory.peak`. `memory.peak`
  includes page cache, so `peak` is not a working-set figure: unlike hobb's
  own hints, which use `memory.current` without file cache,
  a run that only read cached files can still show a high `peak`.
  `reserved` is the
  memory kept by `--mem`. `cap` is the job's kill limit, from `--mem`, `--max`
  or the default cap.
- `cpu` is the command's CPU time, user plus system, including work of children
  it waited for. It is a Go duration stored as integer nanoseconds, not a
  percentage. `elapsed` is wall-clock time, also a duration in integer
  nanoseconds.
- `success` is true when the job exited with code 0. `capped` is true when the
  kernel killed a process at the job's limit.
- Samples are kept in the `estimate` folder inside hobb's state folder
  (`$HOBB_HOME`, else `$XDG_STATE_HOME/hobb` or `~/.local/state/hobb`),
  readable by you only. Each key keeps the latest 64 samples; new ones push
  older ones out. To remove all estimate history, delete the `estimate` folder
  in the state folder. [History](#history) is separate.

### How it decides

`hobb estimate` prints the lowest and highest observed peak, a reserve, or a
reason no reservation is suggested. Only the latest ten successful, uncapped
samples count. Older samples and failed or capped runs are ignored. There is
no suggestion when:

- any of the latest five stored samples is capped;
- any of those ten samples has a peak of zero;
- there are fewer than five of them;
- the peak varies too widely: among samples not at their limit, the highest
  minus the lowest is more than half the lowest;
- the reserve would overflow.

The kernel's `memory.peak` includes page cache, so a job that writes large
files can fill its cap and still succeed. A sample is at its limit when it has
a `cap` and its peak is within 1 MiB of it or above it. Such a sample only
shows that the cap was enough. It counts towards the five runs, but not towards
the range check.

Otherwise the reserve is the larger of two numbers: the highest peak among
samples not at their limit plus 25%, and the largest `cap` among samples at
their limit, with no headroom. It is rounded up to a whole MiB, with a 64 MiB
floor. So five runs at a 200 MiB cap give a 200 MiB reserve. When at-limit
samples set the reserve, the reason says so. The low and high values are the
observed peaks, so high can be a page above the reserve.

The range shows how much past peaks differed; it is not a guaranteed bound.
The next run can use more than the reserve. The estimate never runs anything.
`hobb run --auto` uses the reserve as `--mem`; `--max` is always set by you.
With `--json`, the output has `count`, `low_bytes`, `high_bytes`,
`reserve_bytes`, `reserve_mib`, `reason` and `advice`; `advice` is always
present, and the byte fields and `reserve_mib` are integers.

`--mem` reserves memory and also caps the job unless you set a higher `--max`.
When the peak may exceed the reserved amount, use
`hobb run --mem <reserve> --max <larger>`: it keeps the reserve and kills only
above `--max`. Memory used above `--mem` is not promised to other jobs.

## Doctor

```bash
hobb doctor            # text report
hobb doctor --json     # one JSON object
```

`hobb doctor` is read-only and never launches a job. Every probe is bounded:
`git --version` and `systemctl show --property=Version --no-pager` stop after
3 seconds, with a 500 ms wait delay; the rest are file and environment reads.
It checks OS and architecture, WSL, Git, the systemd manager and cgroup v2
controllers. It exits 0 even when prerequisites are missing; bad arguments
exit 2. Root checks the system manager, other users check the user manager.
Outside Linux it marks systemd and cgroup v2 as inapplicable.

Root reads `/sys/fs/cgroup/cgroup.controllers`. Other users also run
`systemctl --user show --property=Version --property=ControlGroup --no-pager`
(3 second bound) to find the user manager's cgroup. The `ControlGroup` value is
used only if it is an absolute, clean path other than `/`. Otherwise doctor uses
`/user.slice/user-<uid>.slice/user@<uid>.service`. The cpu and memory checks
then read `cgroup.controllers` in that cgroup, because jobs of a normal user
only get the controllers delegated to the user manager. Mounted still comes from
the root file. If the user manager file cannot be read, `mounted` stays true,
`cpu` and `memory` are false, and `error` says why.

Before systemd 252, `user@.service` delegates only `pids memory`, so cpu is
missing and `hobb run --require-limits` exits 69. Doctor then reports the
controller as not delegated to the user manager. To fix it, create
`/etc/systemd/system/user@.service.d/delegate.conf`:

```ini
[Service]
Delegate=pids memory cpu
```

Then run `sudo systemctl daemon-reload` and log in again (or reboot). Doctor
never changes these files.

A machine can have the required tools and still fail to apply job limits.
`prerequisites_met` only reports that the checks passed. `enforcement_proven`
is always false because doctor starts no job. To verify the memory limit and CPU weight before launching a command, run:

```bash
hobb run --require-limits --mem 1G --cpus 1 -- <command>
```

If limits cannot be set or verified, it prints `NOT started` and exits 69.
Without `--require-limits`, hobb warns and runs the command without limits.

### JSON report

`hobb doctor --json` prints one object with these fields:

| Field | Meaning |
|---|---|
| `os`, `arch` | Runtime platform. |
| `wsl` | True when WSL is detected from `WSL_DISTRO_NAME`, `WSL_INTEROP`, `/proc/version` or `/proc/sys/kernel/osrelease`. |
| `git` | `available`, `path`, `version`, `error`. |
| `systemd` | `applicable`, `manager`, `reachable`, `version`, `error`. |
| `cgroup_v2` | `applicable`, `mounted`, `controllers`, `cpu`, `memory`, `error`. For a normal user, `controllers`, `cpu` and `memory` describe the user manager, and `root_controllers` and `user_manager_cgroup` are added. |
| `prerequisites` | Booleans for `linux`, `git`, `systemd`, `cgroup_v2`, `cpu_controller` and `memory_controller`. |
| `prerequisites_met` | True only when every prerequisite is true. |
| `enforcement_proven` | Always false. |
| `missing` | List of missing prerequisites. |
| `next_step` | Suggested next check. |

See [platform support](../README.md#platforms) for the commands available on each system.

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

A snapshot is skipped when it is older than 30 seconds, or when its timestamp
is more than 2 seconds ahead of the local clock. The other hosts are still
considered. For each skipped host, `choose` prints one line to stderr that
names the host and the reason. Stdout and `--json` output do not change. A
zero timestamp, a bad or duplicate host name, impossible numbers (even on a
skipped host), a malformed or blank line, or more than 128 snapshots is still
an error and exits 2.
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

### Limits and trust

Read up to 128 reports from trusted sources. Each alias must be unique.
Hobb rejects missing or null capacity fields, repeated keys and unknown keys.
Only the GPU and disk readings are optional.
The label comes from the sender. Never execute it as a shell command.
A pipeline can still return a candidate if one source failed to report.

Only the destination can reserve CPU and memory. GPU readings describe
availability at sample time. Neither command reserves GPU memory or
selects a device for the job. Linux disk rates cover recognized whole
devices visible in the host counters. They do not measure a specific job.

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
