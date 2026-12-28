package activity

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// hz is USER_HZ, fixed at 100 on every architecture Go supports on Linux.
const hz = 100

// Take reads the machine once, plus a light first pass for CPU use over sample.
func Take(sample, idle time.Duration, warn func(string)) (Report, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Report{}, fmt.Errorf("find the home directory: %w", err)
	}
	procs, hidden, now, err := readProcs("/proc", sample)
	if err != nil {
		return Report{}, err
	}
	return Build(Input{
		Now: now, Self: int32(os.Getpid()), Procs: procs, IdleLimit: idle, Hidden: hidden,
		Claude: claudeRecords(claudeDir(home), warn), Runs: hubRuns(hubDir(home), warn),
	}), nil
}

func claudeDir(home string) string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	return filepath.Join(home, ".claude")
}

func hubDir(home string) string {
	if d := os.Getenv("DAMI_HUB_DIR"); d != "" {
		return d
	}
	return filepath.Join(home, ".dami", "hub")
}

type stat struct {
	comm      string
	ppid      int32
	group     int32
	session   int32
	cpu, born uint64
}

// parseStat reads /proc/<pid>/stat. comm may hold spaces and brackets, so the
// fields are counted from the last closing bracket.
func parseStat(b []byte) (stat, bool) {
	open, end := bytes.IndexByte(b, '('), bytes.LastIndexByte(b, ')')
	if open < 0 || end < open {
		return stat{}, false
	}
	f := strings.Fields(string(b[end+1:]))
	if len(f) < 20 || f[0] == "Z" || f[0] == "X" {
		return stat{}, false
	}
	num := func(i int) uint64 { n, _ := strconv.ParseUint(f[i], 10, 64); return n }
	return stat{comm: string(b[open+1 : end]), ppid: int32(num(1)), group: int32(num(2)), session: int32(num(3)), cpu: num(11) + num(12), born: num(19)}, true
}

// Alive reports whether m is still the same running process.
func Alive(m Member) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(int(m.Pid)) + "/stat")
	if err != nil {
		return false
	}
	s, ok := parseStat(b)
	return ok && s.born == m.StartTicks
}

// readStats also lists the processes that exist and refuse to be read.
func readStats(root string) (map[int32]stat, []int32, error) {
	d, err := os.Open(root)
	if err != nil {
		return nil, nil, fmt.Errorf("list processes: %w", err)
	}
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return nil, nil, fmt.Errorf("list processes: %w", err)
	}
	var refused []int32
	out := make(map[int32]stat, len(names))
	for _, n := range names {
		pid, err := strconv.ParseInt(n, 10, 32)
		if err != nil {
			continue
		}
		// A process may exit between the listing and the read.
		if b, err := os.ReadFile(root + "/" + n + "/stat"); err == nil {
			if s, ok := parseStat(b); ok {
				out[int32(pid)] = s
			}
		} else if !gone(err) {
			refused = append(refused, int32(pid))
		}
	}
	return out, refused, nil
}

func readProcs(root string, sample time.Duration) (map[int32]*Proc, int, time.Time, error) {
	boot, err := bootTime(root)
	if err != nil {
		return nil, 0, time.Time{}, err
	}
	var first map[int32]stat
	t0 := time.Now()
	if sample > 0 {
		if first, _, err = readStats(root); err != nil {
			return nil, 0, time.Time{}, err
		}
		t0 = time.Now()
		time.Sleep(sample)
	}
	stats, refused, err := readStats(root)
	if err != nil {
		return nil, 0, time.Time{}, err
	}
	now := time.Now()
	secs := now.Sub(t0).Seconds()
	hidden := 0
	for _, pid := range refused {
		if ours(root + "/" + strconv.Itoa(int(pid))) {
			hidden++
		}
	}
	procs := make(map[int32]*Proc, len(stats))
	for pid, s := range stats {
		// Kernel threads run no agent and belong to none.
		if s.ppid == 2 || pid == 2 {
			continue
		}
		p := &Proc{Pid: pid, PPid: s.ppid, Comm: s.comm, StartTicks: s.born, Ticks: s.cpu,
			Started: boot.Add(time.Duration(s.born) * time.Second / hz)}
		// A process born inside the window has used all its time inside it.
		if f, ok := first[pid]; (!ok || f.born == s.born) && sample > 0 && s.cpu >= f.cpu {
			p.CPU = float64(s.cpu-f.cpu) / hz / secs * 100
		}
		dir := root + "/" + strconv.Itoa(int(pid))
		if exe, err := os.Readlink(dir + "/exe"); err == nil {
			p.Exe = strings.TrimSuffix(exe, " (deleted)")
		}
		if b, err := os.ReadFile(dir + "/cmdline"); err == nil {
			p.Args = strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
		}
		if b, err := os.ReadFile(dir + "/environ"); err == nil {
			p.Env = envIDs(b)
		} else if errors.Is(err, fs.ErrPermission) && ours(dir) {
			hidden++
		}
		procs[pid] = p
	}
	addDetails(root, procs)
	return procs, hidden, now, nil
}

