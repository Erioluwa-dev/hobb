package activity

import (
	"bytes"
	"cmp"
	"encoding/binary"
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
	"unsafe"

	"golang.org/x/sys/unix"
)

// hz is USER_HZ, fixed at 100 on every architecture Go supports on Linux.
const hz = 100

const (
	// A previous look older than this is too far back to measure CPU from.
	sampleStale = 2 * time.Minute
	// A previous look this recent is too close to measure CPU from.
	sampleSoon = 500 * time.Millisecond
	// Details of processes addDetails does not want are re-read this often,
	// to see an exec that kept its pid, start ticks and comm.
	detailRefresh = 60 * time.Second
	// Young processes are not cached: an exec may be about to change them.
	detailYoung = 5 * time.Second
	// Listening sockets are looked up this often, so a new port shows within it.
	listenReuse = 10 * time.Second
	// File descriptors of wanted processes are read again this often, so a
	// moved port or a new Codex rollout shows within it.
	fdReuse = 10 * time.Second
	// First fd reads start this many slots apart across fdReuse.
	fdSlots = 10
)

// Sampler takes repeated looks at the machine. From the second look CPU use
// comes from the previous stat pass, and process details and decoded state
// files are reused until they change. One goroutine calls it, one look at a
// time: it keeps maps and scratch buffers across looks and each look builds on
// the last, so two at once would race and mix their reads.
type Sampler struct {
	root     string
	now      func() time.Time
	sleep    func(time.Duration)
	boot     time.Time
	bootOK   bool
	prev     map[int32]stat
	at       time.Time
	det      map[int32]procDetail
	claude   map[string]claudeEntry
	hub      map[string]hubEntry
	hubOut   []Run
	fds      map[int32]fdEntry
	fdSlot   int
	listen   map[uint64]uint32
	listenAt time.Time
	buf      []byte
	link     []byte
	dir      []byte
}

type procDetail struct {
	born    uint64
	stack   uint64
	comm    string
	at      time.Time
	exe     string
	args    []string
	env     EnvIDs
	started time.Time
}

type fileStamp struct {
	mtime time.Time
	size  int64
	ino   uint64
	csec  int64
	cnsec int64
}

func stampOf(st fs.FileInfo) fileStamp {
	f := fileStamp{mtime: st.ModTime(), size: st.Size()}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		f.ino = sys.Ino
		f.csec, f.cnsec = sys.Ctim.Sec, sys.Ctim.Nsec
	}
	return f
}

func (f fileStamp) matches(st fs.FileInfo) bool {
	return f == stampOf(st)
}

type claudeEntry struct {
	fileStamp
	rec ClaudeRecord
}

type hubEntry struct {
	fileStamp
	runs []Run
}

type fdEntry struct {
	born     uint64
	at       time.Time
	sockets  []uint64
	rollouts []rollout
}

type rollout struct {
	id, path string
}

// NewSampler returns a sampler for one loop of looks at this machine.
func NewSampler() *Sampler {
	return &Sampler{
		root: "/proc", now: time.Now, sleep: time.Sleep,
		det: map[int32]procDetail{}, claude: map[string]claudeEntry{}, hub: map[string]hubEntry{},
		fds: map[int32]fdEntry{},
	}
}

// Take reads the machine once, plus a light first pass for CPU use over sample.
func Take(sample, idle time.Duration, warn func(string)) (Report, error) {
	return NewSampler().Take(sample, idle, warn)
}

