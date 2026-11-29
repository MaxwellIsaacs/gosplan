package main

import (
	"os"
	"strings"
	"testing"
)

// baseGatesFix is the run fixture with its base commit's config replaced by
// toml (plus files), so the gates are the ones under test.
func baseGatesFix(t *testing.T, toml string, files map[string]string) *runFix {
	t.Helper()
	f := runNewFix(t, "e2e-spec")
	write(t, f.project, "nightrunner.toml", toml)
	for p, c := range files {
		write(t, f.project, p, c)
	}
	git(t, f.project, "add", "-A")
	git(t, f.project, "commit", "-q", "-m", "base gates fixture")
	return f
}

func (f *runFix) dryRunPreflight(extra ...string) runResult {
	f.t.Helper()
	return f.exec(nil, append([]string{"run", "--dry-run", "--spec", f.spec, "--project", f.project,
		"--state-dir", f.state, "--claude", f.bins.fake}, extra...)...)
}

func (f *runFix) stateUntouched() {
	f.t.Helper()
	if ents, _ := os.ReadDir(f.state); len(ents) != 0 {
		f.t.Errorf("the state dir was written: %v", ents)
	}
}

// A base that already fails lint refuses the run before any task launches,
// and the message names the fix.
func TestRunE2EBaseGateFailsLint(t *testing.T) {
	f := baseGatesFix(t, "[verify]\nlint = \"sh lint.sh\"\n", map[string]string{"lint.sh": "echo 171 errors; exit 1\n"})
	res := f.run("--skip-base-gates=false", "--mutation", "off")
	if res.code == 0 {
		t.Fatalf("run did not refuse\n%s", res.stderr)
	}
	for _, want := range []string{"preflight failed", "base gate lint: exit 1 at base", "before any task ran", "Fix the base (commit the fix, then relaunch)", "[verify] lint"} {
		if !strings.Contains(res.stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, res.stderr)
		}
	}
	if _, err := os.Stat(f.state + "/runs"); err == nil {
		t.Error("a refused run left run dirs")
	}
	if ents, _ := os.ReadDir(f.scn); len(ents) != 1 { // usage.json only: no task was launched
		t.Errorf("scenario dir has launch traces: %v", ents)
	}
}

func TestRunE2EBaseGateSlowerThanTimeout(t *testing.T) {
	f := baseGatesFix(t, "[verify]\ntest = \"sleep 3\"\n[verify.timeouts]\ntest_seconds = 2\n", nil)
	res := f.run("--skip-base-gates=false", "--mutation", "off")
	if res.code == 0 || !strings.Contains(res.stderr, "base gate test: took 3s at base but [verify.timeouts] test_seconds = 2: every task would time out. Set test_seconds to at least ") {
		t.Fatalf("run did not refuse on the slow gate: exit %d\n%s", res.code, res.stderr)
	}
}

// Dry-run prints FAIL and writes nothing; --skip-base-gates skips; a passing
// base reports ok.
func TestRunE2EBaseGateDryRun(t *testing.T) {
	f := baseGatesFix(t, "[verify]\nlint = \"sh lint.sh\"\n", map[string]string{"lint.sh": "exit 3\n"})
	res := f.dryRunPreflight()
	f.mustExit(res, 0)
	if !strings.Contains(res.stdout, "FAIL: base gate lint: exit 3 at base") || !strings.Contains(res.stdout, "(log: ") {
		t.Errorf("dry-run lacks the FAIL line:\n%s", res.stdout)
	}
	f.stateUntouched()

	res = f.dryRunPreflight("--skip-base-gates")
	f.mustExit(res, 0)
	if strings.Contains(res.stdout, "FAIL: base gate") || !strings.Contains(res.stdout, "base gates skipped (--skip-base-gates)") {
		t.Errorf("--skip-base-gates not honoured:\n%s", res.stdout)
	}

	write(t, f.project, "lint.sh", "exit 0\n")
	git(t, f.project, "add", "-A")
	git(t, f.project, "commit", "-q", "-m", "fix lint")
	res = f.dryRunPreflight()
	if !strings.Contains(res.stdout, "ok: base gates at ") || strings.Contains(res.stdout, "FAIL") {
		t.Errorf("fixed base not ok:\n%s", res.stdout)
	}
	f.stateUntouched()
}