// addDetails reads what costs more, only for processes that can matter: agents,
// what they started, and what runs below either.
func addDetails(root string, procs map[int32]*Proc) {
	listen := listeners(root)
	var wanted func(p *Proc, n int) bool
	memo := map[int32]bool{}
	wanted = func(p *Proc, n int) bool {
		if v, ok := memo[p.Pid]; ok {
			return v
		}
		v := Kind(p) != "" || p.Env.any() || uuid.MatchString(strings.Join(p.Args, " "))
		if q := procs[p.PPid]; !v && q != nil && q.StartTicks <= p.StartTicks && n < 64 {
			v = wanted(q, n+1)
		}
		memo[p.Pid] = v
		return v
	}
	for _, p := range procs {
		if !wanted(p, 0) {
			continue
		}
		dir := root + "/" + strconv.Itoa(int(p.Pid))
		if cwd, err := os.Readlink(dir + "/cwd"); err == nil {
			p.Cwd = cwd
		}
		if b, err := os.ReadFile(dir + "/status"); err == nil {
			p.Private = privateBytes(b)
		}
		readFds(dir+"/fd", p, listen)
	}
}

func readFds(dir string, p *Proc, listen map[string]uint32) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	defer d.Close()
	names, _ := d.Readdirnames(-1)
	codex := Kind(p) == "codex"
	for _, n := range names {
		to, err := os.Readlink(dir + "/" + n)
		if err != nil {
			continue
		}
		if ino, ok := strings.CutPrefix(to, "socket:["); ok {
			if port, ok := listen[strings.TrimSuffix(ino, "]")]; ok && !slices.Contains(p.Ports, port) {
				p.Ports = append(p.Ports, port)
			}
		} else if base := filepath.Base(to); codex && strings.HasPrefix(base, "rollout-") {
			id := uuid.FindString(base)
			st, err := os.Stat(to)
			if id == "" || err != nil || slices.ContainsFunc(p.Threads, func(t Thread) bool { return t.ID == id }) {
				continue
			}
			p.Threads = append(p.Threads, Thread{ID: id, LastActive: st.ModTime()})
		}
	}
}

// listeners maps socket inodes to listening TCP ports.
func listeners(root string) map[string]uint32 {
	out := map[string]uint32{}
	for _, name := range []string{"tcp", "tcp6"} {
		b, err := os.ReadFile(root + "/net/" + name)
		if err != nil {
			continue // no IPv6, say
		}
		for line := range strings.Lines(string(b)) {
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != "0A" {
				continue
			}
			_, hex, ok := strings.Cut(f[1], ":")
			if port, err := strconv.ParseUint(hex, 16, 16); ok && err == nil {
				out[f[9]] = uint32(port)
			}
		}
	}
	return out
}

// ours: the process runs as our user, so its agent could be one we report.
func ours(dir string) bool {
	st, err := os.Stat(dir)
	if err != nil {
		return false
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	return !ok || int(sys.Uid) == os.Getuid()
}

// SessionIDs are the session ids in one process's environment, Claude's first;
// nil when there are none or it cannot be read. Nothing else is kept.
func SessionIDs(pid int32) []string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(int(pid)) + "/environ")
	if err != nil {
		return nil
	}
	var ids []string
	e := envIDs(b)
	for _, id := range []string{e.Claude, e.Codex} {
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func envIDs(environ []byte) EnvIDs {
	var e EnvIDs
	for kv := range bytes.SplitSeq(environ, []byte{0}) {
		k, v, _ := bytes.Cut(kv, []byte("="))
		switch string(k) {
		case "CLAUDE_CODE_SESSION_ID":
			e.Claude = string(v)
		case "CLAUDE_PID":
			if n, err := strconv.ParseInt(string(v), 10, 32); err == nil && n > 0 {
				e.ClaudePid = int32(n)
			}
		case "CODEX_THREAD_ID":
			e.Codex = string(v)
		case "CODEX_TOOL_CALL_ID":
			e.CodexTool = true
		}
	}
	return e
}

func privateBytes(status []byte) uint64 {
	var kb uint64
	for line := range strings.Lines(string(status)) {
		f := strings.Fields(line)
		if len(f) >= 2 && (f[0] == "RssAnon:" || f[0] == "VmSwap:") {
			n, _ := strconv.ParseUint(f[1], 10, 64)
			kb += n
		}
	}
	return kb << 10
}

func bootTime(root string) (time.Time, error) {
	b, err := os.ReadFile(root + "/stat")
	if err != nil {
		return time.Time{}, fmt.Errorf("read boot time: %w", err)
	}
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "btime "); ok {
			n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil {
				return time.Time{}, fmt.Errorf("read boot time: %w", err)
			}
			return time.Unix(n, 0), nil
		}
	}
	return time.Time{}, errors.New("no boot time in /proc/stat")
}

