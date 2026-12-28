#!/usr/bin/env bash
# Builds hobb into ~/.local/bin and, when asked, runs its watcher as a
# systemd service. With --all it also has each agent here set up: Claude Code
# through its own plugin command, the others through hobb connect.
set -euo pipefail

usage() {
	cat <<'EOF'
usage: ./install.sh [--all | --watcher] [--archive-after <duration>] [--dry-run]
       ./install.sh --uninstall [--dry-run]
  (nothing)    build hobb into ~/.local/bin
  --watcher    also install and start the watcher as a systemd service
  --all        --watcher, and set up the agents found here: the plugin for Claude
               Code, a skill and a short note for the others
  --archive-after <duration>
               with --watcher or --all: archive sessions unused this long (at least 1h),
               or 0 to archive nothing; give it on each run
  --uninstall  stop and remove that service and the binary; state is kept
  --dry-run    print each step and change nothing
EOF
}

die() {
	echo "install.sh: $*" >&2
	exit 1
}

watcher=0 all=0 uninstall=0 dry=0 after=
while (($#)); do
	arg=$1
	shift
	case $arg in
	--watcher) watcher=1 ;;
	--all) all=1 watcher=1 ;;
	--archive-after | --archive-after=*)
		if [[ $arg == *=* ]]; then
			after=${arg#*=}
		else
			after=${1-}
			(($#)) && shift
		fi
		# It goes into the unit's command line, so nothing but a duration.
		[[ $after =~ ^(0|([0-9]+(\.[0-9]+)?[hms])+)$ ]] || die "--archive-after needs a duration such as 720h, or 0 to archive nothing"
		;;
	--uninstall) uninstall=1 ;;
	--dry-run) dry=1 ;;
	-h | --help) usage && exit 0 ;;
	*) usage >&2 && exit 2 ;;
	esac
done
if ((watcher && uninstall)) || { [[ -n $after ]] && ((!watcher)); }; then
	usage >&2
	exit 2
fi

