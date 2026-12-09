package reconcile

import (
	"testing"
	"time"
)

// TestBlockKind pins the prefix of each blocked_reason the reconciler
// writes to the kind an --answer-wait-kind rule names.
func TestBlockKind(t *testing.T) {
	for reason, want := range map[string]string{
		"GOSPLAN_BLOCKED: which port?":                                "question",
		"merge_gate: base of 3.a merging 2.a, 2.b (x) fails cmd:test": "merge_gate",
		"could not verify: sandbox did not start":                     "verify_error",
		"infrastructure: 3 lost/start_failed attempts":                "infrastructure",
		"merge conflict preparing worktree: a.txt":                    "merge_conflict",
		"prompt: read snapshot":                                       "prompt",
		"SAME_FAILURE: three attempts failed alike":                   "other",
		"": "other",
	} {
		if got := BlockKind(reason); got != want {
			t.Errorf("BlockKind(%q) = %q, want %q", reason, got, want)
		}
	}
	for _, k := range []string{"question", "merge_gate", "verify_error", "infrastructure", "merge_conflict", "prompt", "other"} {
		found := false
		for _, b := range BlockKinds {
			found = found || b == k
		}
		if !found {
			t.Errorf("BlockKinds lacks %q", k)
		}
	}
}

// TestAnswerWaitFor: the most specific rule wins, and an explicit zero is a
// rule like any other.
func TestAnswerWaitFor(t *testing.T) {
	n := NightConfig{
		AnswerWait: 12 * time.Hour, AnswerWaitRule: "default",
		AnswerWaitKind: map[string]time.Duration{"question": time.Hour, "merge_gate": 0},
		AnswerWaitTask: map[string]time.Duration{"2.a": 5 * time.Minute, "2.b": 0},
	}
	for _, c := range []struct {
		task, reason string
		wait         time.Duration
		rule         string
	}{
		{"2.a", "GOSPLAN_BLOCKED: x", 5 * time.Minute, "task"},
		{"2.b", "GOSPLAN_BLOCKED: x", 0, "task"},
		{"1.a", "GOSPLAN_BLOCKED: x", time.Hour, "kind:question"},
		{"1.a", "merge_gate: base of 1.a ...", 0, "kind:merge_gate"},
		{"1.a", "could not verify: x", 12 * time.Hour, "default"},
	} {
		if w, r := AnswerWaitFor(n, c.task, c.reason); w != c.wait || r != c.rule {
			t.Errorf("AnswerWaitFor(%s, %q) = %s, %q; want %s, %q", c.task, c.reason, w, r, c.wait, c.rule)
		}
	}
	n.AnswerWaitRule = "run"
	if _, r := AnswerWaitFor(n, "1.a", "x"); r != "run" {
		t.Errorf("rule = %q, want run", r)
	}
	if w, r := AnswerWaitFor(NightConfig{}, "1.a", "x"); w != 0 || r != "default" {
		t.Errorf("zero config: %s, %q; want 0, default", w, r)
	}
}
