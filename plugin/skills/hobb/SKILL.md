---
name: hobb
description: Share this machine with the other agents on it. Use BEFORE running anything heavy or long (a build, test suite, render, encode, training, data job, batch, any CPU-heavy or memory-heavy command), or when the server is said to be busy or slow - it says how much CPU and memory you may use and starts the job in its turn with `hobb run`, instead of `nice` or a waiting loop. Also when a port is taken, a command was killed or exited 75, the disk is full, or before stopping a process you did not start.
---
# hobb

Tools named alone are hobb's MCP tools; `hobb ...` is a shell command.

## Already done for you

Leave these to hobb:
- In Claude Code, with its hooks on, heavy commands (builds, test suites) start in a shared, capped group. The session's first message says if they do not. In every other agent nothing is grouped by itself: start heavy work with `hobb run`.
- With its watcher running (`hobb watch --act`), long CPU hogs are made to yield and idle sessions are archived. `hobb actions` lists what it did.

## When

**Before a long or heavy run, or a batch of them**: `budget` says how many cores and how much memory you may use, who holds the rest and who waits. Then start it with

`hobb run --mem 3G --cpus 2 --for 20m -- <command>`

It waits its turn, keeps that much for the job and caps the job there. Ask for what the job needs: too little gets it killed, too much makes others wait. When the peak varies, `--mem 3G --max 5G` keeps 3 GB and caps at 5. Without `--mem` nothing is capped tightly, but only 1 GB is kept. For a long queue run it in the background with `--wait 1h`; never write a waiting loop of your own. A command that only orders work or waits for it (a remote render, a CI watch, a queue's client) runs without `hobb run`: it would keep a turn from others, even from the job it waits for. The command can size itself by `$HOBB_CPUS` and `$HOBB_MEMORY`.

If hobb cannot set the limits, `hobb run` warns and runs the command uncapped. For a job that must not run uncapped (for example a build or test with side effects), add `--require-limits`: it refuses before starting with exit 69, a setup failure and not a busy machine. Do not silently retry a job that ran uncapped or failed to set limits; opt in with `--require-limits` when retrying it. With `--auto`, exit 78 and "NOT started" mean no reservation could be picked: pass `--mem <size>` instead of `--auto`.

**The machine is slow**: `advise` and `health` name what is short and whose job is behind it; `agents` shows every session's jobs. Act on your own jobs. For another's, use "Before stopping" below, or tell the user what `advise` suggests.

**A port is taken**: `port`. If the server is yours, reuse or stop it. If not, use another port, or ask first as below.

**A command exited 75 and hobb said "NOT started"**: there was no room. Use `hobb run` with a longer `--wait`, or run it smaller (fewer parallel jobs, one package).

**A command was killed**: `hobb actions` and `health` say whether it ran out of memory. If it did, rerun it smaller.

**The disk is full**: `hobb reclaim` lists what could go, biggest first; `du` shows cost per worktree. Show the user the list and delete only what they say yes to.

**Before stopping anything not your own**:
1. `ps` or `port` to find the owner.
2. `ask`, which records the question and gives you a message for the owner session.
3. Go on only when the answer is `release`. `keep` or no answer means leave it running.
4. `kill_plan`, read the plan, then `kill_confirm`.

**You start a server you will keep using**: `claim` it. Check `inbox` when told someone asked about your processes, and reply with `answer`.

**The user wants a session or folder left alone**: `hobb archive keep <folder>`.

## Rules

- A cap or a refusal stands: stay in the group you were put in, and make the work smaller instead.
- Deleting needs the user's yes.
- Another session's process needs its owner's `release` first.