// Take reads the machine, reusing the previous look for CPU use when it is
// recent enough.
func (s *Sampler) Take(sample, idle time.Duration, warn func(string)) (Report, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Report{}, fmt.Errorf("find the home directory: %w", err)
	}
	procs, hidden, now, err := s.procs(sample)
	if err != nil {
		return Report{}, err
	}
	return Build(Input{
		Now: now, Self: int32(os.Getpid()), Procs: procs, IdleLimit: idle, Hidden: hidden,
		Claude: s.claudeRecords(claudeDir(home), warn), Runs: s.hubRuns(hubDir(home), warn),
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
	// stack is where the main stack starts. The kernel picks a new place at
	// every exec, so a change shows one that kept pid, start and comm. Zero
	// when it may not be read.
	stack uint64
}

// parseStat reads /proc/<pid>/stat. comm may hold spaces and brackets, so the
// fields are counted from the last closing bracket.
func parseStat(b []byte) (stat, bool) {
	open, end := bytes.IndexByte(b, '('), bytes.LastIndexByte(b, ')')
	if open < 0 || end < open {
		return stat{}, false
	}
	var f [26]uint64
	i := end + 1
	for n := range f {
		for i < len(b) && b[i] <= ' ' {
			i++
		}
		start := i
		for i < len(b) && b[i] > ' ' {
			i++
		}
		if start == i {
			if n > 19 {
				break
			}
			return stat{}, false
		}
		tok := b[start:i]
		if n == 0 {
			if len(tok) != 1 || tok[0] == 'Z' || tok[0] == 'X' {
				return stat{}, false
			}
			continue
		}
		switch n {
		case 1, 2, 3, 11, 12, 19, 25:
			v, ok := parseUint(tok)
			if !ok {
				return stat{}, false
			}
			f[n] = v
		}
	}
	return stat{comm: string(b[open+1 : end]), ppid: int32(f[1]), group: int32(f[2]), session: int32(f[3]), cpu: f[11] + f[12], born: f[19], stack: f[25]}, true
}

func parseUint(b []byte) (uint64, bool) {
	if len(b) == 0 {
		return 0, false
	}
	var n uint64
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + uint64(c-'0')
	}
	return n, true
}

// readBuf fills buf from path, reusing its storage. The result lives until
// buf is used again. It avoids os.ReadFile, which asks fstat and registers
// every proc file with the poller before reading.
func readBuf(path string, buf []byte) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	buf = buf[:0]
	for {
		if len(buf) == cap(buf) {
			n := cap(buf) * 2
			if n < 4096 {
				n = 4096
			}
			nb := make([]byte, len(buf), n)
			copy(nb, buf)
			buf = nb
		}
		n, err := unix.Read(fd, buf[len(buf):cap(buf)])
		if n > 0 {
			buf = buf[:len(buf)+n]
		}
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return buf, err
		}
		if n == 0 {
			return buf, nil
		}
	}
}

func (s *Sampler) read(path string) ([]byte, error) {
	b, err := readBuf(path, s.buf)
	if b != nil {
		s.buf = b[:0]
	}
	return b, err
}

func (s *Sampler) readlink(path string) (string, error) {
	if len(s.link) == 0 {
		s.link = make([]byte, 4096)
	}
	for {
		n, err := unix.Readlink(path, s.link)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return "", err
		}
		return string(s.link[:n]), nil
	}
}

// pidsIn lists the numeric entries of root without allocating a name for each.
func pidsIn(root string) ([]int32, error) {
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	var buf [4096]byte
	var pids []int32
	for {
		n, err := unix.Getdents(fd, buf[:])
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return nil, err
		}
		if n <= 0 {
			return pids, nil
		}
		for off := 0; off+19 <= n; {
			reclen := int(binary.NativeEndian.Uint16(buf[off+16:]))
			if reclen <= 0 || off+reclen > n {
				break
			}
			name := buf[off+19 : off+reclen]
			if i := bytes.IndexByte(name, 0); i >= 0 {
				name = name[:i]
			}
			if pid, ok := parsePid(name); ok {
				pids = append(pids, pid)
			}
			off += reclen
		}
	}
}

func parsePid(b []byte) (int32, bool) {
	if len(b) == 0 || len(b) > 10 {
		return 0, false
	}
	var n int64
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int64(c-'0')
	}
	if n > 1<<31-1 {
		return 0, false
	}
	return int32(n), true
}

// Alive reports whether m is still the same running process.
func Alive(m Member) bool {
	b, err := readBuf("/proc/"+strconv.Itoa(int(m.Pid))+"/stat", nil)
	if err != nil {
		return false
	}
	s, ok := parseStat(b)
	return ok && s.born == m.StartTicks
}

// readStats also lists the processes that exist and refuse to be read.
func readStats(root string) (map[int32]stat, []int32, error) {
	var buf []byte
	return readStatsWith(root, func(path string) ([]byte, error) {
		b, err := readBuf(path, buf)
		if b != nil {
			buf = b[:0]
		}
		return b, err
	})
}

func (s *Sampler) readStats() (map[int32]stat, []int32, error) {
	return readStatsWith(s.root, s.read)
}