func claudeRecords(dir string, warn func(string)) []ClaudeRecord {
	files, _ := filepath.Glob(filepath.Join(dir, "sessions", "*.json"))
	var out []ClaudeRecord
	for _, f := range files {
		var r ClaudeRecord
		if readJSON(f, &r, warn) {
			out = append(out, r)
		}
	}
	return out
}

func hubRuns(dir string, warn func(string)) []Run {
	files, _ := filepath.Glob(filepath.Join(dir, "*", "state.json"))
	var out []Run
	for _, f := range files {
		var st struct {
			Runs map[string]Run `json:"runs"`
		}
		if !readJSON(f, &st, warn) {
			continue
		}
		for id, r := range st.Runs {
			r.ID, r.Hub = id, filepath.Base(filepath.Dir(f))
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b Run) int { return strings.Compare(a.Hub+"/"+a.ID, b.Hub+"/"+b.ID) })
	return out
}

func readJSON(path string, into any, warn func(string)) bool {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false // ended while we looked
	}
	if err == nil {
		err = json.Unmarshal(b, into)
	}
	if err != nil {
		warn(fmt.Sprintf("%s: %v", path, err))
		return false
	}
	return true
}

// Using lists, for each directory, the processes with their working directory,
// program, an argument or an open file inside it.
func Using(dirs []string) (UsingResult, error) {
	return usingFrom("/proc", os.Getuid(), int32(os.Getpid()), dirs)
}

func usingFrom(root string, selfUID int, selfPid int32, dirs []string) (UsingResult, error) {
	stats, refused, err := readStats(root)
	if err != nil {
		return UsingResult{}, err
	}
	res := UsingResult{ByDir: map[string][]string{}}
	for _, pid := range refused {
		if st, err := os.Stat(root + "/" + strconv.Itoa(int(pid))); err == nil {
			if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != selfUID {
				res.HiddenOther++
			} else {
				res.HiddenOur++
			}
		}
	}
	clean := make([]string, len(dirs))
	for i, d := range dirs {
		clean[i] = filepath.Clean(d)
	}
	// The shells that run this very command name the folder too.
	callers := map[int32]bool{}
	for pid := selfPid; pid > 1 && !callers[pid]; pid = stats[pid].ppid {
		callers[pid] = true
	}
	for pid, s := range stats {
		if s.ppid == 2 || pid == 2 || pid == selfPid {
			continue
		}
		dir := root + "/" + strconv.Itoa(int(pid))
		var exact, args []string
		unreadable := false
		// What is gone is no use of a folder: the process ended, or is past
		// giving up its files. Only a refusal hides one.
		note := func(err error) {
			unreadable = unreadable || !gone(err)
		}
		for _, l := range []string{"/cwd", "/exe"} {
			if to, err := os.Readlink(dir + l); err == nil {
				exact = append(exact, strings.TrimSuffix(to, " (deleted)"))
			} else {
				note(err)
			}
		}
		if b, err := os.ReadFile(dir + "/cmdline"); err == nil {
			if len(b) > 0 && !callers[pid] {
				args = strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
			}
		} else {
			note(err)
		}
		if fds, err := os.ReadDir(dir + "/fd"); err == nil {
			for _, fd := range fds {
				if to, err := os.Readlink(dir + "/fd/" + fd.Name()); err == nil {
					exact = append(exact, strings.TrimSuffix(to, " (deleted)"))
				} else {
					note(err)
				}
			}
		} else {
			note(err)
		}
		if unreadable {
			// Re-check /stat so a process that exited mid-read is not counted.
			if uid, ok := procUID(dir, s.born); ok {
				if uid == selfUID {
					res.HiddenOur++
				} else {
					res.HiddenOther++
				}
			}
		}
		for i, d := range dirs {
			c := clean[i]
			if slices.ContainsFunc(exact, func(p string) bool { return pathInside(p, c) }) ||
				slices.ContainsFunc(args, func(a string) bool { return argMentionsDir(a, c) }) {
				res.ByDir[d] = append(res.ByDir[d], fmt.Sprintf("%s (pid %d)", s.comm, pid))
			}
		}
	}
	for _, users := range res.ByDir {
		slices.Sort(users)
	}
	return res, nil
}

