package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRunE2EUnblock: 2.b blocks and the run halts. `gosplan status` says how
// to answer it; `gosplan unblock` records an answer; `--continue` carries the
// answer, and the blocked reason, into 2.b's prompt on the new run, which
// completes. Refusals: a passed task, a missing answer, an unknown task.
func TestRunE2EUnblock(t *testing.T) {
	f := runNewFix(t, "e2e-spec")
	runScenario(t, f.scn, "2.b", map[string][]map[string]any{"*": {
		{"op": "result", "text": "Stopped.\nGOSPLAN_BLOCKED: which port should the server use?"},
	}})
	f.mustExit(f.run("--mutation", "off"), 1)
	first := f.report()
	if first.Status != "halted" || runTask(t, first, "2.b").Status != "blocked" {
		t.Fatalf("first run: %s, 2.b %s", first.Status, runTask(t, first, "2.b").Status)
	}

	st := f.exec(nil, "status", "--state-dir", f.state, "--run", first.Run)
	if !strings.Contains(st.stdout, "answer it: gosplan unblock") || !strings.Contains(st.stdout, "--task 2.b") {
		t.Errorf("status does not say how to answer 2.b:\n%s", st.stdout)
	}

	unblock := func(args ...string) runResult {
		return f.exec(nil, append([]string{"unblock", "--state-dir", f.state, "--run", first.Run}, args...)...)
	}
	for name, args := range map[string][]string{
		"passed task":  {"--task", "1.a", "--answer", "x"},
		"no answer":    {"--task", "2.b"},
		"both answers": {"--task", "2.b", "--answer", "x", "--answer-file", "/dev/null"},
		"unknown task": {"--task", "9.z", "--answer", "x"},
	} {
		if res := unblock(args...); res.code != exitError {
			t.Errorf("%s: exit %d, want %d\n%s", name, res.code, exitError, res.stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(f.state, "runs", first.Run, "answers")); err == nil {
		t.Fatal("a refused unblock wrote an answer")
	}

	const answer = "Use port 8830; it is free on the host."
	res := unblock("--task", "2.b", "--answer", answer)
	if res.code != exitPass || !strings.Contains(res.stdout, "--continue "+first.Run) {
		t.Fatalf("unblock: exit %d\nstdout:\n%s\nstderr:\n%s", res.code, res.stdout, res.stderr)
	}
	fi, err := os.Stat(filepath.Join(f.state, "runs", first.Run, "answers", "2.b.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("answer file: %v %v", fi, err)
	}

	runScenario(t, f.scn, "2.b", map[string][]map[string]any{"*": runCommitSteps("2.b", "ok\n")})
	res = f.run("--mutation", "off", "--continue", first.Run)
	f.mustExit(res, 0)
	if !strings.Contains(res.stderr, "operator answers from run "+first.Run+" for 2.b") {
		t.Errorf("stderr lacks the answers line:\n%s", res.stderr)
	}
	second := f.report()
	b, err := os.ReadFile(filepath.Join(f.state, "runs", second.Run, "attempts", "2.b.1.argv.json"))
	if err != nil {
		t.Fatal(err)
	}
	var argv []string
	if err := json.Unmarshal(b, &argv); err != nil {
		var wrapped struct {
			Argv []string `json:"argv"`
		}
		if err2 := json.Unmarshal(b, &wrapped); err2 != nil {
			t.Fatalf("argv.json: %v / %v", err, err2)
		}
		argv = wrapped.Argv
	}
	prompt := strings.Join(argv, "\n")
	for _, want := range []string{"The operator answered the blocker", "which port should the server use?", answer} {
		if !strings.Contains(prompt, want) {
			t.Errorf("2.b prompt on the continuation lacks %q", want)
		}
	}
	// Tasks without an answer get the plain prompt.
	b, err = os.ReadFile(filepath.Join(f.state, "runs", second.Run, "attempts", "3.a.1.argv.json"))
	if err == nil && strings.Contains(string(b), "The operator answered") {
		t.Error("3.a got an operator answer it was never given")
	}
	// The answer was copied into the continuation run, so a resume of it
	// builds the same prompt.
	if _, err := os.Stat(filepath.Join(f.state, "runs", second.Run, "answers", "2.b.json")); err != nil {
		t.Errorf("answer not copied into the continuation run: %v", err)
	}
	// An ended (complete) run takes no answers.
	if res := f.exec(nil, "unblock", "--state-dir", f.state, "--run", second.Run, "--task", "2.b", "--answer", "x"); res.code != exitError {
		t.Errorf("unblock on a complete run: exit %d", res.code)
	}
}
