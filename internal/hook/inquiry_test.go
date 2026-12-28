package hook

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/inquiry"
	"github.com/Erioluwa-dev/hobb/internal/model"
)

func serverGroup(pid int32, created int64, wt, session string) model.Group {
	return model.Group{
		Root: pid, Command: "node server.js", Session: session, Ports: []uint32{3000},
		Owner:   &model.Owner{Worktree: wt, Branch: "feat/" + filepath.Base(wt)},
		Members: []model.Process{{ProcInfo: model.ProcInfo{Pid: pid, Created: created}}},
	}
}

// tellHarness has a live server (pid 40) in worktree A and one (pid 50) in
// worktree B, and an inquiry file to put questions in.
func tellHarness(t *testing.T) (*harness, string) {
	h := newHarness(t)
	h.snap.add(40, 0, 1500, "node.exe", wtA, "node server.js")
	h.snap.add(50, 0, 1600, "node.exe", wtB, "node server.js")
	return h, filepath.Join(t.TempDir(), "inquiries.jsonl")
}

func ask(t *testing.T, path string, g model.Group, fromSession string) inquiry.Inquiry {
	t.Helper()
	q, _, err := inquiry.Open(path, inquiry.Request{Group: g, From: "cleaner", FromSession: fromSession}, time.UnixMilli(markMs))
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func hookOut(t *testing.T, h *harness, inqPath, event, session, cwd string) string {
	t.Helper()
	var out bytes.Buffer
	d := h.deps()
	d.InquiryPath, d.Out = inqPath, &out
	in := `{"session_id":"` + session + `","cwd":"` + strings.ReplaceAll(cwd, `\`, `\\`) + `","hook_event_name":"` + event + `","prompt":"hi"}`
	if err := Handle(strings.NewReader(in), d); err != nil {
		t.Fatalf("%s: %v", event, err)
	}
	return out.String()
}

func TestPromptAndStartPrintOpenInquiries(t *testing.T) {
	for _, event := range []string{"SessionStart", "UserPromptSubmit"} {
		t.Run(event, func(t *testing.T) {
			h, path := tellHarness(t)
			byWorktree := ask(t, path, serverGroup(40, 1500, wtA, ""), "")
			bySession := ask(t, path, serverGroup(50, 1600, wtB, sid), "")
			out := hookOut(t, h, path, event, sid, wtA)
			for _, want := range []string{
				"2 open inquiry(ies)",
				"hobb answer " + byWorktree.ID + " keep", "hobb answer " + byWorktree.ID + " release",
				"hobb answer " + bySession.ID + " keep",
			} {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q in:\n%s", want, out)
				}
			}
		})
	}
}

func TestTellSilentWhenNothingForThisAgent(t *testing.T) {
	h, path := tellHarness(t)
	if out := hookOut(t, h, path, "UserPromptSubmit", sid, wtA); out != "" {
		t.Fatalf("no file: %q", out)
	}
	// Addressed elsewhere, answered, process gone, or asked by this very
	// session: none of them is this agent's to answer.
	ask(t, path, serverGroup(50, 1600, wtB, "someone-else"), "")
	answered := ask(t, path, serverGroup(40, 1500, wtA, ""), "")
	if _, err := inquiry.Reply(path, answered.ID, model.Keep, "x", "", 0, "", time.UnixMilli(markMs)); err != nil {
		t.Fatal(err)
	}
	ask(t, path, serverGroup(41, 1400, wtA, ""), "")
	if out := hookOut(t, h, path, "UserPromptSubmit", sid, wtA); out != "" {
		t.Fatalf("elsewhere, answered or gone: %q", out)
	}
	h2, path2 := tellHarness(t)
	ask(t, path2, serverGroup(40, 1500, wtA, ""), sid)
	for _, event := range []string{"SessionStart", "UserPromptSubmit"} {
		if out := hookOut(t, h2, path2, event, sid, wtA); out != "" {
			t.Fatalf("%s showed the asker its own question: %q", event, out)
		}
	}
}

func TestOtherEventsNeverPrint(t *testing.T) {
	h, path := tellHarness(t)
	ask(t, path, serverGroup(40, 1500, wtA, ""), "")
	if out := hookOut(t, h, path, "PreToolUse", sid, wtA); out != "" {
		t.Fatalf("PreToolUse printed %q", out)
	}
}
