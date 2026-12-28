package inquiry

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/model"
)

var t0 = time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

var (
	wtA = filepath.FromSlash("C:/src/app-wt/a")
	wtB = filepath.FromSlash("C:/src/app-wt/b")
	sid = "ab12cd34-0000-4000-8000-000000000001"
)

func grp(root int32, created int64, worktree, session string) model.Group {
	g := model.Group{
		Root: root, Command: "node server.js", Session: session, Agent: "claude", Ports: []uint32{3000},
		PrivateBytes: 64 << 20, StartedAt: t0.Add(-2 * time.Hour),
		Members: []model.Process{{ProcInfo: model.ProcInfo{Pid: root, Created: created}}},
	}
	if worktree != "" {
		g.Owner = &model.Owner{Worktree: worktree, Branch: "feat/" + filepath.Base(worktree)}
	}
	return g
}

func tmp(t *testing.T) string { return filepath.Join(t.TempDir(), "inquiries.jsonl") }

func load(t *testing.T, path string) State {
	t.Helper()
	st, warnings, err := Load(path)
	if err != nil || len(warnings) > 0 {
		t.Fatalf("load: %v %v", err, warnings)
	}
	return st
}

func open(t *testing.T, path string, g model.Group) Inquiry {
	t.Helper()
	q, created, err := Open(path, Request{Group: g, From: "cleaner"}, t0)
	if err != nil || !created {
		t.Fatalf("open: %v created=%t", err, created)
	}
	return q
}

func TestOpenRecordsAddressAndProcess(t *testing.T) {
	path := tmp(t)
	q := open(t, path, grp(40, 4000, wtA, sid))
	if len(q.ID) != 6 || strings.Trim(q.ID, "0123456789abcdef") != "" {
		t.Fatalf("id %q is not 6 hex chars", q.ID)
	}
	got := load(t, path).Inquiries
	if len(got) != 1 || got[0].Session != sid || got[0].Worktree != wtA || got[0].RootCreated != 4000 || got[0].Command != "node" || !got[0].Open() {
		t.Fatalf("folded %+v", got)
	}
}

func TestReaskReturnsSameOpenInquiry(t *testing.T) {
	path := tmp(t)
	first := open(t, path, grp(40, 4000, wtA, ""))
	again, created, err := Open(path, Request{Group: grp(40, 4000, wtA, ""), From: "other"}, t0.Add(time.Minute))
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("re-ask: %v created=%t id %s vs %s", err, created, again.ID, first.ID)
	}
	// A recycled pid is a different group and gets its own question.
	if _, created, _ := Open(path, Request{Group: grp(40, 9000, wtA, "")}, t0); !created {
		t.Fatal("same pid, new creation time reused the old inquiry")
	}
	// Once answered, asking again opens a fresh inquiry.
	if _, err := Reply(path, first.ID, model.Release, "x", "", 0, "", t0); err != nil {
		t.Fatal(err)
	}
	if q, created, _ := Open(path, Request{Group: grp(40, 4000, wtA, "")}, t0); !created || q.ID == first.ID {
		t.Fatal("answered inquiry was reused")
	}
	if n := len(load(t, path).Inquiries); n != 3 {
		t.Fatalf("%d inquiries", n)
	}
}

