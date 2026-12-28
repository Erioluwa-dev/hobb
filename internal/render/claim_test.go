package render

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Erioluwa-dev/hobb/internal/model"
)

func TestClaimInTableDetailAndJSON(t *testing.T) {
	g := sample()
	g.Claim = &model.Claim{Verdict: model.Keep, By: "alice", Until: now.Add(4 * 3600e9), Note: "e2e", Inquiry: "a1b2c3"}
	var table, detail, js bytes.Buffer
	if err := Table(&table, []model.Group{g}, now); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(table.String(), "orphaned+keep?") {
		t.Errorf("table marker missing:\n%s", table.String())
	}
	if err := Detail(&detail, g, now); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"kept by alice until", "(e2e)", "a1b2c3 open, answer with: hobb answer a1b2c3 keep|release"} {
		if !strings.Contains(detail.String(), want) {
			t.Errorf("detail lacks %q:\n%s", want, detail.String())
		}
	}
	if err := JSON(&js, []model.Group{g}); err != nil {
		t.Fatal(err)
	}
	var back []model.Group
	if err := json.Unmarshal(js.Bytes(), &back); err != nil || back[0].Claim == nil || back[0].Claim.By != "alice" || back[0].Claim.Inquiry != "a1b2c3" {
		t.Fatalf("json claim %+v %v", back, err)
	}
	g.Claim = &model.Claim{Verdict: model.Release, By: "bob"}
	if got := claimMark(g.Claim); got != "+rel" {
		t.Errorf("release marker %q", got)
	}
}
