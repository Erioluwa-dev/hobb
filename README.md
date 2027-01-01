<p align="center">
  <img src="docs/logo.svg" alt="hobb" width="320">
</p>

<p align="center">
  <b>Keeps your machine tidy while your coding agents work.</b>
</p>

hobb shows coding agents which jobs are running, who owns a busy port and
how much CPU and memory they can use. Agents can queue builds and tests
on the same machine, even when they work in different Git worktrees.

[![A Claude Code session starts a server and a heavy build; hobb names both, says the CPU is short, and slows the build down](docs/demo.gif)](docs/demo.mp4)

*A real Claude Code session, 83 seconds in real time. Click for the 4K video.*

## When two agents see the same free memory

Two agents each see 4 GB free. Each wants 3 GB for a test run. Both checks
can be right and the machine can still run out of memory.

On Linux with systemd, give both agents the same instructions:

```bash
hobb budget
hobb run --mem 3G --cpus 2 -- go test ./...
```

`hobb budget` shows what is free and who is waiting. It reserves nothing.
`hobb run` checks again and reserves capacity before starting the command.
If only one job fits, the other waits. If it still cannot start after 90 seconds,
hobb prints `NOT started` and exits with code 75. The agent can try later
or split the tests into smaller batches.

The 3 GB reservation also caps memory. If hobb cannot set limits, it warns
and runs the command without them. Add `--require-limits` when a command
must not run without limits: hobb then prints `NOT started` and exits 69
if it cannot set or verify them, and it does not retry automatically.
Verification reads the job's `memory.max` and CPU weight, not a hard CPU
quota. Code 75 still means no room within `--wait`. With `--auto`, code 78 means
no reservation could be picked and nothing started. A command that does
start keeps its own exit code. Without the flag, the fallback is unchanged.
[How the shared budget works](docs/details.md#one-budget-for-every-agent).

## Opt-in memory estimates

`hobb estimate` suggests a memory reservation for a command from earlier runs.
Estimate history is off by default: only `hobb run --learn` saves an estimate
sample, and `hobb estimate` only reads. It never runs the command, and it never
writes.

```bash
hobb run --learn --cache warm --mem 512M --require-limits -- go test -count=1 .
hobb estimate --json --cache warm -- go test -count=1 .
```

`--cache` is the cache state you choose for the run: `unknown`, `cold` or `warm`.
Each is kept separately, and none falls back to another. `--learn` records the
run's peak memory and CPU time after it ends, including failed runs, but only
when hobb ran it in its own memory scope. Learning currently needs Linux, a
reachable systemd manager and the kernel's `memory.peak` file; elsewhere a run
records nothing. That `peak` includes page cache, so it is not a working-set
figure. The stored key is an unsalted hash of the directory and command: anyone
who can read the state folder can confirm a guessed directory by hashing it,
and path aliases such as symlinks get different keys and split the history.
`hobb estimate` prints the observed range and a suggested reserve, or why it
cannot. A suggestion needs five successful, measured, uncapped runs, and is
refused after a recent capped run or when the peak varies too widely.

### Reserve memory automatically on Linux

After at least five comparable successful runs, try the experimental mode.

```bash
hobb run --auto --learn --cache warm --cpus 1 --max 512M -- go test -count=1 .
```

Hobb uses the estimate for the reservation. You still choose the CPU count,
cache state and hard memory limit. Use a limit that can cover a larger run.
Hobb refuses to start if the estimate is missing, exceeds the limit, or
if Linux cannot enforce the limits. It prints `NOT started` and exits 78
when it cannot pick a reservation: the working folder is unknown, the
command is not supported, the history cannot be read, there is no trusted
estimate, or the estimate is above `--max`. Limits that cannot be enforced
exit 69, and no room within `--wait` exits 75. A command that starts returns
its own code. Use an explicit `--mem` instead of
`--auto` to collect more samples. Omit `--learn` to leave history unchanged.

Estimate history covers only fixed command types, in one folder
and one cache state; flags and arguments are not grouped separately. Samples
hold numbers only, and a key keeps its latest 64. See
[command memory estimates](docs/details.md#command-memory-estimates) for the
supported commands, stored units and removal.

## Which machine has room for a build?

If your workstation and build server both run Hobb on Linux, compare their
free memory and CPUs before choosing where to run a job. Replace `buildbox`
with a trusted SSH alias.

```bash
{
  hobb fleet snapshot --host local
  ssh buildbox hobb fleet snapshot --host buildbox
} | hobb fleet choose --mem 1G --cpus 1
```

The result is a host name. Exit 75 means no fresh report showed enough
capacity. A snapshot expires after 30 seconds and reserves nothing. On the
selected machine, run `hobb run --require-limits --mem 1G --cpus 1 -- go test ./...`
to check again and reserve the resources before starting.

See [fleet capacity](docs/details.md#fleet-capacity) for GPU memory,
disk activity and JSON output.

## What it does by itself

With the Claude Code plugin and the watcher installed (Linux):

| When | hobb |
|---|---|
| an agent starts a build, render, install or test run | runs it with a memory cap and low CPU priority |
| memory is too short to start one | does not start it, and tells the agent to retry later or run it smaller |
| a port is taken | tells the agent whose it is |
| a job is killed for memory | tells its session why |
| a job keeps the CPU short for 5 minutes | makes it yield, and undoes that once the CPU has been free for 5 minutes |
| a Claude session is unused for 12 hours | stops it; `claude --resume <id>` brings it back |
| a session ends | stops the servers it left running that nothing uses |

`hobb actions` lists what it did.

**By itself it never deletes files or worktrees, and never stops a running job to make
room.** `hobb reclaim` only lists what could go. A job that outgrows its own
memory cap is killed by the kernel. If hobb itself fails, your command runs
as it was.

The name comes from the hob of English folklore, a house spirit that does the chores
at night while everyone sleeps.

## Install

### Preview binaries

On Linux with Bash, Python 3 and the Go version in `go.mod`, run
`bash scripts/package.sh preview ./dist` to build six CLI archives and
`SHA256SUMS`. Use a fresh output directory for each build.

Choose `amd64` for Intel or AMD x64 and `arm64` for ARM64. The macOS
archive uses the name `darwin`. Compare the archive digest to the checksum
you received through a trusted channel. Use `sha256sum` on Linux,
`shasum -a 256` on macOS or `Get-FileHash` in PowerShell.

Extract into a new directory. Run `./hobb help` and `./hobb doctor` there
before replacing an existing binary. On Windows run `.\hobb.exe help`
and `.\hobb.exe doctor`. Keep your old binary until you verify the upgrade.
These unsigned previews contain the CLI, license and README. Use the source
installer for the watcher and agent integrations.

### Source installation

Installing from source needs Go 1.27 or later. Full runtime features need
Linux with systemd. See [Platforms](#platforms) for the full matrix.

**One command** sets up everything:

```bash
git clone https://github.com/Erioluwa-dev/hobb.git ~/hobb && ~/hobb/install.sh --all
```

It builds hobb into `~/.local/bin`, starts the watcher, installs the Claude Code plugin,
and teaches the other agents it finds, such as Codex, to use hobb. Then start a new
Claude Code session. Keep the `~/hobb` folder, as the plugin is read from there. To see
each step first, add `--dry-run`.

**Or let Claude Code do it.** Paste this:

```text
Install hobb on this machine for me: https://github.com/Erioluwa-dev/hobb

1. Read the README. Check that this is Linux with systemd and that Go 1.27 or
   later is installed. If something is missing, tell me and ask before you install it.
2. Clone the repo to ~/hobb and run `~/hobb/install.sh --all --dry-run`. Tell me in a
   few plain sentences what it will change, and that the watcher stops Claude sessions
   unused for 12 hours (they can be resumed). Ask if I want that, a longer time
   (`--archive-after 720h`) or none (`--archive-after 0`).
3. After my yes, run `~/hobb/install.sh --all` with my choice. Do not use sudo.
4. Check it with `hobb health`, `hobb budget` and `hobb agents`.
5. Run `hobb connect` and tell me which other coding agents it found (Codex,
   Gemini CLI, OpenCode and so on). Ask if I want hobb's tools in them as well, and run
   the commands it prints for the ones I choose. For an agent it does not know, show
   me the note it prints and where that agent keeps its instructions.
6. Tell me to start a new Claude Code session, and how to undo all of this.
```

The same prompt works in another agent that can run shell commands, such as Codex.

<details>
<summary>Step by step instead</summary>

```bash
git clone https://github.com/Erioluwa-dev/hobb.git
cd hobb
./install.sh --watcher                  # build into ~/.local/bin and start the watcher
claude plugin marketplace add "$PWD"
claude plugin install hobb@hobb
hobb connect --yes                      # teach the other agents here
```

</details>

To look before it acts, run `./install.sh` without `--watcher`, then
`hobb watch --act --dry-run`. The first check for unused sessions comes
after 10 minutes.

In auto and bypass permission modes that is all. In the other modes, heavy
commands are left alone until you
[allow two lines in your settings](docs/details.md#which-commands-get-grouped-and-permission-modes).

On Windows, `install.ps1` builds the binary and installs the supported
commands. See [Platforms](#platforms).

## Platforms

| Platform | What works |
|---|---|
| Linux | The full CLI runs here. Resource limits need systemd and the cgroup v2 CPU and memory controllers. |
| Windows | The installer supports `doctor`, `ps`, `port`, `kill`, `du`, `ask` and `claim`. Hobb checks process identity through Windows handles. |
| WSL | Hobb checks for WSL and reports whether it can reach systemd. We have not tested it inside WSL. |
| macOS | We cross-compile for Intel and Apple silicon. Native operation is untested. Hobb refuses to terminate processes on macOS. |

Run [`hobb doctor --json`](docs/details.md#doctor) to check a machine before
starting a job. Use `hobb run --require-limits` when the job must have limits.

## Use it yourself

```bash
hobb top                # a live screen: who is busy, with what, and what hobb did; it only looks
hobb agents             # every agent session, its jobs, and which are unused
hobb budget             # how much may be used now, who holds the rest, who waits
hobb run --mem 3G --cpus 2 -- <command>   # wait for a turn, then run with that much kept for it
hobb advise             # is the machine short of anything, whose job is it, is there room for more
hobb port 3000          # who holds this port
hobb limit <pid>        # make a job yield CPU; --undo takes it off
hobb worktrees --size   # who uses each worktree, and what it would free
hobb reclaim            # what could be deleted, biggest first
hobb health             # disk, memory, pressure and failed services
hobb doctor             # read-only checks: OS/arch, WSL, git, systemd, cgroup v2; never starts jobs
hobb help               # everything else
```

[![hobb top lists four agents; the tests use 2 cores, the photo build waits for room, then starts when the tests end](docs/top.gif)](docs/top.mp4)

*`hobb top` with four real OpenCode agents in small example projects, 58 seconds in
real time. The photo build waits until the tests end. The heavy jobs are stand-ins
that only use CPU and memory. Click for the full-size video.*

`kill`, `limit` and `archive` show their plan first and act with `--yes`.

`hobb doctor --json` reports missing tools without starting a job. A successful
probe cannot verify the settings Linux will apply to a specific job. To check
the memory limit and CPU weight before launch, use
`hobb run --require-limits --mem 1G --cpus 1 -- <command>`. Exit 69 with
`NOT started` means Hobb could not set or verify the limits.
[Doctor details](docs/details.md#doctor).

Agents get the same through MCP, plus a way to ask each other before stopping a
server.

## Other agents

`hobb run` and `hobb budget` are ordinary commands, so any agent that can run a shell
command shares the machine fairly. `hobb connect --yes` teaches them how: it puts one
skill in `~/.agents/skills`, which Codex, Command Code, Mistral Vibe, OpenCode and
Gemini CLI read, and adds a short note to what Codex, Command
Code and Gemini CLI always read, and prints that note for any other. Only Claude Code has the hooks, so
for the rest nothing happens by itself. In a sandbox such as Codex's,
`hobb run` needs the watcher to be running. The ChatGPT website cannot reach your machine.

## Turn it off

| Part | How |
|---|---|
| Capping of heavy commands | set `HOBB_ENTER=off` where Claude Code runs |
| Archiving | `./install.sh --watcher --archive-after 0`, or a longer time such as `720h`; give it on each rerun |
| Archiving of one folder or session | `hobb archive keep <folder or session id>` |
| The watcher, the program, and what other agents were told | `./install.sh --uninstall` |
| Hooks, skill and MCP tools | `claude plugin uninstall hobb@hobb` |

## How well it works

In a [follow-up Linux test](bench/results/launch/README.md) with 200 idle
processes, median launch time with verified limits fell from 23.76 ms to
20.31 ms. On a lightly loaded machine the change had little effect on
Go test throughput. All 1,152 timed jobs finished.

The [queue benchmark](bench/results/queue/README.md) ran 512 short Go tests.
With eight workers on four logical CPUs, the median time for a batch of
eight managed jobs fell from 1.27 seconds to 0.62 seconds. Unmanaged jobs
took 0.42 seconds in the second trial. The change did not improve the
smaller worker counts.

On a shared four-core Linux machine, the median time for a repeated `agents`
request fell from 254 ms to 26 ms. The MCP server uses recent CPU readings
to calculate usage while it checks which processes are running now.
The first request still needs a sample. This measures the time to check the
machine, not the time to compile your code.

To compare two builds on your machine, run:

```bash
python3 bench/repeated.py --before /path/to/old/hobb --after /path/to/new/hobb
```

[See the timings and test setup](docs/details.md#repeated-agent-requests).

On a 4-core VPS with 12 live agent sessions, hobb found all 12 and tied 3 of
4 planted jobs to the right session, in about 270 ms. The closest tools,
[abtop](https://github.com/graykode/abtop) and
[agtop](https://github.com/MBrassey/agtop), found 11 and 4 sessions and tied 1 and
0 jobs; they also show tokens and cost, which hobb does not. We planted the
jobs ourselves, so they favour what hobb is built for. The watcher takes about
0.7% of one core on a quiet machine, more on a busy one. [Methods, full tables and limits](docs/details.md#compared-with-abtop-and-agtop).

It is young. It runs on its author's server, where capping and archiving have
worked in real sessions. Slowing a CPU hog without being asked has so far run only
in tests and dry runs. Claude Code and Codex have used it for real work; the other
agents named above have not. Every change is tested on Linux and Windows, with a real
install on each. macOS builds only and has no runtime support; see
[Platforms](#platforms). The replay check gets all 55
made-up situations right, including 13 of 13 alert cases. These are synthetic
decision tests, separate from real reliability.

The [development logbook](docs/logbook.md) covers the safety checks we plan to test and how we will measure completed jobs per hour.

## Privacy

Everything stays on your machine. hobb reads process facts and session
metadata, never conversation text. The optional history keeps numbers only: no
commands, paths, branches or session ids.
[More](docs/details.md#history).

## Licence

[MIT](LICENSE).
