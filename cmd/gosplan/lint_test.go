package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pinStub commits a protected test at the fixture project's base that pins
// a stub, and returns the new master SHA.
func pinStub(t *testing.T, f *runFix) string {
	t.Helper()
	write(t, f.project, "tests/stub.txt", "the how route says: not built yet\n")
	git(t, f.project, "add", "-A")
	git(t, f.project, "commit", "-q", "-m", "pin a stub")
	return git(t, f.project, "rev-parse", "master")
}

// TestRunPreflightStubPinning: a protected test that pins a stub stops
// `gosplan run` at preflight (exit 2, nothing imported) and `gosplan lint`
// exits 1 naming file:line. --skip-preflight bypasses it and the report
// says so. A task's supersedes_tests waives it, the run completes, and the
// report records the superseded file with its diff stat.
func TestRunPreflightStubPinning(t *testing.T) {
	f := runNewFix(t, "e2e-spec")
	pinStub(t, f)

	lint := f.exec(nil, "lint", "--spec", f.spec, "--project", f.project)
	if lint.code != exitFail || !strings.Contains(lint.stdout, "tests/stub.txt:1: stub_marker \"not built yet\"") {
		t.Fatalf("lint: exit %d\n%s%s", lint.code, lint.stdout, lint.stderr)
	}
	if !strings.Contains(lint.stdout, "no task may modify this file") {
		t.Errorf("lint does not say the file is unsupersedable:\n%s", lint.stdout)
	}

	res := f.run("--mutation", "off")
	if res.code != exitError || !strings.Contains(res.stderr, "preflight failed") || !strings.Contains(res.stderr, "stub-pinning: 1 provisional-behaviour marker(s) in 1 test file(s) no task may change: tests/stub.txt") {
		t.Fatalf("run must refuse at preflight: exit %d\n%s", res.code, res.stderr)
	}
	if _, err := os.Stat(filepath.Join(f.state, "gosplan.db")); err == nil {
		s := f.store()
		if id, _ := s.LatestRun(t.Context()); id != "" {
			t.Fatal("a refused preflight imported a run")
		}
	}

	// Bypass: the run starts and the report carries the note.
	res = f.run("--mutation", "off", "--skip-preflight")
	f.mustExit(res, 0)
	rep := f.report()
	found := false
	for _, n := range rep.Notes {
		found = found || strings.Contains(n, "Preflight skipped (--skip-preflight)")
	}
	if !found {
		t.Errorf("report notes lack the skipped-preflight note: %v", rep.Notes)
	}

	// Waiver: 2.a supersedes the stub test and rewrites it.
	f2 := runNewFix(t, "e2e-spec")
	pinStub(t, f2)
	side := filepath.Join(f2.spec, "prompts", "2.a.task.toml")
	write(t, f2.spec, "prompts/2.a.task.toml", "scope = [\"fake-2.a.txt\", \"tests/stub.txt\"]\nallow_new_protected = true\nsupersedes_tests = [\"tests/stub.txt\"]\n")
	if _, err := os.Stat(side); err != nil {
		t.Fatal(err)
	}
	lint = f2.exec(nil, "lint", "--spec", f2.spec, "--project", f2.project)
	if lint.code != exitPass || !strings.Contains(lint.stdout, "waived: supersedes_tests of 2.a") {
		t.Fatalf("lint with a waiver: exit %d\n%s%s", lint.code, lint.stdout, lint.stderr)
	}
	runScenario(t, f2.scn, "2.a", map[string][]map[string]any{"*": {
		{"op": "commit", "file": "fake-2.a.txt", "content": "ok\n"},
		{"op": "commit", "file": "tests/stub.txt", "content": "the how route answers for real\nand is tested\n"},
	}})
	res = f2.run("--mutation", "off")
	f2.mustExit(res, 0)
	if !strings.Contains(res.stderr, "stub-pinning lint:") || !strings.Contains(res.stderr, "none unwaived") {
		t.Errorf("preflight did not report the lint:\n%s", res.stderr)
	}
	rep = f2.report()
	task := runTask(t, rep, "2.a")
	var sup []string
	for _, a := range task.Attempts {
		if a.Verdict != nil {
			for _, s := range a.Verdict.Superseded {
				sup = append(sup, s.Path)
				if s.Insertions != 2 || s.Deletions != 1 {
					t.Errorf("diff stat +%d/-%d, want +2/-1", s.Insertions, s.Deletions)
				}
			}
		}
	}
	if strings.Join(sup, ",") != "tests/stub.txt" {
		t.Fatalf("report superseded = %v", sup)
	}
	if !strings.Contains(res.stdout, "superseded 1 test(s): tests/stub.txt +2/-1") {
		t.Errorf("report text lacks the superseded line:\n%s", res.stdout)
	}
	// Other tasks did not get the waiver: 2.b touching the stub would fail.
	if b := runTask(t, rep, "2.b"); b.Status != "passed" {
		t.Errorf("2.b %s", b.Status)
	}
}
