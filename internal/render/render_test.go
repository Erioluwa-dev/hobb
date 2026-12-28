package render

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/model"
)

var now = time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)

func sample() model.Group {
	owner := &model.Owner{Worktree: `C:\src\app-wt\a`, Branch: "feat/a", Project: `C:\src\app`}
	return model.Group{
		Root:         20,
		Command:      "node\tserver.js\n--port 3000",
		StartedAt:    now.Add(-2*time.Hour - 5*time.Minute),
		Owner:        owner,
		OwnerVia:     "cwd",
		Agent:        "claude",
		Session:      "1234abcd-5678-90ef",
		State:        model.Orphaned,
		Reasons:      []string{"no live terminal, editor or agent above root: parent gone"},
		Chain:        []string{"node", "(parent gone)"},
		PrivateBytes: 300 << 20,
		Ports:        []uint32{3000, 3001},
		Members: []model.Process{
			{ProcInfo: model.ProcInfo{Pid: 20, PPid: 15, Name: "node.exe"}, Detail: model.Detail{Cmdline: "node server.js", PrivateBytes: 100 << 20}, Ports: []uint32{3000}, Owner: owner},
			{ProcInfo: model.ProcInfo{Pid: 21, PPid: 20, Name: "node.exe"}, Detail: model.Detail{Cmdline: "node worker.js", PrivateBytes: 200 << 20}, Ports: []uint32{3001}, Owner: owner},
		},
	}
}

func TestTable(t *testing.T) {
	var buf bytes.Buffer
	unattributed := model.Group{Root: 40, Command: "python x.py", State: model.Active, Ports: []uint32{}}
	inferred := sample()
	inferred.Root = 30
	inferred.SessionProven = false
	inferred.Reasons = []string{"inferred from worktree for claude session 1234abcd, still live"}
	if err := Table(&buf, []model.Group{sample(), inferred, unattributed}, now); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("want header + 3 rows, got %d:\n%s", len(lines), buf.String())
	}
	header := strings.Fields(lines[0])
	if strings.Join(header, " ") != "STATE AGE OWNER AGENT SESSION PRIVATE MB PORTS PID REASON COMMAND" {
		t.Fatalf("header %q", lines[0])
	}
	for _, want := range []string{"orphaned", " 2h ", "a @ feat/a", "claude", " 1234abcd ", "300", "3000,3001", " 20 ", "parent gone", "node server.js --port 3000"} {
		if !strings.Contains(lines[1], want) {
			t.Errorf("row 1 missing %q: %q", want, lines[1])
		}
	}
	if !strings.Contains(lines[2], "inferred from worktree") {
		t.Errorf("inferred attribution missing from row 2: %q", lines[2])
	}
	for _, want := range []string{"active", "unattributed", " - "} {
		if !strings.Contains(lines[3], want) {
			t.Errorf("row 3 missing %q: %q", want, lines[3])
		}
	}
}

func TestJSONEmptyIsArray(t *testing.T) {
	for _, in := range [][]model.Group{nil, {}} {
		var buf bytes.Buffer
		if err := JSON(&buf, in); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(buf.String()); got != "[]" {
			t.Fatalf("empty input encoded as %q, want []", got)
		}
	}
}

