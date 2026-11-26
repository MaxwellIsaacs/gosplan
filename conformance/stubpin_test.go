// PROTECTED (OPERATION_CONFORMANCE). Max reviews every change to this file
// by hand. Later operations must not edit, weaken, skip or delete any test
// in conformance/ to make it pass: the red tests are the target.
//
// stubpin_test.go: GREEN NOW (fix/stub-pinning). Tests that pin provisional
// behaviour and the harness around them: the sidecar `supersedes_tests`
// and its limits, the stub-pinning lint at preflight and as `gosplan lint`,
// `--continue --base`, the `gosplan unblock` gate check and `gosplan clean`.
// Black box: the gosplan binary, git, the fake claude and the documented
// outputs only. Clauses are quoted from docs/gosplan-run.md.
package conformance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// supersededOf reads the `superseded` list of a verify --json verdict.
func supersededOf(t *testing.T, res result) []struct {
	Status     string `json:"status"`
	Path       string `json:"path"`
	Insertions int    `json:"insertions"`
	Deletions  int    `json:"deletions"`
} {
	t.Helper()
	var v struct {
		Superseded []struct {
			Status     string `json:"status"`
			Path       string `json:"path"`
			Insertions int    `json:"insertions"`
			Deletions  int    `json:"deletions"`
		} `json:"superseded"`
	}
	if err := json.Unmarshal([]byte(res.stdout), &v); err != nil {
		t.Fatalf("verdict JSON: %v\n%s", err, res)
	}
	return v.Superseded
}

// A protected test the task supersedes may be modified; the verdict records
// the path with its diff stat. Without --supersedes-tests the same change
// fails protected_paths.
//
// Clause: docs/gosplan-run.md#SP-SUPERSEDES
func TestSupersedesTestsModify(t *testing.T) {
	stub := "package pkg\n\nfunc TestStub(t *testing.T) { want(\"not built yet\") }\n"
	r := newRepo(t, featureToml, map[string]string{"README": "r", "pkg/dispatch_test.go": stub})
	writeFile(t, r.dir, "src/feature.txt", "x")
	writeFile(t, r.dir, "pkg/dispatch_test.go", "package pkg\n\nfunc TestReal(t *testing.T) { want(\"built\") }\nfunc TestMore(t *testing.T) {}\n")
	r.commit("make dispatch real")

	v, res := r.verify()
	wantGate(t, v, res, "protected_paths", "fail", "pkg/dispatch_test.go")

	v, res = r.verify("--supersedes-tests", "pkg/*_test.go")
	if res.code != 0 || v.Result != "pass" {
		t.Fatalf("superseded modify must pass: %s", res)
	}
	if st, d := v.gate("protected_paths"); st != "pass" || !strings.Contains(d, "superseded") || !strings.Contains(d, "pkg/dispatch_test.go") {
		t.Fatalf("protected_paths gate = %s %q", st, d)
	}
	sup := supersededOf(t, res)
	if len(sup) != 1 || sup[0].Path != "pkg/dispatch_test.go" || sup[0].Status != "M" || sup[0].Insertions != 2 || sup[0].Deletions != 1 {
		t.Fatalf("superseded = %+v, want M pkg/dispatch_test.go +2/-1", sup)
	}
}

// supersedes_tests never allows a delete, an add without
// --allow-new-protected, or any change to a locked file.
//
// Clause: docs/gosplan-run.md#SP-SUPERSEDES-LIMITS
func TestSupersedesTestsLimits(t *testing.T) {
	toml := featureToml + "[verify.locked]\npaths = [\"conformance/**\"]\n"
	base := map[string]string{"README": "r", "pkg/stub_test.go": "package pkg\n", "conformance/fixture_test.go": "package c\n"}
	cases := map[string]struct {
		change func(r *repo)
		gate   string
	}{
		"delete": {func(r *repo) {
			if err := os.Remove(filepath.Join(r.dir, "pkg/stub_test.go")); err != nil {
				t.Fatal(err)
			}
		}, "protected_paths"},
		"add":    {func(r *repo) { writeFile(t, r.dir, "pkg/new_test.go", "package pkg\n") }, "protected_paths"},
		"locked": {func(r *repo) { writeFile(t, r.dir, "conformance/fixture_test.go", "package c // changed\n") }, "locked_paths"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t, toml, base)
			writeFile(t, r.dir, "src/feature.txt", "x")
			c.change(r)
			r.commit(name)
			v, res := r.verify("--supersedes-tests", "pkg/**", "--supersedes-tests", "conformance/**")
			wantGate(t, v, res, c.gate, "fail", "")
			if sup := supersededOf(t, res); len(sup) != 0 {
				t.Fatalf("nothing may be recorded as superseded, got %+v", sup)
			}
		})
	}
}