func readStatsWith(root string, read func(string) ([]byte, error)) (map[int32]stat, []int32, error) {
	pids, err := pidsIn(root)
	if err != nil {
		return nil, nil, fmt.Errorf("list processes: %w", err)
	}
	var refused []int32
	out := make(map[int32]stat, len(pids))
	for _, pid := range pids {
		// A process may exit between the listing and the read.
		if b, err := read(root + "/" + strconv.Itoa(int(pid)) + "/stat"); err == nil {
			if s, ok := parseStat(b); ok {
				out[pid] = s
			}
		} else if !gone(err) {
			refused = append(refused, pid)
		}
	}
	return out, refused, nil
}

func readProcs(root string, sample time.Duration) (map[int32]*Proc, int, time.Time, error) {
	s := NewSampler()
	s.root = root
	return s.procs(sample)
}

func (s *Sampler) bootTime() (time.Time, error) {
	if s.bootOK {
		return s.boot, nil
	}
	b, err := bootTime(s.root)
	if err != nil {
		return time.Time{}, err
	}
	s.boot, s.bootOK = b, true
	return b, nil
}

func (s *Sampler) procs(sample time.Duration) (map[int32]*Proc, int, time.Time, error) {
	boot, err := s.bootTime()
	if err != nil {
		return nil, 0, time.Time{}, err
	}
	fresh := len(s.prev) == 0 || s.at.IsZero()
	if !fresh {
		age := s.now().Sub(s.at)
		fresh = age > sampleStale || age < sampleSoon
	}
	var first map[int32]stat
	var stats map[int32]stat
	var refused []int32
	var t0, now time.Time
	if fresh {
		t0 = s.now()
		if sample > 0 {
			if first, _, err = s.readStats(); err != nil {
				return nil, 0, time.Time{}, err
			}
			t0 = s.now()
			s.sleep(sample)
		}
		if stats, refused, err = s.readStats(); err != nil {
			return nil, 0, time.Time{}, err
		}
		now = s.now()
	} else {
		first, t0 = s.prev, s.at
		if stats, refused, err = s.readStats(); err != nil {
			return nil, 0, time.Time{}, err
		}
		now = s.now()
	}
	secs := now.Sub(t0).Seconds()
	measured := !fresh || sample > 0
	hidden := 0
	for _, pid := range refused {
		if ours(s.root + "/" + strconv.Itoa(int(pid))) {
			hidden++
		}
	}
	procs := make(map[int32]*Proc, len(stats))
	for pid, st := range stats {
		// Kernel threads run no agent and belong to none.
		if st.ppid == 2 || pid == 2 {
			continue
		}
		p := &Proc{Pid: pid, PPid: st.ppid, Comm: st.comm, StartTicks: st.born, Ticks: st.cpu}
		// A process born inside the window has used all its time inside it.
		if f, ok := first[pid]; measured && secs > 0 && (!ok || f.born == st.born) && st.cpu >= f.cpu {
			p.CPU = float64(st.cpu-f.cpu) / hz / secs * 100
		}
		d, ok := s.det[pid]
		if ok && (d.born != st.born || d.stack != st.stack || d.comm != st.comm || now.Sub(d.at) >= detailRefresh) {
			ok = false
		}
		if ok {
			p.Exe, p.Args, p.Env, p.Started = d.exe, slices.Clone(d.args), d.env, d.started
		} else {
			s.readDetail(pid, st, boot, now, p, &hidden)
		}
		procs[pid] = p
	}
	for pid := range s.det {
		if _, ok := stats[pid]; !ok {
			delete(s.det, pid)
		}
	}
	for pid := range s.fds {
		if _, ok := stats[pid]; !ok {
			delete(s.fds, pid)
		}
	}
	s.addDetails(procs, boot, now, &hidden)
	s.prev, s.at = stats, now
	return procs, hidden, now, nil
}

