package report

import (
	"strings"
	"testing"
)

// A blocked task of a running run is answered in place (no --continue); of
// a halted run the line is as before.
func TestWhyAnswerLineLive(t *testing.T) {
	mk := func(status string) string {
		r := Report{Run: "r1", Project: "/p", Status: status, Tasks: []Task{{ID: "1.a", Status: "blocked", BlockedReason: "GOSPLAN_BLOCKED: q"}}}
		return Why(r, t.TempDir(), nil)
	}
	live := mk("running")
	const want = `  answer it: gosplan unblock --project /p --run r1 --task 1.a --answer "..."`
	if !strings.Contains(live, want+"\n") || strings.Contains(live, "then --continue") {
		t.Errorf("running:\n%s", live)
	}
	if halted := mk("halted"); !strings.Contains(halted, want+"  (then --continue)\n") {
		t.Errorf("halted:\n%s", halted)
	}
}
