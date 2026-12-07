package main

import (
	"strings"
	"testing"
)

func TestCheckAnswer(t *testing.T) {
	g := AnswerGates{
		Files:           map[string]bool{"conformance/x_test.go": true, "tests/test_a.py": true, "tests/test_b.py": true, "src/app.py": true, "src/other.py": true},
		Locked:          []string{"nightrunner.toml", "CLAUDE.md", "conformance/**"},
		Protected:       []string{"**/*_test.go", "tests/**", "**/testdata/**"},
		Scope:           []string{"src/app.py", "tests/**"},
		SupersedesTests: []string{"tests/test_a.py"},
	}
	answer := "Edit conformance/x_test.go to drop the 3s timeout, update tests/test_a.py and tests/test_b.py, " +
		"add tests/test_new.py, change src/app.py (not src/other.py). See e.g. v1.2 and ./CLAUDE.md."
	got := CheckAnswer(answer, g)
	want := map[string]string{
		"CLAUDE.md":             "locked",
		"conformance/x_test.go": "locked",
		"tests/test_b.py":       "not in this task's supersedes_tests",
		"tests/test_new.py":     "needs allow_new_protected",
		"src/other.py":          "outside the task's scope",
	}
	if len(got) != len(want) {
		t.Fatalf("problems = %v, want %d", got, len(want))
	}
	for _, p := range got {
		if w, ok := want[p.Path]; !ok || !strings.Contains(p.Why, w) {
			t.Errorf("%s: %q, want containing %q", p.Path, p.Why, w)
		}
	}
	// An answer naming only what the task may change passes.
	if got := CheckAnswer("Rewrite tests/test_a.py and src/app.py.", g); len(got) != 0 {
		t.Fatalf("clean answer flagged: %v", got)
	}
}
