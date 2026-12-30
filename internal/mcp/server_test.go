package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/disk"
	"github.com/Erioluwa-dev/hobb/internal/engine"
	"github.com/Erioluwa-dev/hobb/internal/inquiry"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/model"
)

type fakeProc struct {
	info   model.ProcInfo
	detail model.Detail
	ports  []uint32
}

type fakeSnap struct {
	mu    sync.Mutex
	procs []fakeProc
	self  int32
}

// frozen is one snapshot, so a test can change the table between calls
// without a tool seeing half of the change.
type frozen struct {
	procs []fakeProc
	self  int32
}

func (f frozen) Processes() []model.ProcInfo {
	out := make([]model.ProcInfo, len(f.procs))
	for i, p := range f.procs {
		out[i] = p.info
	}
	return out
}

func (f frozen) Detail(pid int32) model.Detail {
	for _, p := range f.procs {
		if p.info.Pid == pid {
			return p.detail
		}
	}
	return model.Detail{}
}

func (f frozen) Ports() map[int32][]uint32 {
	out := map[int32][]uint32{}
	for _, p := range f.procs {
		if len(p.ports) > 0 {
			out[p.info.Pid] = p.ports
		}
	}
	return out
}

func (f frozen) Self() int32 { return f.self }

func (f *fakeSnap) take() (engine.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return frozen{procs: append([]fakeProc(nil), f.procs...), self: f.self}, nil
}

func (f *fakeSnap) list() ([]model.ProcInfo, error) {
	s, _ := f.take()
	return s.Processes(), nil
}

func (f *fakeSnap) setCreated(pid int32, created int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.procs {
		if f.procs[i].info.Pid == pid {
			f.procs[i].info.Created = created
		}
	}
}

type fakeGit struct{ owners []model.Owner }

