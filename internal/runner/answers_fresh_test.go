package runner

import (
	"slices"
	"testing"
)

// freshAnswers counts an answer written by `gosplan unblock` on the ended
// run (no id) and skips one the reconciler applied while the run was live
// (it has an id and is counted in that run as its `answer` event).
func TestFreshAnswersSkipsLiveAnswers(t *testing.T) {
	runDir := t.TempDir()
	for _, a := range []Answer{
		{Task: "1.a", Run: "r1", Answer: "ended-run answer"},
		{Task: "1.b", Run: "r1", Answer: "live answer", ID: "20261210T010000.000000000Z-1.b-0000abcd"},
		{Task: "1.c", Run: "r0", Answer: "carried from an earlier run"},
	} {
		if err := WriteAnswer(runDir, a); err != nil {
			t.Fatal(err)
		}
	}
	got, err := freshAnswers(runDir, "r1", []string{"1.a", "1.b", "1.c", "1.d"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"1.a"}) {
		t.Errorf("freshAnswers = %q, want [1.a] (1.b has an id: a live answer of r1, counted as its answer event)", got)
	}
}