// readDetail reads what can change with an exec, and keeps it for next time
// when the process can be read and is old enough not to be mid-exec.
func (s *Sampler) readDetail(pid int32, st stat, boot, now time.Time, p *Proc, hidden *int) {
	dir := s.root + "/" + strconv.Itoa(int(pid))
	started := boot.Add(time.Duration(st.born) * time.Second / hz)
	good := true
	if exe, err := s.readlink(dir + "/exe"); err == nil {
		p.Exe = strings.TrimSuffix(exe, " (deleted)")
	} else {
		good = false
	}
	if b, err := s.read(dir + "/cmdline"); err == nil {
		p.Args = strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
	} else {
		good = false
	}
	if b, err := s.read(dir + "/environ"); err == nil {
		p.Env = envIDs(b)
	} else {
		good = false
		if errors.Is(err, fs.ErrPermission) && ours(dir) {
			*hidden = *hidden + 1
		}
	}
	p.Started = started
	delete(s.fds, pid)
	if good && now.Sub(started) >= detailYoung {
		s.det[pid] = procDetail{born: st.born, stack: st.stack, comm: st.comm, at: now,
			exe: p.Exe, args: slices.Clone(p.Args), env: p.Env, started: started}
	} else {
		delete(s.det, pid)
	}
}

// addDetails reads what costs more, only for processes that can matter: agents,
// what they started, and what runs below either.
func (s *Sampler) addDetails(procs map[int32]*Proc, boot, now time.Time, hidden *int) {
	want := wantedProcs(procs)
	for pid := range want {
		p := procs[pid]
		if !s.cmdlineChanged(p) {
			continue
		}
		// A wanted process execs without changing pid, start ticks or comm;
		// read everything again now, before ownership is decided.
		s.readDetail(pid, stat{comm: p.Comm, born: p.StartTicks, stack: s.det[pid].stack}, boot, now, p, hidden)
	}
	want = wantedProcs(procs)
	listen := s.listeners()
	for pid := range s.fds {
		if !want[pid] {
			delete(s.fds, pid)
		}
	}
	pids := make([]int32, 0, len(want))
	for pid := range want {
		pids = append(pids, pid)
	}
	slices.Sort(pids)
	for _, pid := range pids {
		p := procs[pid]
		dir := s.root + "/" + strconv.Itoa(int(p.Pid))
		if cwd, err := s.readlink(dir + "/cwd"); err == nil {
			p.Cwd = cwd
		}
		if b, err := s.read(dir + "/status"); err == nil {
			p.Private = privateBytes(b)
		}
		e, ok := s.fds[p.Pid]
		if !ok || e.born != p.StartTicks {
			e = s.readFds(dir+"/fd", p)
			e.at = now.Add(-s.fdStagger())
			s.fds[p.Pid] = e
		} else if now.Sub(e.at) >= fdReuse {
			e = s.readFds(dir+"/fd", p)
			e.at = now
			s.fds[p.Pid] = e
		}
		for _, ino := range e.sockets {
			if port, ok := listen[ino]; ok && !slices.Contains(p.Ports, port) {
				p.Ports = append(p.Ports, port)
			}
		}
		for _, r := range e.rollouts {
			st, err := os.Stat(r.path)
			if err != nil || slices.ContainsFunc(p.Threads, func(t Thread) bool { return t.ID == r.id }) {
				continue
			}
			p.Threads = append(p.Threads, Thread{ID: r.id, LastActive: st.ModTime()})
		}
	}
}

func wantedProcs(procs map[int32]*Proc) map[int32]bool {
	memo := map[int32]bool{}
	var wanted func(p *Proc, n int) bool
	wanted = func(p *Proc, n int) bool {
		if v, ok := memo[p.Pid]; ok {
			return v
		}
		v := Kind(p) != "" || p.Env.any() || hasUUID(p.Args)
		if q := procs[p.PPid]; !v && q != nil && q.StartTicks <= p.StartTicks && n < 64 {
			v = wanted(q, n+1)
		}
		memo[p.Pid] = v
		return v
	}
	out := map[int32]bool{}
	for pid, p := range procs {
		if wanted(p, 0) {
			out[pid] = true
		}
	}
	return out
}

func (s *Sampler) cmdlineChanged(p *Proc) bool {
	dir := s.root + "/" + strconv.Itoa(int(p.Pid))
	b, err := s.read(dir + "/cmdline")
	if err != nil {
		return false
	}
	args := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
	return !slices.Equal(args, p.Args)
}

// fdStagger spreads first fd reads across fdReuse, so a fast loop does not
// re-read all wanted processes in one look.
func (s *Sampler) fdStagger() time.Duration {
	d := time.Duration(s.fdSlot%fdSlots) * fdReuse / fdSlots
	s.fdSlot++
	return d
}