[[ $(uname -s) == Linux ]] || die "this installer is for Linux; on Windows run install.ps1"
[[ ${HOME:-} == /* ]] || die "HOME is not set to a full path"
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
bindir=$HOME/.local/bin
bin=$bindir/hobb
name=hobb-watch.service
# The variable is for the tests, which must not write under /etc.
system_units=${HOBB_SYSTEM_UNIT_DIR:-/etc/systemd/system}
uid=$(id -u)
if [[ $uid == 0 ]]; then
	ctl=(systemctl)
	journal="journalctl -u $name"
	unit=$system_units/$name
	target=multi-user.target
else
	ctl=(systemctl --user)
	journal="journalctl --user -u $name"
	unit=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/$name
	target=default.target
fi

# The line by which a rerun or --uninstall knows the unit is ours to change.
marker="# Written by hobb's install.sh, which rewrites it; put changes in a drop-in."

find_go() {
	command -v go || echo /usr/local/go/bin/go
}

# Something else at the unit's path: a link, a folder, or a file without our line.
foreign_unit() {
	[[ -L $unit ]] && return 0
	[[ -e $unit ]] || return 1
	[[ -f $unit ]] && grep -qxF -- "$marker" "$unit" && return 1
	return 0
}

# Something else at the binary's path. Go reads what a binary was built from
# without running it.
foreign_bin() {
	[[ -L $bin ]] && return 0
	[[ -e $bin ]] || return 1
	[[ -f $bin ]] || return 0
	local info
	info=$(GOTOOLCHAIN=local "$(find_go)" version -m "$bin" 2>/dev/null) || return 0
	[[ $info$'\n' != *$'\tpath\tgithub.com/Erioluwa-dev/hobb/cmd/hobb\n'* ]]
}

# run does one step, or with --dry-run only says it.
run() {
	if ((dry)); then
		echo "would run: $*"
	else
		"$@"
	fi
}

# The state folder, chosen the way the binary chooses it.
state_dir() {
	if [[ -n ${HOBB_HOME:-} ]]; then
		echo "$HOBB_HOME"
	elif [[ ${XDG_STATE_HOME:-} == /* ]]; then
		echo "$XDG_STATE_HOME/hobb"
	else
		echo "$HOME/.local/state/hobb"
	fi
}

# Another hobb watcher would be a second pair of eyes on the same machine.
# The owner decides about it; this script only says it is there.
others() {
	command -v systemctl >/dev/null || return 0
	local scope
	for scope in --system --user; do
		systemctl "$scope" list-units --type=service --state=running --no-legend --plain '*hobb*' 2>/dev/null || true
	done | awk -v own="$name" '$1 != "" && $1 != own { print $1 }' | sort -u |
		while read -r other; do
			echo "note: $other is already running. It was not touched; check that you want both."
		done
}

# quoted escapes a value for a double-quoted word in a unit file.
quoted() {
	local v=$1
	[[ $v != *$'\n'* ]] || die "a path with a newline cannot go into a unit file"
	v=${v//\\/\\\\}
	v=${v//\"/\\\"}
	v=${v//%/%%}
	printf '%s' "$v"
}

# No sandboxing: the watcher renices and reweights other services, reads the
# kernel log, asks tmux, reads the agents' files and writes its state folder.
unit_text() {
	local path=$bindir:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
	local tmux exe var
	if tmux=$(command -v tmux) && [[ :$path: != *:$(dirname "$tmux"):* ]]; then
		path=$path:$(dirname "$tmux")
	fi
	exe=$(quoted "$bin")
	exe=${exe//\$/\$\$} # ExecStart expands variables; Environment does not.
	local flags="watch --act --alerts --history"
	[[ -z $after ]] || flags="$flags --archive-after $after"
	cat <<EOF
$marker
[Unit]
Description=Hobb watcher: keeps agent work from freezing the machine

[Service]
ExecStart="$exe" $flags
Environment="HOME=$(quoted "$HOME")"
Environment="PATH=$(quoted "$path")"
EOF
	# The hooks and the watcher must agree on where the state and agents are.
	for var in HOBB_HOME XDG_STATE_HOME CLAUDE_CONFIG_DIR CLAUDE_CODE_TMPDIR DAMI_HUB_DIR TMUX_TMPDIR; do
		if [[ -n ${!var:-} ]]; then
			echo "Environment=\"$var=$(quoted "${!var}")\""
		fi
	done
	cat <<EOF
Restart=on-failure
RestartSec=10
# The CPU quota only guards against a runaway: the watcher needs about 0.5% of
# one core, and a tight quota slows each look when the machine is busiest.
# It also needs about 13 MB.
CPUQuota=50%
MemoryHigh=192M
MemoryMax=256M
TasksMax=64

[Install]
WantedBy=$target
EOF
}

install_binary() {
	local go
	go=$(find_go)
	if ((dry)); then
		echo "would run: mkdir -p $bindir"
		echo "would run: go build -o $bindir/.hobb.new.XXXXXX ./cmd/hobb (in $repo)"
		echo "would run: mv $bindir/.hobb.new.XXXXXX $bin"
		return
	fi
	[[ -x $go ]] || die "Go was not found; install it from https://go.dev/dl/ and run this again"
	mkdir -p "$bindir"
	# Built beside the old one and renamed over it, so a running copy is not broken.
	# mktemp never follows a link someone left at the name.
	new=$(mktemp "$bindir/.hobb.new.XXXXXX")
	(cd "$repo" && "$go" build -o "$new" ./cmd/hobb) || die "the build failed; $bin is unchanged"
	chmod 755 "$new"
	mv -f "$new" "$bin"
	echo "installed $bin"
}

install_watcher() {
	# The binary has the last word on the duration, as the service would otherwise
	# fail to start. An interval of 0 stops it before it does anything.
	if [[ -n $after ]] && ! ((dry)); then
		local said
		said=$("$bin" watch --act --dry-run --archive-after "$after" --interval 0s 2>&1) || true
		[[ $said == *--interval* ]] || die "${said:-the duration was refused}; the binary is installed, the watcher is unchanged"
	fi
	if ((dry)); then
		echo "would write $unit:"
		unit_text
	else
		local text
		text=$(unit_text)
		mkdir -p "$(dirname "$unit")"
		# Written beside and renamed, so a half unit is never read.
		new_unit=$(mktemp "$unit.new.XXXXXX")
		printf '%s\n' "$text" >"$new_unit"
		chmod 644 "$new_unit"
		mv -f "$new_unit" "$unit"
		echo "wrote $unit"
	fi
	local step
	for step in daemon-reload "enable $name" "restart $name"; do
		# shellcheck disable=SC2086 # each step is a verb and its unit
		run "${ctl[@]}" $step || die "'${ctl[*]} $step' failed; the binary is installed, the watcher is not running. See: $journal"
	done
	echo "watcher: ${ctl[*]} status $name    log: $journal    what it did: hobb actions"
	if [[ $uid != 0 ]]; then
		echo "To keep it running after you log out: loginctl enable-linger"
		echo "Without root it may not read the kernel log or undo a lowered priority."
	fi
}

# Each step may fail without undoing the rest: hobb works without it.
connect_agents() {
	plugin=0
	if command -v claude >/dev/null; then
		if run claude plugin marketplace add "$repo" </dev/null && run claude plugin install hobb@hobb </dev/null; then
			plugin=1
		else
			echo "note: the Claude Code plugin was not installed; see above, then run the two commands below"
		fi
	else
		echo "Claude Code was not found, so its plugin was not installed."
	fi
	run "$bin" connect --yes || echo "note: 'hobb connect --yes' did not finish; run it again"
}

next_steps() {
	echo
	case :${PATH:-}: in
	*:"$bindir":*) echo "$bindir is on your PATH." ;;
	*) echo "$bindir is not on your PATH. Add this to your shell profile: export PATH=\"$bindir:\$PATH\"" ;;
	esac
	echo "Next:"
	if ((plugin)); then
		echo "  Restart Claude Code, or start a new session, so that it loads the plugin."
		echo "  Keep $repo: the plugin is read from there."
	else
		echo "  claude plugin marketplace add \"$repo\""
		echo "  claude plugin install hobb@hobb"
	fi
	echo "  In default permission mode, also allow in your settings: Bash($bin enter:*) and Bash(exit 75)"
	if ((watcher)); then
		return
	fi
	if [[ -e $unit ]]; then
		echo "  The watcher still runs the old build: ${ctl[*]} restart $name"
	else
		echo "  To have the watcher run by itself: ./install.sh --watcher"
	fi
}

remove() {
	local left=0
	if foreign_unit; then
		echo "left $unit and its service alone: install.sh did not write it. Remove it yourself if it is hobb's."
		left=1
	elif [[ -e $unit ]]; then
		run "${ctl[@]}" disable --now "$name" || die "could not stop $name; nothing was removed"
		run rm -f "$unit"
		run "${ctl[@]}" daemon-reload
	else
		echo "no watcher service at $unit"
	fi
	if [[ $uid != 0 && -e $system_units/$name ]]; then
		echo "note: $system_units/$name belongs to root and is still there; run --uninstall as root."
	fi
	if foreign_bin; then
		echo "left $bin alone: it is not a hobb build that Go can name. Remove it yourself if it should go."
		left=1
	elif [[ -e $bin ]]; then
		# Only the binary knows what it told the other agents.
		run "$bin" connect --remove --yes || echo "note: 'hobb connect --remove --yes' did not finish"
		run rm -f "$bin"
	else
		echo "no binary at $bin"
	fi
	if ((dry)); then
		echo "would keep the state folder: $(state_dir)"
	else
		echo "kept the state folder: $(state_dir)"
	fi
	echo "A priority or CPU share the watcher had lowered stays until that job ends."
	echo "If you added the plugin: claude plugin uninstall hobb@hobb"
	return "$left"
}

# Under sudo, HOME is often still the user's, and root would leave files there
# that the user's own hooks cannot open.
if [[ $uid == 0 && -n ${SUDO_USER:-} && $SUDO_USER != root ]]; then
	die "do not use sudo: run it as $SUDO_USER, or from a root login shell"
fi

if ((uninstall)); then
	remove
	exit
fi
if ((watcher)) && ! command -v systemctl >/dev/null; then
	die "no systemd here; run without --watcher and start 'hobb watch --act --alerts --history' yourself"
fi
# Checked before anything is built or written.
if ((watcher)) && foreign_unit; then
	die "$unit is not a file install.sh wrote; move it away and run this again"
fi
if foreign_bin; then
	die "$bin is not a hobb build (a link, a folder or another program, or Go is missing); move it away and run this again"
fi
new='' new_unit='' plugin=0
trap 'rm -f ${new:+"$new"} ${new_unit:+"$new_unit"}' EXIT
others
install_binary
if ((all)); then
	connect_agents
fi
if ((watcher)); then
	install_watcher
fi
next_steps
