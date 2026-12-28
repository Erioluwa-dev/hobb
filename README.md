<p align="center">
  <img src="docs/logo.svg" alt="hobb" width="320">
</p>

<p align="center">
  <b>Keeps your machine tidy while your coding agents work.</b>
</p>

hobb shows which Claude Code or Codex session owns every process, port and
worktree. It keeps heavy work in check by itself, and puts away sessions nobody
uses.

[![A Claude Code session starts a server and a heavy build; hobb names both, says the CPU is short, and slows the build down](docs/demo.gif)](docs/demo.mp4)

*A real Claude Code session, 83 seconds in real time. Click for the 4K video.*

## Why

Start five agents on a small server and soon a build takes every core, a port is
taken by nobody knows whom, and yesterday's sessions still hold memory. The
agents cannot see each other, so each one guesses, or kills the wrong process.
hobb gives them, and you, the same answer to one question: whose is this,
and is there room for more?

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

You need Linux with systemd, [Go](https://go.dev/dl/) 1.27 or later, and Claude
Code for the plugin.

```bash
git clone https://github.com/Erioluwa-dev/hobb.git
cd hobb
./install.sh --watcher                  # build into ~/.local/bin and start the watcher
claude plugin marketplace add "$PWD"
claude plugin install hobb@hobb
```

To look before it acts, run `./install.sh` without `--watcher`, then
`hobb watch --act --dry-run`. The first check for unused sessions comes
after 10 minutes.

In auto and bypass permission modes that is all. In the other modes, heavy
commands are left alone until you
[allow two lines in your settings](docs/details.md#which-commands-get-grouped-and-permission-modes).

On Windows, `install.ps1` installs the commands that work there: `ps`, `port`,
`kill`, `du`, `ask` and `claim`.

## Use it yourself

```bash
hobb agents             # every agent session, its jobs, and which are unused
hobb budget             # how much may be used now, who holds the rest, who waits
hobb run --mem 3G --cpus 2 -- <command>   # wait for a turn, then run with that much kept for it
hobb advise             # is the machine short of anything, whose job is it, is there room for more
hobb port 3000          # who holds this port
hobb limit <pid>        # make a job yield CPU; --undo takes it off
hobb worktrees --size   # who uses each worktree, and what it would free
hobb reclaim            # what could be deleted, biggest first
hobb health             # disk, memory, pressure and failed services
hobb help               # everything else
```

`kill`, `limit` and `archive` show their plan first and act with `--yes`.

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
| The watcher and the program | `./install.sh --uninstall` |
| Hooks, skill and MCP tools | `claude plugin uninstall hobb@hobb` |

## How well it works

On a 4-core VPS with 12 live agent sessions, hobb found all 12 and tied 3 of
4 planted jobs to the right session, in about 270 ms. The closest tools,
[abtop](https://github.com/graykode/abtop) and
[agtop](https://github.com/MBrassey/agtop), found 11 and 4 sessions and tied 1 and
0 jobs; they also show tokens and cost, which hobb does not. We planted the
jobs ourselves, so they favour what hobb is built for. The watcher takes about
0.5% of one core. [Methods, full tables and limits](docs/details.md#compared-with-abtop-and-agtop).

It is young. It runs on its author's server, where capping and archiving have
worked in real sessions. Slowing a CPU hog without being asked has so far run only
in tests and dry runs. Claude Code and Codex have used it for real work; the other
agents named above have not. The Windows commands have not been tested since
`hobb run` was added, and macOS has not been tried.

## Privacy

Everything stays on your machine. hobb reads process facts and session
metadata, never conversation text. The optional history keeps numbers only: no
commands, paths, branches or session ids.
[More](docs/details.md#history).

## Licence

[MIT](LICENSE).
