package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stubTest is the Dragoon defect in miniature: a locked test pins task 3.a's
// stub (501, detail "3.a") while 3.a is told to implement the route.
const stubTest = `#[tokio::test]
async fn stubs_return_501_with_owner() {
    let (status, body) = get(&app, "/api/v1/market/overview", None).await;
    assert_eq!(status, StatusCode::NOT_IMPLEMENTED);
    assert_eq!(body["detail"], "3.a");
}
`

// TestLintSpecE2E: `gosplan lint-spec` is clean on a clean spec, fails (exit
// 1) on a prompt whose stub contract names a later owner, and with
// --project also on a protected test at the base that pins a run task's stub.
func TestLintSpecE2E(t *testing.T) {
	f := runNewFix(t, "e2e-spec")
	res := f.exec(nil, "lint-spec", "--spec", f.spec)
	f.mustExit(res, 0)
	if !strings.Contains(res.stderr, "clean (5 tasks)") {
		t.Errorf("clean spec: stderr %q", res.stderr)
	}

	write(t, f.project, "tests/foundation_api.rs", stubTest)
	git(t, f.project, "add", "tests/foundation_api.rs")
	git(t, f.project, "commit", "-q", "-m", "locked stub test")
	res = f.exec(nil, "lint-spec", "--spec", f.spec, "--project", f.project)
	f.mustExit(res, 1)
	if !strings.Contains(res.stdout, "base-test-asserts-stub: tests/foundation_api.rs:5") || !strings.Contains(res.stdout, "task 3.a") {
		t.Errorf("base finding missing:\n%s", res.stdout)
	}
	// The owner's supersedes_tests covers the file: 3.a may modify it, so it
	// pins nothing.
	side, err := os.ReadFile(filepath.Join(f.spec, "prompts", "3.a.task.toml"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, f.spec, "prompts/3.a.task.toml", string(side)+"supersedes_tests = [\"tests/foundation_api.rs\"]\n")
	f.mustExit(f.exec(nil, "lint-spec", "--spec", f.spec, "--project", f.project), 0)
	write(t, f.spec, "prompts/3.a.task.toml", string(side))
	// The same test at an older base is not there to find.
	f.mustExit(f.exec(nil, "lint-spec", "--spec", f.spec, "--project", f.project, "--base", f.master), 0)

	p := filepath.Join(f.spec, "prompts", "1.a.md")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	contract := "\n## API\n\n- `not_implemented(owner_task)` (501, detail = owner task id).\n\n| route | owner |\n|---|---|\n| GET /report | 3.a |\n"
	write(t, filepath.Dir(p), "1.a.md", string(b)+contract)
	write(t, filepath.Dir(p), "1.a.task.toml", "deps = []\nallow_new_protected = true\n")
	res = f.exec(nil, "lint-spec", "--spec", f.spec)
	f.mustExit(res, 1)
	if !strings.Contains(res.stdout, "stub-names-owner: task 1.a") || !strings.Contains(res.stdout, "3.a's") {
		t.Errorf("prompt finding missing:\n%s", res.stdout)
	}
	f.mustExit(f.exec(nil, "lint-spec"), exitError)
}

// TestRunE2EPreflightSpecLint: `gosplan run` refuses to start when a
// protected test at the base pins the stub of a task in the run, before
// anything is imported; --skip-preflight is the escape hatch, and the
// report says it was used.
func TestRunE2EPreflightSpecLint(t *testing.T) {
	f := runNewFix(t, "e2e-spec")
	write(t, f.project, "tests/foundation_api.rs", stubTest)
	git(t, f.project, "add", "tests/foundation_api.rs")
	git(t, f.project, "commit", "-q", "-m", "locked stub test")
	res := f.run("--mutation", "off")
	if res.code == 0 || !strings.Contains(res.stderr, "spec lint: base-test-asserts-stub") || !strings.Contains(res.stderr, "preflight failed") {
		t.Fatalf("run did not refuse on the lint: exit %d\n%s", res.code, res.stderr)
	}
	if _, err := os.Stat(filepath.Join(f.state, "runs")); err == nil {
		if ents, _ := os.ReadDir(filepath.Join(f.state, "runs")); len(ents) > 0 {
			t.Errorf("a refused run left run dirs: %v", ents)
		}
	}

	// Bypass: the run starts and the report carries the note.
	f.mustExit(f.run("--mutation", "off", "--skip-preflight"), 0)
	noted := false
	notes := f.report().Notes
	for _, n := range notes {
		noted = noted || strings.Contains(n, "Preflight skipped (--skip-preflight)")
	}
	if !noted {
		t.Errorf("report notes lack the skipped-preflight note: %v", notes)
	}
}