func (g fakeGit) Owner(path string) (*model.Owner, error) {
	for i, o := range g.owners {
		p, w := strings.ToLower(path), strings.ToLower(o.Worktree)
		if p == w || strings.HasPrefix(p, w+`\`) {
			return &g.owners[i], nil
		}
	}
	return nil, nil
}

func (fakeGit) Merged(model.Owner) (bool, string, error) { return false, "main", nil }

type fakeKiller struct {
	mu     sync.Mutex
	killed []int32
}

func (k *fakeKiller) Kill(pid int32, _ int64) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.killed = append(k.killed, pid)
	return nil
}

func (k *fakeKiller) count() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.killed)
}

type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	onSleep func()
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	hook := c.onSleep
	c.mu.Unlock()
	if hook != nil {
		hook()
	}
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

const (
	wtA      = `C:\repo\wt-a`
	devPid   = 200
	childPid = 201
)

type harness struct {
	t      *testing.T
	in     *io.PipeWriter
	lines  chan string
	done   chan error
	snap   *fakeSnap
	killer *fakeKiller
	clock  *fakeClock
	cwd    string
	nextID int
	home   string
}

// newHarness serves one orphaned dev group (a node server and its child in
// wt-a, launcher gone, an hour old) to a server whose cwd is outside any
// worktree, so nothing is blocked by the own-worktree rule unless a test
// moves the cwd.
func newHarness(t *testing.T, opts ...func(*Deps)) *harness {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOBB_HOME", home)
	t.Setenv("HOBB_LOG", "")
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	started := now.Add(-time.Hour).UnixMilli()
	snap := &fakeSnap{self: 900, procs: []fakeProc{
		{info: model.ProcInfo{Pid: 900, PPid: 0, Name: "hobb.exe", Created: started}, detail: model.Detail{Cwd: `C:\elsewhere`}},
		{info: model.ProcInfo{Pid: devPid, PPid: 150, Name: "node.exe", Created: started}, detail: model.Detail{Cwd: wtA, Cmdline: "node server.js", PrivateBytes: 50 << 20}, ports: []uint32{3000}},
		{info: model.ProcInfo{Pid: childPid, PPid: devPid, Name: "node.exe", Created: started + 10}, detail: model.Detail{Cwd: wtA, Cmdline: "node worker.js", PrivateBytes: 10 << 20}},
	}}
	h := &harness{t: t, lines: make(chan string, 64), done: make(chan error, 1), snap: snap, killer: &fakeKiller{}, clock: &fakeClock{now: now}, cwd: `C:\elsewhere`, home: home}
	git := fakeGit{owners: []model.Owner{{Worktree: wtA, Branch: "feat-a", Project: `C:\repo`}}}
	deps := Deps{
		Snapshot: snap.take,
		Git:      git,
		Killer:   h.killer,
		List:     snap.list,
		Now:      h.clock.Now,
		Sleep:    h.clock.Sleep,
		Getwd:    func() (string, error) { return h.cwd, nil },
		Du: func(paths []string, _ func(string)) (disk.Report, error) {
			return disk.Report{Projects: []disk.ProjectUsage{{}}}, nil
		},
		Warn: func(w string) { t.Logf("warn: %s", w) },
	}
	for _, opt := range opts {
		opt(&deps)
	}
	srv := New(deps)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() {
		err := srv.Serve(inR, outW)
		outW.Close()
		h.done <- err
	}()
	go func() {
		sc := bufio.NewScanner(outR)
		sc.Buffer(nil, 1<<24)
		for sc.Scan() {
			h.lines <- sc.Text()
		}
		close(h.lines)
	}()
	h.in = inW
	t.Cleanup(func() {
		inW.Close()
		select {
		case err := <-h.done:
			if err != nil {
				t.Errorf("Serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Serve did not return after stdin closed")
		}
	})
	return h
}

func (h *harness) send(line string) {
	h.t.Helper()
	if _, err := io.WriteString(h.in, line+"\n"); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) recv() map[string]any {
	h.t.Helper()
	select {
	case line, open := <-h.lines:
		if !open {
			h.t.Fatal("server closed stdout")
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			h.t.Fatalf("reply is not JSON: %q", line)
		}
		if m["jsonrpc"] != "2.0" {
			h.t.Fatalf("reply without jsonrpc 2.0: %q", line)
		}
		return m
	case <-time.After(5 * time.Second):
		h.t.Fatal("no reply")
	}
	return nil
}

// noReply proves nothing was written, by sending a ping and seeing its reply
// arrive first.
func (h *harness) noReply() {
	h.t.Helper()
	h.send(`{"jsonrpc":"2.0","id":"probe","method":"ping"}`)
	if m := h.recv(); m["id"] != "probe" {
		h.t.Fatalf("unexpected reply before probe: %v", m)
	}
}

func (h *harness) request(method string, params any) map[string]any {
	h.t.Helper()
	h.nextID++
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": h.nextID, "method": method, "params": params})
	if err != nil {
		h.t.Fatal(err)
	}
	h.send(string(b))
	m := h.recv()
	if m["id"] != float64(h.nextID) {
		h.t.Fatalf("reply id %v, want %d", m["id"], h.nextID)
	}
	return m
}

type callResult struct {
	isError bool
	texts   []string
}

func (h *harness) call(name string, args any) callResult {
	h.t.Helper()
	m := h.request("tools/call", map[string]any{"name": name, "arguments": args})
	if m["error"] != nil {
		h.t.Fatalf("%s: protocol error %v", name, m["error"])
	}
	res := m["result"].(map[string]any)
	var out callResult
	out.isError, _ = res["isError"].(bool)
	for _, c := range res["content"].([]any) {
		block := c.(map[string]any)
		if block["type"] != "text" {
			h.t.Fatalf("content type %v", block["type"])
		}
		out.texts = append(out.texts, block["text"].(string))
	}
	return out
}

// data parses the JSON block: the only block on success, the last on a
// failure that carries data.
func (r callResult) data(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(r.texts[len(r.texts)-1]), v); err != nil {
		t.Fatalf("result is not JSON: %v\n%s", err, r.texts[len(r.texts)-1])
	}
}

func (h *harness) mustOK(name string, args any) callResult {
	h.t.Helper()
	r := h.call(name, args)
	if r.isError {
		h.t.Fatalf("%s failed: %v", name, r.texts)
	}
	return r
}

func (h *harness) mustFail(name string, args any, want string) callResult {
	h.t.Helper()
	r := h.call(name, args)
	if !r.isError {
		h.t.Fatalf("%s succeeded, want failure %q: %v", name, want, r.texts)
	}
	if !strings.Contains(r.texts[0], want) {
		h.t.Fatalf("%s: message %q does not mention %q", name, r.texts[0], want)
	}
	return r
}

func TestInitializeNegotiatesVersion(t *testing.T) {
	h := newHarness(t)
	for asked, want := range map[string]string{"2025-06-18": "2025-06-18", "2024-11-05": "2024-11-05", "1999-01-01": Versions[0], "": Versions[0]} {
		m := h.request("initialize", map[string]any{"protocolVersion": asked, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}})
		res := m["result"].(map[string]any)
		if res["protocolVersion"] != want {
			t.Errorf("asked %q: got %v, want %s", asked, res["protocolVersion"], want)
		}
		caps := res["capabilities"].(map[string]any)
		if _, ok := caps["tools"]; !ok || len(caps) != 1 {
			t.Errorf("capabilities %v, want tools only", caps)
		}
		if info := res["serverInfo"].(map[string]any); info["name"] != "hobb" || info["version"] == "" {
			t.Errorf("serverInfo %v", info)
		}
	}
	h.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	h.noReply()
}

func TestProtocolErrors(t *testing.T) {
	h := newHarness(t)
	h.send(`{"jsonrpc":"2.0","id":1,"method":`)
	if m := h.recv(); m["id"] != nil || code(m) != codeParse {
		t.Fatalf("malformed JSON: %v", m)
	}
	h.send(`[1,2]`)
	if m := h.recv(); code(m) != codeInvalidRequest {
		t.Fatalf("batch: %v", m)
	}
	if m := h.request("resources/list", nil); code(m) != codeMethodNotFound {
		t.Fatalf("unknown method: %v", m)
	}
	if m := h.request("tools/call", map[string]any{"arguments": map[string]any{}}); code(m) != codeInvalidParams {
		t.Fatalf("tools/call without a name: %v", m)
	}
	h.send(`{"jsonrpc":"2.0","method":"no/such/notification"}`)
	h.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
	h.noReply()
	if m := h.request("ping", nil); m["error"] != nil || m["result"] == nil {
		t.Fatalf("ping: %v", m)
	}
}

func code(m map[string]any) int {
	e, ok := m["error"].(map[string]any)
	if !ok {
		return 0
	}
	return int(e["code"].(float64))
}

func TestToolsListSchemas(t *testing.T) {
	h := newHarness(t)
	tools := h.request("tools/list", nil)["result"].(map[string]any)["tools"].([]any)
	want := []string{"ps", "port", "du", "agents", "advise", "budget", "health", "sessions", "ask", "answer", "inbox", "claim", "kill_plan", "kill_confirm"}
	if len(tools) != len(want) {
		t.Fatalf("%d tools, want %d", len(tools), len(want))
	}
	for i, raw := range tools {
		tl := raw.(map[string]any)
		if tl["name"] != want[i] {
			t.Errorf("tool %d is %v, want %s", i, tl["name"], want[i])
		}
		if d, _ := tl["description"].(string); len(d) < 40 {
			t.Errorf("%v: description too thin: %q", tl["name"], d)
		}
		schema, ok := tl["inputSchema"].(map[string]any)
		if !ok || schema["type"] != "object" {
			t.Errorf("%v: inputSchema %v is not an object schema", tl["name"], tl["inputSchema"])
			continue
		}
		props, _ := schema["properties"].(map[string]any)
		req, _ := schema["required"].([]any)
		for _, r := range req {
			if _, ok := props[r.(string)]; !ok {
				t.Errorf("%v: required %v is not a property", tl["name"], r)
			}
		}
	}
}

func TestReadToolsHappyPath(t *testing.T) {
	h := newHarness(t)
	var groups []model.Group
	h.mustOK("ps", map[string]any{}).data(t, &groups)
	if len(groups) != 1 || groups[0].Root != devPid || groups[0].State != model.Orphaned || len(groups[0].Members) != 2 {
		t.Fatalf("ps: %+v", groups)
	}
	var g model.Group
	h.mustOK("port", map[string]any{"port": 3000}).data(t, &g)
	if g.Root != devPid {
		t.Fatalf("port: %+v", g)
	}
	h.mustFail("port", map[string]any{"port": 3001}, "nothing is listening on 3001")
	var rep disk.Report
	h.mustOK("du", map[string]any{"paths": []string{`C:\repo`}}).data(t, &rep)
	if len(rep.Projects) != 1 {
		t.Fatalf("du: %+v", rep)
	}
	var sessions []map[string]any
	h.mustOK("sessions", nil).data(t, &sessions)
	if len(sessions) != 0 {
		t.Fatalf("sessions: %v", sessions)
	}
	// The same list as `hobb health --json`, not what health keeps for itself.
	var readings []map[string]any
	h.mustOK("health", nil).data(t, &readings)
	for _, r := range readings {
		if r["key"] == nil || r["text"] == nil {
			t.Fatalf("health: %v", r)
		}
	}
}

func TestBadArgumentsAndUnknownTool(t *testing.T) {
	h := newHarness(t)
	h.mustFail("no_such_tool", map[string]any{}, "unknown tool")
	h.mustFail("ps", map[string]any{"al": true}, "bad arguments")
	h.mustFail("port", map[string]any{"port": "3000"}, "bad arguments")
	h.mustFail("port", map[string]any{}, "port must be")
	h.mustFail("ask", map[string]any{"pid": 1, "port": 2}, "not both")
	h.mustFail("claim", map[string]any{"pid": devPid, "for": "soon"}, "Go duration")
	h.mustFail("answer", map[string]any{"id": "x", "verdict": "maybe"}, "keep or release")
	h.mustFail("kill_plan", map[string]any{"pid": devPid, "orphaned": true}, "exactly one target")
	h.mustFail("kill_plan", map[string]any{}, "exactly one target")
}

type askOut struct {
	Status   string `json:"status"`
	Advice   string `json:"advice"`
	TimedOut bool   `json:"timedOut"`
	Inquiry  struct {
		ID string `json:"id"`
	} `json:"inquiry"`
	Answer *struct {
		Verdict string `json:"verdict"`
	} `json:"answer"`
}

func TestAskInboxAnswerClaim(t *testing.T) {
	h := newHarness(t)
	var a askOut
	h.mustOK("ask", map[string]any{"pid": devPid, "note": "want to free RAM"}).data(t, &a)
	if a.Status != "open" || a.Inquiry.ID == "" || !strings.Contains(a.Advice, "not consent") {
		t.Fatalf("ask: %+v", a)
	}
	var inbox []inquiry.Inquiry
	h.mustOK("inbox", map[string]any{"worktree": wtA}).data(t, &inbox)
	if len(inbox) != 1 || inbox[0].ID != a.Inquiry.ID {
		t.Fatalf("inbox: %+v", inbox)
	}
	h.mustFail("inbox", map[string]any{}, "not in a git worktree")

	var q inquiry.Inquiry
	h.mustOK("answer", map[string]any{"id": a.Inquiry.ID, "verdict": "keep", "by": "agent-b", "for": "1h"}).data(t, &q)
	if q.Answer == nil || q.Answer.Verdict != model.Keep {
		t.Fatalf("answer: %+v", q)
	}
	h.mustOK("inbox", map[string]any{"worktree": wtA}).data(t, &inbox)
	if len(inbox) != 0 {
		t.Fatalf("answered inquiry still in inbox: %+v", inbox)
	}

	var c claimReply
	h.mustOK("claim", map[string]any{"port": 3000, "by": "agent-b"}).data(t, &c)
	if c.Root != devPid || c.Claim.Verdict != model.Keep {
		t.Fatalf("claim: %+v", c)
	}
}

func TestAskWaitIsBoundedAndNotConsent(t *testing.T) {
	h := newHarness(t)
	start := h.clock.Now()
	var a askOut
	h.mustOK("ask", map[string]any{"pid": devPid, "wait_seconds": 50}).data(t, &a)
	if a.Status != "open" || !a.TimedOut || !strings.Contains(a.Advice, "not consent") {
		t.Fatalf("unanswered wait: %+v", a)
	}
	if waited := h.clock.Now().Sub(start); waited != MaxAskWait {
		t.Fatalf("waited %s, want %s", waited, MaxAskWait)
	}
	start = h.clock.Now()
	h.mustOK("ask", map[string]any{"pid": devPid, "wait_seconds": 3600})
	if waited := h.clock.Now().Sub(start); waited != MaxAskWait {
		t.Fatalf("an hour's wait waited %s, want the %s cap", waited, MaxAskWait)
	}
}

func TestAskWaitSeesAnswer(t *testing.T) {
	h := newHarness(t)
	path := filepath.Join(h.home, "inquiries.jsonl")
	var once sync.Once
	h.clock.onSleep = func() {
		once.Do(func() {
			st, _, err := inquiry.Load(path)
			if err != nil || len(st.Inquiries) != 1 {
				t.Errorf("load during wait: %v %d", err, len(st.Inquiries))
				return
			}
			for _, q := range st.Inquiries {
				if _, err := inquiry.Reply(path, q.ID, model.Release, "agent-b", "other-session", 0, "", h.clock.Now()); err != nil {
					t.Error(err)
				}
			}
		})
	}
	var a askOut
	h.mustOK("ask", map[string]any{"pid": devPid, "wait_seconds": 10}).data(t, &a)
	if a.Status != "answered" || a.Answer == nil || a.Answer.Verdict != "release" {
		t.Fatalf("answered wait: %+v", a)
	}
}

type planOut struct {
	Token     string `json:"token"`
	Refused   string `json:"refused"`
	Killable  int    `json:"killableGroups"`
	Processes int    `json:"processes"`
	Items     []struct {
		Root     int32  `json:"root"`
		Killable bool   `json:"killable"`
		Blocked  string `json:"blocked"`
	} `json:"items"`
	Text string `json:"text"`
}

func (h *harness) plan(args map[string]any) planOut {
	h.t.Helper()
	var p planOut
	h.mustOK("kill_plan", args).data(h.t, &p)
	if !strings.HasPrefix(p.Token, "kp_") || p.Killable == 0 {
		h.t.Fatalf("plan without a token: %+v", p)
	}
	return p
}

func TestKillPlanAndConfirmKillsAndLogs(t *testing.T) {
	h := newHarness(t)
	p := h.plan(map[string]any{"pid": childPid})
	if p.Processes != 2 || !strings.Contains(p.Text, "total: 1 groups to kill") {
		t.Fatalf("plan: %+v", p)
	}
	if h.killer.count() != 0 {
		t.Fatal("kill_plan killed something")
	}
	var c confirmView
	h.mustOK("kill_confirm", map[string]any{"token": p.Token}).data(t, &c)
	if c.KilledProcs != 2 || len(h.killer.killed) != 2 || h.killer.killed[0] != childPid || h.killer.killed[1] != devPid {
		t.Fatalf("confirm: %+v, killed %v", c, h.killer.killed)
	}
	entries, bad, err := kill.ReadLog(filepath.Join(h.home, "kills.jsonl"))
	if err != nil || len(bad) != 0 || len(entries) != 1 || entries[0].Root != devPid || len(entries[0].Killed) != 2 {
		t.Fatalf("log: %+v %v %v", entries, bad, err)
	}
	if !c.Groups[0].Logged {
		t.Fatal("confirm says the kill was not logged")
	}

	h.mustFail("kill_confirm", map[string]any{"token": p.Token}, "already used")
	if h.killer.count() != 2 {
		t.Fatal("a reused token killed again")
	}
}

func TestKillConfirmWithoutPlan(t *testing.T) {
	h := newHarness(t)
	h.mustFail("kill_confirm", map[string]any{"token": "kp_made_up"}, "call kill_plan first")
	h.mustFail("kill_confirm", map[string]any{}, "call kill_plan first")
	if h.killer.count() != 0 {
		t.Fatal("killed without a plan")
	}
}

func TestKillTokenExpires(t *testing.T) {
	h := newHarness(t)
	p := h.plan(map[string]any{"port": 3000})
	h.clock.advance(TokenTTL)
	h.mustFail("kill_confirm", map[string]any{"token": p.Token}, "expired")
	h.mustFail("kill_confirm", map[string]any{"token": p.Token}, "already used")
	if h.killer.count() != 0 {
		t.Fatal("an expired token killed")
	}
}

func TestKillConfirmRefusesChangedProcessSet(t *testing.T) {
	h := newHarness(t)
	p := h.plan(map[string]any{"pid": devPid})
	// The child's pid now belongs to a different process: same pids, not
	// the same processes.
	h.snap.setCreated(childPid, h.clock.Now().Add(-30*time.Minute).UnixMilli())
	r := h.mustFail("kill_confirm", map[string]any{"token": p.Token}, "changed since kill_plan")
	var fresh planOut
	r.data(t, &fresh)
	if fresh.Token != "" || len(fresh.Items) != 1 {
		t.Fatalf("new plan in the refusal: %+v", fresh)
	}
	if h.killer.count() != 0 {
		t.Fatal("killed after the process set changed")
	}
}

func TestNoTokenForBlockedKeptOrRefusedPlans(t *testing.T) {
	t.Run("own worktree is blocked", func(t *testing.T) {
		h := newHarness(t)
		h.cwd = wtA + `\src`
		r := h.mustFail("kill_plan", map[string]any{"pid": devPid}, "every targeted group is blocked")
		var p planOut
		r.data(t, &p)
		if p.Token != "" || p.Items[0].Killable || !strings.Contains(p.Items[0].Blocked, "worktree hobb is running in") {
			t.Fatalf("plan: %+v", p)
		}
	})
	t.Run("bulk without older_than is refused", func(t *testing.T) {
		h := newHarness(t)
		r := h.mustFail("kill_plan", map[string]any{"orphaned": true}, "refused")
		var p planOut
		r.data(t, &p)
		if p.Token != "" || !strings.Contains(p.Refused, "older-than") {
			t.Fatalf("plan: %+v", p)
		}
		p = h.plan(map[string]any{"orphaned": true, "older_than": "10m"})
		if p.Killable != 1 {
			t.Fatalf("bulk with older_than: %+v", p)
		}
	})
	t.Run("kept group refuses a kill by pid and is blocked in bulk", func(t *testing.T) {
		h := newHarness(t)
		h.mustOK("claim", map[string]any{"pid": devPid, "by": "agent-b"})
		r := h.mustFail("kill_plan", map[string]any{"pid": devPid}, "refused")
		var p planOut
		r.data(t, &p)
		if p.Token != "" || !strings.Contains(p.Refused, "kept by agent-b") {
			t.Fatalf("pid plan: %+v", p)
		}
		h.mustFail("kill_plan", map[string]any{"orphaned": true, "older_than": "10m"}, "every targeted group is blocked")
	})
	t.Run("nothing matches", func(t *testing.T) {
		h := newHarness(t)
		h.mustFail("kill_plan", map[string]any{"pid": 4242}, "nothing to kill")
	})
	t.Run("released by another session waives the age rule", func(t *testing.T) {
		h := newHarness(t)
		var a askOut
		h.mustOK("ask", map[string]any{"pid": devPid}).data(t, &a)
		if _, err := inquiry.Reply(filepath.Join(h.home, "inquiries.jsonl"), a.Inquiry.ID, model.Release, "agent-b", "other-session", 0, "", h.clock.Now()); err != nil {
			t.Fatal(err)
		}
		h.plan(map[string]any{"orphaned": true})
	})
}

func TestConcurrentConfirmsKillOnce(t *testing.T) {
	h := newHarness(t)
	p := h.plan(map[string]any{"pid": devPid})
	for i := range 2 {
		h.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":"c%d","method":"tools/call","params":{"name":"kill_confirm","arguments":{"token":%q}}}`, i, p.Token))
	}
	errs := 0
	for range 2 {
		if res := h.recv()["result"].(map[string]any); res["isError"] == true {
			errs++
		}
	}
	if errs != 1 || h.killer.count() != 2 {
		t.Fatalf("%d failures, %d kills; want 1 failure and one group (2 kills)", errs, h.killer.count())
	}
}

func TestMain(m *testing.M) {
	// The server reads USERNAME for the default asker; pin it so results do
	// not depend on who runs the tests.
	os.Setenv("USERNAME", "tester")
	os.Exit(m.Run())
}

// A client that never loads the plugin's skill has only this to go by.
func TestInstructionsSayWhatIsAutomaticAndWhatToCall(t *testing.T) {
	h := newHarness(t)
	m := h.request("initialize", map[string]any{"protocolVersion": Versions[0], "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}})
	res, _ := m["result"].(map[string]any)
	got, _ := res["instructions"].(string)
	for _, want := range []string{"by itself", "do not repeat", "exit 75", "budget", "hobb run", "advise", "port", "ask", "claim", "hobb reclaim"} {
		if !strings.Contains(got, want) {
			t.Errorf("instructions do not say %q: %s", want, got)
		}
	}
}