var (
	socketPrefix  = []byte("socket:[")
	rolloutPrefix = []byte("rollout-")
)

func (s *Sampler) readFds(dir string, p *Proc) fdEntry {
	e := fdEntry{born: p.StartTicks}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return e
	}
	defer unix.Close(fd)
	if len(s.dir) == 0 {
		s.dir = make([]byte, 8192)
	}
	codex := Kind(p) == "codex"
	for {
		n, err := unix.Getdents(fd, s.dir)
		if err == unix.EINTR {
			continue
		}
		if err != nil || n <= 0 {
			return e
		}
		for off := 0; off+19 <= n; {
			reclen := int(binary.NativeEndian.Uint16(s.dir[off+16:]))
			if reclen <= 19 || off+reclen > n {
				break
			}
			raw := s.dir[off+19 : off+reclen]
			z := bytes.IndexByte(raw, 0)
			if z < 0 {
				break
			}
			nlink, err := s.readlinkat(fd, raw[:z+1])
			off += reclen
			if err != nil {
				continue
			}
			to := s.link[:nlink]
			if ino, ok := socketInode(to); ok {
				e.sockets = append(e.sockets, ino)
				continue
			}
			if !codex {
				continue
			}
			base := to
			if i := bytes.LastIndexByte(to, '/'); i >= 0 {
				base = to[i+1:]
			}
			if !bytes.HasPrefix(base, rolloutPrefix) {
				continue
			}
			path := string(to)
			id := uuid.FindString(string(base))
			if _, err := os.Stat(path); id == "" || err != nil || slices.ContainsFunc(e.rollouts, func(r rollout) bool { return r.id == id }) {
				continue
			}
			e.rollouts = append(e.rollouts, rollout{id, path})
		}
	}
}

func (s *Sampler) readlinkat(dirfd int, name []byte) (int, error) {
	if len(s.link) == 0 {
		s.link = make([]byte, 4096)
	}
	for {
		n, _, errno := unix.Syscall6(unix.SYS_READLINKAT, uintptr(dirfd), uintptr(unsafe.Pointer(&name[0])), uintptr(unsafe.Pointer(&s.link[0])), uintptr(len(s.link)), 0, 0)
		if errno == unix.EINTR {
			continue
		}
		if errno != 0 {
			return 0, errno
		}
		return int(n), nil
	}
}

func socketInode(to []byte) (uint64, bool) {
	if !bytes.HasPrefix(to, socketPrefix) || len(to) <= len(socketPrefix) || to[len(to)-1] != ']' {
		return 0, false
	}
	return parseUint(to[len(socketPrefix) : len(to)-1])
}

// listeners maps socket inodes to listening TCP ports.
func listeners(root string, read func(string) ([]byte, error)) map[uint64]uint32 {
	out := map[uint64]uint32{}
	for _, name := range []string{"tcp", "tcp6"} {
		b, err := read(root + "/net/" + name)
		if err != nil {
			continue // no IPv6, say
		}
		for len(b) > 0 {
			line := b
			if i := bytes.IndexByte(b, '\n'); i >= 0 {
				line, b = b[:i], b[i+1:]
			} else {
				b = nil
			}
			var addr, state, inode []byte
			for n := 0; n < 10 && len(line) > 0; n++ {
				for len(line) > 0 && line[0] <= ' ' {
					line = line[1:]
				}
				j := 0
				for j < len(line) && line[j] > ' ' {
					j++
				}
				tok := line[:j]
				line = line[j:]
				switch n {
				case 1:
					addr = tok
				case 3:
					state = tok
				case 9:
					inode = tok
				}
			}
			if len(state) != 2 || state[0] != '0' || state[1] != 'A' || len(addr) == 0 || len(inode) == 0 {
				continue
			}
			i := bytes.IndexByte(addr, ':')
			if i < 0 {
				continue
			}
			port, ok := parseHex16(addr[i+1:])
			ino, ok2 := parseUint(inode)
			if ok && ok2 {
				out[ino] = port
			}
		}
	}
	return out
}

func (s *Sampler) listeners() map[uint64]uint32 {
	now := s.now()
	if s.listen != nil {
		if age := now.Sub(s.listenAt); age >= 0 && age < listenReuse {
			return s.listen
		}
	}
	s.listen, s.listenAt = listeners(s.root, s.read), now
	return s.listen
}