func TestNewestAnswerWins(t *testing.T) {
	path := tmp(t)
	q := open(t, path, grp(40, 4000, wtA, ""))
	if _, err := Reply(path, q.ID, model.Keep, "alice", "", time.Hour, "dev server", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := Reply(path, q.ID, model.Release, "alice", "", 0, "done", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	st := load(t, path)
	v, ok := st.VerdictOn(40, 4000, t0.Add(2*time.Minute))
	if !ok || v.Verdict != model.Release || v.Note != "done" {
		t.Fatalf("verdict %+v %t", v, ok)
	}
	// A later claim beats the earlier answer too.
	if _, err := Put(path, grp(40, 4000, wtA, ""), model.Keep, "bob", "", 0, "", t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	v, _ = load(t, path).VerdictOn(40, 4000, t0.Add(4*time.Minute))
	if v.Verdict != model.Keep || v.By != "bob" || !v.Until.Equal(t0.Add(3*time.Minute+DefaultKeep)) {
		t.Fatalf("after claim %+v", v)
	}
}

func TestKeepExpires(t *testing.T) {
	path := tmp(t)
	if _, err := Put(path, grp(40, 4000, wtA, ""), model.Keep, "bob", "", 30*time.Minute, "", t0); err != nil {
		t.Fatal(err)
	}
	st := load(t, path)
	if _, ok := st.VerdictOn(40, 4000, t0.Add(29*time.Minute)); !ok {
		t.Fatal("keep gone before its time")
	}
	if _, ok := st.VerdictOn(40, 4000, t0.Add(30*time.Minute)); ok {
		t.Fatal("keep outlived --for")
	}
	if _, ok := NewIndex(st, t0.Add(31*time.Minute)).ClaimOn(40, 4000); ok {
		t.Fatal("index handed the engine an expired keep")
	}
	// A release has no clock of its own; it dies with its process.
	if _, err := Put(path, grp(50, 5000, wtA, ""), model.Release, "bob", "", 0, "", t0); err != nil {
		t.Fatal(err)
	}
	if _, ok := load(t, path).VerdictOn(50, 5000, t0.Add(48*time.Hour)); !ok {
		t.Fatal("release expired")
	}
}

func TestVerdictTiedToCreationTime(t *testing.T) {
	path := tmp(t)
	if _, err := Put(path, grp(40, 4000, wtA, ""), model.Keep, "bob", "", 0, "", t0); err != nil {
		t.Fatal(err)
	}
	if _, ok := NewIndex(load(t, path), t0).ClaimOn(40, 4001); ok {
		t.Fatal("a recycled pid inherited the keep")
	}
}

func TestClaimClosesOpenInquiry(t *testing.T) {
	path := tmp(t)
	q := open(t, path, grp(40, 4000, wtA, ""))
	if _, err := Put(path, grp(40, 4000, wtA, ""), model.Release, "bob", "", 0, "", t0); err != nil {
		t.Fatal(err)
	}
	got, err := load(t, path).Find(q.ID)
	if err != nil || got.Open() || got.Answer.By != "bob" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestIndexShowsOpenInquiryWithoutVerdict(t *testing.T) {
	path := tmp(t)
	q := open(t, path, grp(40, 4000, wtA, ""))
	c, ok := NewIndex(load(t, path), t0).ClaimOn(40, 4000)
	if !ok || c.Inquiry != q.ID || c.Verdict != "" {
		t.Fatalf("%+v %t", c, ok)
	}
}

func TestGarbageLinesAreWarnings(t *testing.T) {
	path := tmp(t)
	q := open(t, path, grp(40, 4000, wtA, ""))
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{torn\n" + `{"kind":"answer","id":"` + q.ID + `","verdict":"maybe"}` + "\n" + `{"kind":"answer","id":"zzzzzz","verdict":"keep"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Reply(path, q.ID, model.Keep, "alice", "", 0, "", t0); err != nil {
		t.Fatal(err)
	}
	st, warnings, err := Load(path)
	if err != nil || len(warnings) != 3 {
		t.Fatalf("err %v warnings %v", err, warnings)
	}
	if got, _ := st.Find(q.ID); got.Open() || got.Answer.By != "alice" {
		t.Fatal("a bad line hid the good answer after it")
	}
}

func TestFindByPrefix(t *testing.T) {
	st := State{Inquiries: []Inquiry{{ID: "a1b2c3"}, {ID: "a1ff00"}, {ID: "b00000"}}}
	if q, err := st.Find("a1b"); err != nil || q.ID != "a1b2c3" {
		t.Fatalf("unique prefix: %v %v", q, err)
	}
	if q, err := st.Find("B00000"); err != nil || q.ID != "b00000" {
		t.Fatalf("exact, any case: %v %v", q, err)
	}
	if _, err := st.Find("a1"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("ambiguous: %v", err)
	}
	if _, err := st.Find("c"); err == nil {
		t.Fatal("no match")
	}
	if _, err := st.Find(""); err == nil {
		t.Fatal("empty id")
	}
}

func TestInboxAddressing(t *testing.T) {
	path := tmp(t)
	toSession := open(t, path, grp(40, 4000, wtB, sid))
	toWorktree := open(t, path, grp(50, 5000, wtA, ""))
	open(t, path, grp(60, 6000, wtA, "")) // its process is gone, so no inbox shows it
	answered := open(t, path, grp(70, 7000, wtA, ""))
	if _, err := Reply(path, answered.ID, model.Keep, "x", "", 0, "", t0); err != nil {
		t.Fatal(err)
	}
	mine, _, err := Open(path, Request{Group: grp(80, 8000, wtA, ""), FromSession: "asker-session"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	st := load(t, path)
	alive := func(pid int32, created int64) bool { return pid != 60 && created == int64(pid)*100 }
	ids := func(qs []Inquiry) []string {
		var out []string
		for _, q := range qs {
			out = append(out, q.ID)
		}
		return out
	}
	eq := func(name string, got []Inquiry, want ...Inquiry) {
		t.Helper()
		if strings.Join(ids(got), ",") != strings.Join(ids(want), ",") {
			t.Fatalf("%s: got %v want %v", name, ids(got), ids(want))
		}
	}
	eq("worktree", st.Inbox(Filter{Worktrees: []string{wtA}}, alive), toWorktree, mine)
	other := st.Inbox(Filter{Worktrees: []string{strings.ToUpper(wtA)}}, alive)
	if runtime.GOOS == "windows" {
		eq("worktree in capitals", other, toWorktree, mine)
	} else {
		eq("another folder in capitals", other)
	}
	eq("session prefix", st.Inbox(Filter{Sessions: []string{"ab12cd34"}}, alive), toSession)
	eq("other worktree only", st.Inbox(Filter{Worktrees: []string{`C:\elsewhere`}}, alive))
	eq("asker excluded", st.Inbox(Filter{Worktrees: []string{wtA}, Exclude: "asker-session"}, alive), toWorktree)
	eq("all", st.Inbox(Filter{All: true}, alive), toSession, toWorktree, mine)
}

func TestWaitAnswered(t *testing.T) {
	path := tmp(t)
	q := open(t, path, grp(40, 4000, wtA, ""))
	now := t0
	sleeps := 0
	c := Clock{Now: func() time.Time { return now }, Sleep: func(d time.Duration) {
		sleeps++
		now = now.Add(d)
		if sleeps == 3 {
			if _, err := Reply(path, q.ID, model.Keep, "alice", "", 0, "still testing", now); err != nil {
				t.Error(err)
			}
		}
	}}
	got, err := Wait(path, q.ID, time.Minute, c)
	if err != nil || got.Answer == nil || got.Answer.Verdict != model.Keep || got.Answer.Note != "still testing" || sleeps != 3 {
		t.Fatalf("%+v %v sleeps %d", got.Answer, err, sleeps)
	}
}

func TestWaitTimesOut(t *testing.T) {
	path := tmp(t)
	q := open(t, path, grp(40, 4000, wtA, ""))
	now := t0
	c := Clock{Now: func() time.Time { return now }, Sleep: func(d time.Duration) { now = now.Add(d) }}
	got, err := Wait(path, q.ID, 2500*time.Millisecond, c)
	if !errors.Is(err, ErrTimeout) || !got.Open() || !now.Equal(t0.Add(2500*time.Millisecond)) {
		t.Fatalf("err %v open %t now %v", err, got.Open(), now.Sub(t0))
	}
	if !strings.Contains(ErrTimeout.Error(), "not consent") {
		t.Fatal("timeout must say it is not consent")
	}
}

func TestAskedMessage(t *testing.T) {
	path := tmp(t)
	q, _, err := Open(path, Request{Group: grp(40, 4000, wtA, sid), From: "cleaner", Note: "freeing port 3000 for a test run"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	a := NewAsked(q, true, t0)
	for _, want := range []string{
		"inquiry " + q.ID + " from cleaner", "node (root pid 40)", "root pid 40", "ports 3000", "64 MB", "age 2h",
		wtA + " @ feat/a", "claude session ab12cd34", "freeing port 3000 for a test run",
		"hobb answer " + q.ID + " keep", "hobb answer " + q.ID + " release",
	} {
		if !strings.Contains(a.Message, want) {
			t.Errorf("message lacks %q:\n%s", want, a.Message)
		}
	}
	if strings.Contains(a.Message, "server.js") {
		t.Errorf("message shows arguments, which can hold a password:\n%s", a.Message)
	}
	if !strings.Contains(a.Deliver.Deck, "thread.send") || !strings.Contains(a.Deliver.Deck, `"to": "claude"`) ||
		!strings.Contains(a.Deliver.Dami, "team_ask") || !strings.Contains(a.Deliver.Hooks, "next turn") {
		t.Errorf("delivery %+v", a.Deliver)
	}
	if a.To.Session != sid || a.To.Worktree != wtA || a.To.Branch != "feat/a" || a.To.Agent != "claude" {
		t.Errorf("to %+v", a.To)
	}
	if HookText(nil, t0) != "" {
		t.Error("hook text for no inquiries")
	}
}

func TestOwnInquiryCannotBeAnswered(t *testing.T) {
	path := tmp(t)
	q, _, err := Open(path, Request{Group: grp(40, 4000, wtA, ""), From: "cleaner", FromSession: "asker"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Reply(path, q.ID, model.Release, "cleaner", "asker", 0, "", t0); !errors.Is(err, ErrOwnInquiry) {
		t.Fatalf("asker answered itself: %v", err)
	}
	if !load(t, path).Inquiries[0].Open() {
		t.Fatal("refused answer was recorded")
	}
	// Another session, and a person with no session, may answer.
	if _, err := Reply(path, q.ID, model.Keep, "owner", "owner-session", 0, "", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := Reply(path, q.ID, model.Release, "erioluwa", "", 0, "", t0); err != nil {
		t.Fatal(err)
	}
}

func TestVerdictCarriesGiverSession(t *testing.T) {
	path := tmp(t)
	if _, err := Put(path, grp(40, 4000, wtA, ""), model.Release, "cleaner", "s-1", 0, "", t0); err != nil {
		t.Fatal(err)
	}
	c, ok := NewIndex(load(t, path), t0).ClaimOn(40, 4000)
	if !ok || c.Session != "s-1" || c.By != "cleaner" {
		t.Fatalf("%+v %t", c, ok)
	}
}