// pinStub commits a protected fixture that pins a stub at the project base.
func pinStub(f *runFix) {
	f.t.Helper()
	writeFile(f.t, f.project, "tests/stub.txt", "the how route says: not built yet\n")
	gitc(f.t, f.project, "add", "-A")
	gitc(f.t, f.project, "commit", "-q", "-m", "pin a stub")
	f.masterSHA = gitc(f.t, f.project, "rev-parse", "master")
}

// A protected test at the base that pins a stub: `gosplan lint` exits 1
// naming file:line and the marker; `gosplan run` refuses at preflight (exit
// 2, no run imported); `--skip-preflight` bypasses it and the report notes
// it. A task's supersedes_tests covering the file waives the finding: lint
// exits 0, the run starts, and the task's verdict records the superseded
// file in the report.
//
// Clause: docs/gosplan-run.md#SP-LINT
// Clause: docs/gosplan-run.md#SP-SUPERSEDES
func TestStubPinningLintAndWaiver(t *testing.T) {
	f := newRunFix(t, "1.a -> 2.a", nil)
	pinStub(f)
	lint := gosplan(t, f.project, f.env(), "lint", "--spec", f.spec, "--project", f.project)
	if lint.code != 1 || !strings.Contains(lint.stdout, "tests/stub.txt:1: stub_marker \"not built yet\"") || !strings.Contains(lint.stdout, "no task may modify this file") {
		t.Fatalf("gosplan lint: %s", lint)
	}
	res := f.runNR()
	if res.code != 2 || !strings.Contains(res.stderr, "preflight failed") || !strings.Contains(res.stderr, "stub-pinning:") || !strings.Contains(res.stderr, "tests/stub.txt") {
		t.Fatalf("gosplan run must refuse at preflight: %s", res)
	}
	if ids := f.runIDs(); len(ids) != 0 {
		t.Fatalf("a refused preflight imported a run: %v", ids)
	}
	res = f.runNR("--skip-preflight")
	mustExit(t, "run with --skip-preflight", res, 0)
	var rep report
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(f.state, "runs", f.onlyRun(), "report.json"))), &rep); err != nil {
		t.Fatal(err)
	}
	noted := false
	for _, n := range rep.Notes {
		noted = noted || strings.Contains(n, "Preflight skipped (--skip-preflight)")
	}
	if !noted {
		t.Fatalf("report.json notes lack the skipped-preflight note: %v", rep.Notes)
	}

	// The waiver: 2.a supersedes the stub test and rewrites it.
	g := newRunFix(t, "1.a -> 2.a", nil)
	pinStub(g)
	writeFile(t, g.spec, "prompts/2.a.task.toml", "scope = [\"fake-2.a.txt\", \"tests/stub.txt\"]\nallow_new_protected = true\nsupersedes_tests = [\"tests/stub.txt\"]\n")
	lint = gosplan(t, g.project, g.env(), "lint", "--spec", g.spec, "--project", g.project)
	if lint.code != 0 || !strings.Contains(lint.stdout, "waived: supersedes_tests of 2.a") {
		t.Fatalf("gosplan lint with a waiver: %s", lint)
	}
	g.scenario(map[string][]map[string]any{"2.a": {
		{"op": "commit", "file": "fake-2.a.txt", "content": "ok\n"},
		{"op": "commit", "file": "tests/stub.txt", "content": "the how route answers for real\nand is tested\n"},
	}})
	mustExit(t, "run with the waiver", g.runNR(), 0)
	_, raw := g.status("--run", g.onlyRun())
	found := false
	for _, task := range raw["tasks"].([]any) {
		tm := task.(map[string]any)
		if tm["id"] != "2.a" {
			continue
		}
		for _, a := range tm["attempts"].([]any) {
			v, _ := a.(map[string]any)["verdict"].(map[string]any)
			if v == nil {
				continue
			}
			for _, s := range v["superseded"].([]any) {
				sm := s.(map[string]any)
				found = found || (sm["path"] == "tests/stub.txt" && sm["insertions"] == 2.0 && sm["deletions"] == 1.0)
			}
		}
	}
	if !found {
		t.Fatalf("report lacks the superseded file with its diff stat:\n%s", mustJSON(t, raw["tasks"]))
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// --continue --base REF is accepted only when REF descends from the ended
// run's integration tip; the new run's base is REF, run_started records
// on_run and on_run_base, and a REF off the ended run's work is refused
// before a run is imported.
//
// Clause: docs/gosplan-run.md#SP-CONTINUE-BASE
func TestContinueWithBase(t *testing.T) {
	f := newRunFix(t, "1.a -> 2.a", nil)
	f.scenario(map[string][]map[string]any{"2.a": {{"op": "result", "text": "GOSPLAN_BLOCKED: a pinned test"}}})
	mustExit(t, "first run", f.runNR(), 1)
	first := f.onlyRun()
	tip := gitc(t, f.project, "rev-parse", "gosplan/"+first+"/integration")

	gitc(t, f.project, "branch", "fix", tip)
	gitc(t, f.project, "checkout", "-q", "fix")
	writeFile(t, f.project, "tests/pin.txt", "fixed by hand\n")
	gitc(t, f.project, "add", "-A")
	gitc(t, f.project, "commit", "-q", "-m", "human fix")
	fixSHA := gitc(t, f.project, "rev-parse", "fix")
	gitc(t, f.project, "checkout", "-q", "master")

	res := f.runNR("--continue", first, "--base", "master")
	if res.code != 2 || !strings.Contains(res.stderr, "does not descend from run "+first+"'s integration tip") {
		t.Fatalf("a base off the run's work must be refused: %s", res)
	}
	if ids := f.runIDs(); len(ids) != 1 {
		t.Fatalf("the refusal imported a run: %v", ids)
	}

	f.scenario(map[string][]map[string]any{})
	mustExit(t, "continuation", f.runNR("--continue", first, "--base", "fix"), 0)
	var second string
	for _, id := range f.runIDs() {
		if id != first {
			second = id
		}
	}
	rep, _ := f.status("--run", second)
	if rep.BaseSHA != fixSHA {
		t.Fatalf("continuation base %s, want %s", rep.BaseSHA, fixSHA)
	}
	if got := gitc(t, f.project, "show", rep.IntegrationBranch+":tests/pin.txt"); got != "fixed by hand" {
		t.Fatalf("integration lacks the fix: %q", got)
	}
	started := false
	for _, line := range strings.Split(readFile(t, filepath.Join(f.state, "runs", second, "events.jsonl")), "\n") {
		var ev struct {
			Type string `json:"type"`
			Data struct {
				BaseSHA   string `json:"base_sha"`
				OnRun     string `json:"on_run"`
				OnRunBase string `json:"on_run_base"`
			} `json:"data"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil || ev.Type != "run_started" {
			continue
		}
		started = true
		if ev.Data.BaseSHA != fixSHA || ev.Data.OnRun != first || ev.Data.OnRunBase != tip {
			t.Fatalf("run_started data = %+v", ev.Data)
		}
	}
	if !started {
		t.Fatal("no run_started event")
	}
}

// `gosplan unblock` refuses an answer naming a locked path, a protected path
// the task does not supersede, or a path outside its scope (exit 2, no
// answer written); --force records it with the problems as warnings.
//
// Clause: docs/gosplan-run.md#SP-UNBLOCK-GATES
func TestUnblockGateCheck(t *testing.T) {
	f := newRunFix(t, "1.a -> 2.a", nil)
	writeFile(t, f.project, "tests/other.txt", "x\n")
	gitc(t, f.project, "add", "-A")
	gitc(t, f.project, "commit", "-q", "-m", "a protected fixture")
	f.scenario(map[string][]map[string]any{"2.a": {{"op": "result", "text": "GOSPLAN_BLOCKED: what now?"}}})
	mustExit(t, "first run", f.runNR(), 1)
	run := f.onlyRun()
	unblock := func(args ...string) result {
		return gosplan(t, f.project, f.env(), append([]string{"unblock", "--state-dir", f.state, "--run", run, "--task", "2.a"}, args...)...)
	}
	for answer, why := range map[string]string{
		"Edit nightrunner.toml to drop the gate.":          "nightrunner.toml: locked",
		"Change tests/other.txt to expect the new output.": "tests/other.txt: protected and not in this task's supersedes_tests",
		"Put the fix in check.sh instead.":                 "check.sh: outside the task's scope",
	} {
		res := unblock("--answer", answer)
		if res.code != 2 || !strings.Contains(res.stderr, why) {
			t.Fatalf("answer %q: want exit 2 with %q, got %s", answer, why, res)
		}
	}
	if _, err := os.Stat(filepath.Join(f.state, "runs", run, "answers")); err == nil {
		t.Fatal("a refused answer was written")
	}
	res := unblock("--answer", "Write fake-2.a.txt with the port number.")
	if res.code != 0 {
		t.Fatalf("an answer inside the gates must be recorded: %s", res)
	}
	res = unblock("--answer", "Edit nightrunner.toml.", "--force")
	if res.code != 0 || !strings.Contains(res.stderr, "warning (--force)") {
		t.Fatalf("--force: %s", res)
	}
	var a struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(f.state, "runs", run, "answers", "2.a.json"))), &a); err != nil || len(a.Warnings) != 1 || !strings.HasPrefix(a.Warnings[0], "nightrunner.toml: locked") {
		t.Fatalf("answer warnings = %v (%v)", a.Warnings, err)
	}
}

// `gosplan clean --ended` removes the task worktrees of ended runs (git no
// longer lists them) and keeps the branches, gosplan.db, events.jsonl and
// report.json; --dry-run removes nothing; a run whose lock is held is
// refused.
//
// Clause: docs/gosplan-run.md#SP-CLEAN
func TestCleanEndedRuns(t *testing.T) {
	f := newRunFix(t, "1.a -> 2.a", nil)
	mustExit(t, "run", f.runNR(), 0)
	run := f.onlyRun()
	root := filepath.Join(f.state, "worktrees", run)
	if _, err := os.Stat(filepath.Join(root, "1.a")); err != nil {
		t.Fatalf("no task worktree after the run: %v", err)
	}
	clean := func(args ...string) result {
		return gosplan(t, f.project, f.env(), append([]string{"clean", "--state-dir", f.state}, args...)...)
	}
	res := clean("--ended", "--dry-run")
	if res.code != 0 || !strings.Contains(res.stdout, "would remove 2 worktree(s)") {
		t.Fatalf("dry run: %s", res)
	}
	if _, err := os.Stat(filepath.Join(root, "1.a")); err != nil {
		t.Fatal("dry run removed a worktree")
	}
	lockf, err := os.OpenFile(filepath.Join(f.state, "runs", run, "lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lockf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if res := clean("--run", run); res.code != 1 || !strings.Contains(res.stdout, "refused") {
		t.Fatalf("a live (locked) run must be refused: %s", res)
	}
	lockf.Close()
	if _, err := os.Stat(filepath.Join(root, "1.a")); err != nil {
		t.Fatal("a refused clean removed a worktree")
	}

	res = clean("--ended")
	if res.code != 0 || !strings.Contains(res.stdout, "removed 2 worktree(s)") {
		t.Fatalf("clean: %s", res)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("worktree root still present: %v", err)
	}
	if strings.Contains(gitc(t, f.project, "worktree", "list"), root) {
		t.Fatal("git still lists the removed worktrees")
	}
	if b := gitc(t, f.project, "branch", "--list", "gosplan/"+run+"/*"); strings.Count(b, "gosplan/") != 3 {
		t.Fatalf("branches must be kept (2 tasks + integration):\n%s", b)
	}
	for _, p := range []string{"gosplan.db", "runs/" + run + "/events.jsonl", "runs/" + run + "/report.json"} {
		if _, err := os.Stat(filepath.Join(f.state, p)); err != nil {
			t.Fatalf("%s removed: %v", p, err)
		}
	}
	f.status("--run", run) // the run is still readable
}
