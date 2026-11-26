// PROTECTED (OPERATION_CONFORMANCE). Max reviews every change to this file
// by hand. Later operations must not edit, weaken, skip or delete any test
// in conformance/ to make it pass: the red tests are the target.
//
// stubpin_run_test.go: GREEN NOW (fix/stub-pinning). Stub pins a task adds
// (caught at its verify) and the finished-then-silent stall rule. Black box:
// the gosplan binary, git and the fake claude. Clauses are quoted from
// docs/gosplan-run.md.
package conformance

import "testing"

// TestVerifyNewTestPinningAStub: a protected test the task adds that pins a
// stub fails protected_paths; the same test passes when another task
// supersedes it; a test double named stub is not a pin.
// Clause: docs/gosplan-run.md#SP-VERIFY-PIN
func TestVerifyNewTestPinningAStub(t *testing.T) {
	r := newRepo(t, featureToml, map[string]string{"README": "r"})
	writeFile(t, r.dir, "src/feature.txt", "x")
	writeFile(t, r.dir, "pkg/fnd_test.go", "package pkg\n\n// the stub claude answers --version\nfunc TestFnd() { want(\"park: not built yet\") }\n")
	r.commit("foundation with a pinned stub")

	v, res := r.verify("--allow-new-protected")
	wantGate(t, v, res, "protected_paths", "fail", "pkg/fnd_test.go:4")

	v, res = r.verify("--allow-new-protected", "--stub-pins-superseded", "pkg/*_test.go")
	if st, d := v.gate("protected_paths"); st != "pass" {
		t.Fatalf("superseded by another task: protected_paths = %s %q, want pass (%s)", st, d, res)
	}
}

// TestRunFinishedThenSilentGoesToVerify: the worker commits, ends its turn
// with a success result and then stays silent (a background wait). The
// stall kill records the attempt stalled, and the task passes on it.
// Clause: docs/gosplan-run.md#SP-STALL-AFTER-RESULT
func TestRunFinishedThenSilentGoesToVerify(t *testing.T) {
	f := newRunFix(t, "1.a", nil)
	f.scenario(map[string][]map[string]any{"1.a.1": {
		{"op": "commit"},
		{"op": "emit", "line": `{"type":"result","subtype":"success","is_error":false,"result":"done","num_turns":3}`},
		{"op": "hang"},
	}})
	mustExit(t, "gosplan run --stall-timeout 2s", f.runNR("--stall-timeout", "2s"), 0)
	r, _ := f.status()
	x := r.task(t, "1.a")
	if x.Status != "passed" || len(x.Attempts) != 1 || x.Attempts[0].Outcome != "stalled" {
		t.Fatalf("1.a: want passed on one stalled attempt, got %s %+v", x.Status, x.Attempts)
	}
}
