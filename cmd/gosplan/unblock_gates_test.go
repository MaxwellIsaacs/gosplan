package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestUnblockRefusesImpossibleAnswer: an answer that tells the worker to
// edit a locked file, a protected test it does not supersede, or a file
// outside its scope is refused (exit 2, nothing written); --force records
// it with the problems as warnings; an answer naming only what the task may
// change is recorded as before.
func TestUnblockRefusesImpossibleAnswer(t *testing.T) {
	f := runNewFix(t, "e2e-spec")
	write(t, f.project, "tests/pin.txt", "not built yet\n")
	write(t, f.project, "tests/other.txt", "x\n")
	git(t, f.project, "add", "-A")
	git(t, f.project, "commit", "-q", "-m", "tests")
	// 2.b may supersede tests/pin.txt; the lint is then satisfied.
	write(t, f.spec, "prompts/2.b.task.toml", "scope = [\"fake-2.b.txt\", \"tests/pin.txt\"]\nallow_new_protected = true\nsupersedes_tests = [\"tests/pin.txt\"]\n")
	runScenario(t, f.scn, "2.b", map[string][]map[string]any{"*": {
		{"op": "result", "text": "GOSPLAN_BLOCKED: which test should change?"},
	}})
	f.mustExit(f.run("--mutation", "off"), 1)
	first := f.report()

	unblock := func(args ...string) runResult {
		return f.exec(nil, append([]string{"unblock", "--state-dir", f.state, "--run", first.Run, "--task", "2.b"}, args...)...)
	}
	answersDir := filepath.Join(f.state, "runs", first.Run, "answers")
	for name, c := range map[string]struct{ answer, why string }{
		"locked":    {"Edit nightrunner.toml to drop the gate.", "nightrunner.toml: locked"},
		"protected": {"Change tests/other.txt to expect the new output.", "tests/other.txt: protected and not in this task's supersedes_tests"},
		"scope":     {"Put the fix in check.sh.", "check.sh: outside the task's scope"},
		"new-test":  {"Add tests/brand_new_test.go.", "tests/brand_new_test.go"},
	} {
		res := unblock("--answer", c.answer)
		if res.code != exitError || !strings.Contains(res.stderr, c.why) || !strings.Contains(res.stderr, "--force") {
			t.Errorf("%s: exit %d\n%s", name, res.code, res.stderr)
		}
		if name == "new-test" && !strings.Contains(res.stderr, "allow_new_protected") {
			// 2.b has allow_new_protected, so the new test is only out of scope.
			if !strings.Contains(res.stderr, "outside the task's scope") {
				t.Errorf("new-test: %s", res.stderr)
			}
		}
	}
	if _, err := os.Stat(answersDir); err == nil {
		t.Fatal("a refused answer was written")
	}

	// Allowed: the superseded test, and prose that only looks like a path.
	res := unblock("--answer", "Rewrite tests/pin.txt for the real behaviour, e.g. v1.2 style.")
	if res.code != exitPass {
		t.Fatalf("clean answer refused: %s", res.stderr)
	}
	// --force records the problems as warnings.
	res = unblock("--answer", "Edit nightrunner.toml.", "--force")
	if res.code != exitPass || !strings.Contains(res.stderr, "warning (--force)") {
		t.Fatalf("--force: exit %d\n%s", res.code, res.stderr)
	}
	b, err := os.ReadFile(filepath.Join(answersDir, "2.b.json"))
	if err != nil {
		t.Fatal(err)
	}
	var a struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(b, &a); err != nil || len(a.Warnings) != 1 || !strings.HasPrefix(a.Warnings[0], "nightrunner.toml: locked") {
		t.Fatalf("answer warnings = %v (%v)", a.Warnings, err)
	}
}