func procUID(dir string, born uint64) (int, bool) {
	b, err := os.ReadFile(dir + "/stat")
	if err != nil {
		return 0, false
	}
	if cur, ok := parseStat(b); !ok || cur.born != born {
		return 0, false
	}
	if sb, err := os.ReadFile(dir + "/status"); err == nil {
		for line := range strings.Lines(string(sb)) {
			f := strings.Fields(line)
			if len(f) >= 2 && f[0] == "Uid:" {
				if uid, err := strconv.Atoi(f[1]); err == nil {
					return uid, true
				}
			}
		}
	}
	st, err := os.Stat(dir)
	if err != nil {
		return 0, false
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(sys.Uid), true
}

// gone: the process, or what was read of it, no longer exists.
func gone(err error) bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) }

func pathInside(p, dir string) bool {
	if dir == "/" {
		return strings.HasPrefix(p, "/")
	}
	return p == dir || strings.HasPrefix(p, dir+"/")
}

// argMentionsDir reports whether arg names dir or a path below it on whole path
// component boundaries, wherever it stands: alone, after a flag, or in a shell
// script. dir may contain spaces.
func argMentionsDir(arg, dir string) bool {
	if dir == "" {
		return false
	}
	// inName: the character could go on or begin a file name, so that the text
	// names another folder. When in doubt it is a use.
	inName := func(c byte) bool {
		return c >= 0x80 || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || strings.IndexByte("._-+@~%", c) >= 0
	}
	for off := 0; off <= len(arg); {
		idx := strings.Index(arg[off:], dir)
		if idx < 0 {
			return false
		}
		start := off + idx
		end := start + len(dir)
		// -C/dir and -I/dir name the folder too.
		flag := start >= 2 && arg[start-2] == '-' && (start == 2 || !inName(arg[start-3]) && arg[start-3] != '/')
		if (start == 0 || !inName(arg[start-1]) || flag) && (dir == "/" || end == len(arg) || !inName(arg[end])) {
			return true
		}
		off = start + 1
	}
	return false
}

// Ticks is now in the units of a process's start time.
func Ticks() uint64 { return uint64(Uptime()) / (1e9 / hz) }

// Uptime is the time since boot, suspends included. Nobody can set it back.
func Uptime() time.Duration {
	var t unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &t); err != nil {
		return 0
	}
	return time.Duration(t.Nano())
}

func readStat(pid int32) (stat, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(int(pid)) + "/stat")
	if err != nil {
		return stat{}, false
	}
	return parseStat(b)
}

// Parent is the pid of the process above pid, 0 for none.
func Parent(pid int32) int32 {
	s, _ := readStat(pid)
	return s.ppid
}

// Young says whether pid is a process below one of members and was born at or
// after since, when they were listed, so that the list could not have it.
func Young(pid int32, members []Member, since uint64) bool {
	known := map[int32]uint64{}
	for _, m := range members {
		known[m.Pid] = m.StartTicks
	}
	s, ok := readStat(pid)
	if !ok || s.born < since {
		return false
	}
	for n := 0; ok && s.ppid > 1 && n < 64; n++ {
		above, live := readStat(s.ppid)
		if live && above.born == known[s.ppid] {
			return true
		}
		s, ok = above, live
	}
	return false
}

// Leaders are the members that lead a process group or session.
func Leaders(members []Member) []Member {
	var out []Member
	for _, m := range members {
		if s, ok := readStat(m.Pid); ok && s.born == m.StartTicks && (s.group == m.Pid || s.session == m.Pid) {
			out = append(out, m)
		}
	}
	return out
}

// Grouped lists the live processes in the groups and sessions of leaders, also
// after a leader ended: the kernel does not give its pid away while they exist.
func Grouped(leaders []Member) ([]Member, error) {
	stats, _, err := readStats("/proc")
	if err != nil {
		return nil, err
	}
	led := map[int32]bool{}
	for _, m := range leaders {
		if s, ok := stats[m.Pid]; !ok || s.born == m.StartTicks {
			led[m.Pid] = true
		}
	}
	var out []Member
	for pid, s := range stats {
		if led[s.group] || led[s.session] {
			out = append(out, Member{pid, s.born})
		}
	}
	return out, nil
}

// Below lists the live processes under any of roots, roots included.
func Below(roots []Member) ([]Member, error) {
	stats, _, err := readStats("/proc")
	if err != nil {
		return nil, err
	}
	in := map[int32]bool{}
	for _, m := range roots {
		if s, ok := stats[m.Pid]; ok && s.born == m.StartTicks {
			in[m.Pid] = true
		}
	}
	for grew := true; grew; {
		grew = false
		for pid, s := range stats {
			if q, ok := stats[s.ppid]; ok && in[s.ppid] && !in[pid] && q.born <= s.born {
				in[pid], grew = true, true
			}
		}
	}
	out := []Member{}
	for pid := range in {
		out = append(out, Member{pid, stats[pid].born})
	}
	return out, nil
}