func parseHex16(b []byte) (uint32, bool) {
	if len(b) == 0 || len(b) > 4 {
		return 0, false
	}
	var n uint32
	for _, c := range b {
		var d uint32
		switch {
		case c >= '0' && c <= '9':
			d = uint32(c - '0')
		case c >= 'A' && c <= 'F':
			d = uint32(c - 'A' + 10)
		case c >= 'a' && c <= 'f':
			d = uint32(c - 'a' + 10)
		default:
			return 0, false
		}
		n = n<<4 | d
	}
	return n, true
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
	for len(status) > 0 {
		line := status
		if i := bytes.IndexByte(status, '\n'); i >= 0 {
			line, status = status[:i], status[i+1:]
		} else {
			status = nil
		}
		var rest []byte
		switch {
		case bytes.HasPrefix(line, []byte("RssAnon:")):
			rest = line[len("RssAnon:"):]
		case bytes.HasPrefix(line, []byte("VmSwap:")):
			rest = line[len("VmSwap:"):]
		default:
			continue
		}
		for len(rest) > 0 && (rest[0] == ' ' || rest[0] == '\t') {
			rest = rest[1:]
		}
		n, _ := parseUint(rest[:firstSpace(rest)])
		kb += n
	}
	return kb << 10
}

func firstSpace(b []byte) int {
	for i, c := range b {
		if c <= ' ' {
			return i
		}
	}
	return len(b)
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

func (s *Sampler) claudeRecords(dir string, warn func(string)) []ClaudeRecord {
	entries, _ := os.ReadDir(filepath.Join(dir, "sessions"))
	seen := make(map[string]bool, len(entries))
	var out []ClaudeRecord
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		f := filepath.Join(dir, "sessions", ent.Name())
		seen[f] = true
		st, err := os.Stat(f)
		if err != nil {
			delete(s.claude, f)
			continue
		}
		if e, ok := s.claude[f]; ok && e.matches(st) {
			out = append(out, e.rec)
			continue
		}
		var r ClaudeRecord
		if s.readJSON(f, &r, warn) {
			s.claude[f] = claudeEntry{stampOf(st), r}
			out = append(out, r)
		} else {
			delete(s.claude, f)
		}
	}
	for f := range s.claude {
		if !seen[f] {
			delete(s.claude, f)
		}
	}
	return out
}

func (s *Sampler) hubRuns(dir string, warn func(string)) []Run {
	entries, _ := os.ReadDir(dir)
	files := make([]string, 0, len(entries))
	for _, ent := range entries {
		if ent.IsDir() {
			files = append(files, filepath.Join(dir, ent.Name(), "state.json"))
		}
	}
	seen := make(map[string]bool, len(files))
	changed := false
	for _, f := range files {
		seen[f] = true
		e, was := s.hub[f]
		st, err := os.Stat(f)
		if err != nil {
			if was {
				delete(s.hub, f)
				changed = true
			}
			continue
		}
		if was && e.matches(st) {
			continue
		}
		var file struct {
			Runs map[string]Run `json:"runs"`
		}
		if !s.readJSON(f, &file, warn) {
			if was {
				delete(s.hub, f)
				changed = true
			}
			continue
		}
		runs := make([]Run, 0, len(file.Runs))
		hub := filepath.Base(filepath.Dir(f))
		for id, r := range file.Runs {
			r.ID, r.Hub = id, hub
			runs = append(runs, r)
		}
		slices.SortFunc(runs, compareRun)
		s.hub[f] = hubEntry{stampOf(st), runs}
		changed = true
	}
	for f := range s.hub {
		if !seen[f] {
			delete(s.hub, f)
			changed = true
		}
	}
	if changed || s.hubOut == nil {
		var out []Run
		for _, e := range s.hub {
			out = append(out, e.runs...)
		}
		slices.SortFunc(out, compareRun)
		s.hubOut = out
	}
	return slices.Clone(s.hubOut)
}

func compareRun(a, b Run) int {
	return cmp.Or(strings.Compare(a.Hub, b.Hub), strings.Compare(a.ID, b.ID))
}

func (s *Sampler) readJSON(path string, into any, warn func(string)) bool {
	b, err := s.read(path)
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
