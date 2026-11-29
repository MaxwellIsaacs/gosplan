package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ownerContract makes a prompt name 3.a's stub (stub-names-owner), with the
// allow_new_protected the finding needs.
const ownerContract = "\n## API\n\n- `not_implemented(owner_task)` (501, detail = owner task id).\n\n| route | owner |\n|---|---|\n| GET /report | 3.a |\n"

func addContract(t *testing.T, f *runFix, task string) {
	t.Helper()
	p := filepath.Join(f.spec, "prompts", task+".md")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Dir(p), task+".md", string(b)+ownerContract)
}

// TestLintSpecOnRun: a stub finding in a task that already passed in the
// run being continued is skipped by `lint-spec --on-run`; one in a task
// that did not pass is still reported.
func TestLintSpecOnRun(t *testing.T) {
	f := runNewFix(t, "e2e-spec")
	runScenario(t, f.scn, "2.b", map[string][]map[string]any{"*": runCommitSteps("2.b", "BAD\n")})
	f.mustExit(f.run("--mutation", "off"), 1) // 1.a passes, 2.b fails, 3.a abandoned
	run := f.report().Run

	addContract(t, f, "1.a")
	f.mustExit(f.exec(nil, "lint-spec", "--spec", f.spec), 1)

	res := f.exec(nil, "lint-spec", "--spec", f.spec, "--on-run", run, "--state-dir", f.state)
	f.mustExit(res, 0)
	if !strings.Contains(res.stderr, "skipped 3 passed task(s) of run "+run+": 1.a 2.a 2.c") {
		t.Errorf("no skip line:\n%s", res.stderr)
	}
	// --continue is an alias, --project locates the state dir by default
	// (here it does not hold this state, so pass --state-dir) and lints base files.
	f.mustExit(f.exec(nil, "lint-spec", "--spec", f.spec, "--continue", run, "--state-dir", f.state, "--project", f.project), 0)

	addContract(t, f, "2.b")
	res = f.exec(nil, "lint-spec", "--spec", f.spec, "--on-run", run, "--state-dir", f.state)
	f.mustExit(res, 1)
	if !strings.Contains(res.stdout, "task 2.b") || strings.Contains(res.stdout, "task 1.a") {
		t.Errorf("want only the 2.b finding:\n%s", res.stdout)
	}
	if res := f.exec(nil, "lint-spec", "--spec", f.spec, "--on-run", "nope", "--state-dir", f.state); res.code != exitError {
		t.Errorf("unknown run: exit %d\n%s", res.code, res.stderr)
	}
}

// TestRunDryRunContinueSkipsPassed: the dry-run preflight of --continue
// lints only the tasks the continuation runs, read-only; without a state db
// it says so and lints the full spec.
func TestRunDryRunContinueSkipsPassed(t *testing.T) {
	f := runNewFix(t, "e2e-spec")
	runScenario(t, f.scn, "2.b", map[string][]map[string]any{"*": runCommitSteps("2.b", "BAD\n")})
	f.mustExit(f.run("--mutation", "off"), 1)
	run := f.report().Run
	addContract(t, f, "1.a")

	dry := func(extra ...string) runResult {
		return f.exec(nil, append([]string{"run", "--dry-run", "--spec", f.spec, "--project", f.project,
			"--state-dir", f.state, "--claude", f.bins.fake}, extra...)...)
	}
	if res := dry(); !strings.Contains(res.stdout, "FAIL: spec lint: stub-names-owner: task 1.a") {
		t.Errorf("plain dry-run misses the 1.a finding:\n%s", res.stdout)
	}
	res := dry("--continue", run)
	if !strings.Contains(res.stdout, "skipped 3 passed task(s) of run "+run+": 1.a 2.a 2.c") || strings.Contains(res.stdout, "FAIL: spec lint") ||
		!strings.Contains(res.stdout, "spec lint: clean (2 tasks") {
		t.Errorf("--continue dry-run did not skip 1.a:\n%s", res.stdout)
	}
	res = dry("--on-run", run, "--only", "2.b")
	if !strings.Contains(res.stdout, "outside --only") || strings.Contains(res.stdout, "FAIL: spec lint") {
		t.Errorf("--on-run --only dry-run:\n%s", res.stdout)
	}
	addContract(t, f, "2.b")
	if res := dry("--continue", run); !strings.Contains(res.stdout, "FAIL: spec lint: stub-names-owner: task 2.b") || strings.Contains(res.stdout, "task 1.a") {
		t.Errorf("a not-passed task's finding is missing:\n%s", res.stdout)
	}

	// No state db: say so, lint everything, create nothing.
	empty := t.TempDir()
	res = f.exec(nil, "run", "--dry-run", "--spec", f.spec, "--project", f.project, "--state-dir", filepath.Join(empty, "s"),
		"--claude", f.bins.fake, "--continue", run)
	if !strings.Contains(res.stdout, "no state database at") || !strings.Contains(res.stdout, "task 1.a") {
		t.Errorf("dry-run without a db:\n%s", res.stdout)
	}
	if _, err := os.Stat(filepath.Join(empty, "s")); err == nil {
		t.Errorf("dry-run created the state dir")
	}
}