func TestJSONShape(t *testing.T) {
	var buf bytes.Buffer
	if err := JSON(&buf, []model.Group{sample(), {Root: 9, State: model.Active, Ports: []uint32{}}}); err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 groups, got %d", len(got))
	}
	g := got[0]
	for _, key := range []string{"root", "command", "startedAt", "owner", "ownerVia", "agent", "state", "reasons", "chain", "privateBytes", "ports", "members"} {
		if _, ok := g[key]; !ok {
			t.Errorf("group missing key %q", key)
		}
	}
	if g["startedAt"] != "2026-11-13T09:55:00Z" {
		t.Errorf("startedAt %v", g["startedAt"])
	}
	if _, err := time.Parse(time.RFC3339, g["startedAt"].(string)); err != nil {
		t.Errorf("startedAt not RFC3339: %v", err)
	}
	owner, ok := g["owner"].(map[string]any)
	if !ok || owner["worktree"] != `C:\src\app-wt\a` || owner["branch"] != "feat/a" {
		t.Errorf("owner %v", g["owner"])
	}
	members, ok := g["members"].([]any)
	if !ok || len(members) != 2 {
		t.Fatalf("members %v", g["members"])
	}
	m, ok := members[0].(map[string]any)
	if !ok {
		t.Fatalf("member %v", members[0])
	}
	for _, key := range []string{"pid", "ppid", "name", "created", "cmdline", "cwd", "privateBytes", "ports", "owner", "ownerVia"} {
		if _, ok := m[key]; !ok {
			t.Errorf("member missing key %q", key)
		}
	}
	// A group with no known start or owner keeps owner as null and drops
	// startedAt rather than printing year 1.
	if _, ok := got[1]["startedAt"]; ok {
		t.Errorf("zero startedAt should be omitted: %v", got[1]["startedAt"])
	}
	if got[0]["session"] != "1234abcd-5678-90ef" {
		t.Errorf("session %v", got[0]["session"])
	}
	if _, ok := got[1]["session"]; ok {
		t.Errorf("unknown session should be omitted: %v", got[1]["session"])
	}
	if v, ok := got[1]["owner"]; !ok || v != nil {
		t.Errorf("unattributed owner should be null, got %v", v)
	}
}

func TestJSONKeepsSessionProvenOnlyOnGroup(t *testing.T) {
	var got model.Group
	raw := `{"root":20,"session":"s","sessionProven":true,"claim":{"verdict":"keep","session":"s","sessionProven":true}}`
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := JSON(&out, []model.Group{got}); err != nil {
		t.Fatal(err)
	}
	var groups []map[string]any
	if err := json.Unmarshal(out.Bytes(), &groups); err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 {
		t.Fatalf("got %d groups", len(groups))
	}
	value := groups[0]
	if value["sessionProven"] != true {
		t.Errorf("group sessionProven = %v", value["sessionProven"])
	}
	claim, ok := value["claim"].(map[string]any)
	if !ok {
		t.Fatalf("claim = %v", value["claim"])
	}
	if _, ok := claim["sessionProven"]; ok {
		t.Errorf("claim unexpectedly has sessionProven: %v", claim)
	}
}

func TestDetail(t *testing.T) {
	var buf bytes.Buffer
	if err := Detail(&buf, sample(), now); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"state:    orphaned",
		"age:      2h (started 2026-11-13T09:55:00Z)",
		"reason:   no live terminal",
		`owner:    C:\src\app-wt\a @ feat/a (via cwd)`,
		`project:  C:\src\app`,
		"agent:    claude",
		"session:  1234abcd-5678-90ef",
		"private:  300 MB",
		"ports:    3000,3001",
		"chain:    node <- (parent gone)",
		"command:  node server.js --port 3000",
		"PID  PPID  NAME",
		"21   20    node.exe  200",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("detail missing %q:\n%s", want, out)
		}
	}
}

func TestAge(t *testing.T) {
	cases := map[time.Duration]string{
		-time.Second:                   "0s",
		45 * time.Second:               "45s",
		3*time.Minute + 59*time.Second: "3m",
		2 * time.Hour:                  "2h",
		4*24*time.Hour + time.Hour:     "4d",
	}
	for d, want := range cases {
		if got := Age(d); got != want {
			t.Errorf("Age(%v) = %q, want %q", d, got, want)
		}
	}
	if got := GroupAge(model.Group{}, now); got != "-" {
		t.Errorf("unknown age %q", got)
	}
}

func TestDetachedAndMergedShown(t *testing.T) {
	g := sample()
	g.State, g.Merged = model.Detached, true
	var table, detail, js bytes.Buffer
	if err := Table(&table, []model.Group{g}, now); err != nil {
		t.Fatal(err)
	}
	if err := Detail(&detail, g, now); err != nil {
		t.Fatal(err)
	}
	if err := JSON(&js, []model.Group{g}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(table.String(), "detached") {
		t.Errorf("table lacks state:\n%s", table.String())
	}
	if !strings.Contains(detail.String(), "state:    detached") || !strings.Contains(detail.String(), "merged:   true") {
		t.Errorf("detail lacks state or merged:\n%s", detail.String())
	}
	var got []map[string]any
	if err := json.Unmarshal(js.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got[0]["state"] != "detached" || got[0]["merged"] != true {
		t.Errorf("json state %v merged %v", got[0]["state"], got[0]["merged"])
	}
}
