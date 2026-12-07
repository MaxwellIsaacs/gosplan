package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRunE2EContinue: a run halts with 2.b failed and 3.a abandoned. After
// the fix, `--continue <run>` starts a new run of exactly 2.b and 3.a on the
// first run's integration tip; it completes, its integration branch holds
// every task's work, and the first run's record is untouched.
func TestRunE2EContinue(t *testing.T) {
	f := runNewFix(t, "e2e-spec")
	runScenario(t, f.scn, "2.b", map[string][]map[string]any{"*": runCommitSteps("2.b", "BAD\n")})
	f.mustExit(f.run("--mutation", "off"), 1)
	first := f.report()
	if first.Status != "halted" || first.IntegrationSHA == "" {
		t.Fatalf("first run: %s, integration %q", first.Status, first.IntegrationSHA)
	}

	// The halted run is not resumable; gosplan says how to continue it.
	res := f.exec(nil, f.args("--mutation", "off", "--run", first.Run)...)
	if !strings.Contains(res.stderr, "--continue "+first.Run) {
		t.Errorf("resume of a halted run does not point at --continue:\n%s", res.stderr)
	}

	runScenario(t, f.scn, "2.b", map[string][]map[string]any{"*": runCommitSteps("2.b", "ok\n")})
	res = f.run("--mutation", "off", "--continue", first.Run)
	f.mustExit(res, 0)
	if !strings.Contains(res.stderr, "continuing run "+first.Run+": tasks 2.b 3.a") {
		t.Errorf("stderr lacks the continuation line:\n%s", res.stderr)
	}
	second := f.report()
	if second.Run == first.Run || second.Status != "complete" {
		t.Fatalf("second run %s: %s", second.Run, second.Status)
	}
	if len(second.Tasks) != 2 || second.Tasks[0].ID != "2.b" || second.Tasks[1].ID != "3.a" {
		t.Fatalf("second run tasks = %+v, want 2.b and 3.a", second.Tasks)
	}
	if second.BaseSHA != first.IntegrationSHA {
		t.Errorf("second run base %s, want the first run's integration tip %s", second.BaseSHA, first.IntegrationSHA)
	}
	if deps := runTask(t, second, "3.a").Deps; len(deps) != 1 || deps[0] != "2.b" {
		t.Errorf("3.a deps = %v, want [2.b] (2.a and the rest are in the base)", deps)
	}
	tree := git(t, f.project, "ls-tree", "--name-only", second.IntegrationSHA)
	for _, id := range []string{"1.a", "2.a", "2.b", "2.c", "3.a"} {
		if !strings.Contains(tree, "fake-"+id+".txt") {
			t.Errorf("integration tree lacks fake-%s.txt:\n%s", id, tree)
		}
	}
	if b, err := os.ReadFile(filepath.Join(f.state, "runs", second.Run, "subset.json")); err != nil || !strings.Contains(string(b), first.Run) {
		t.Errorf("subset.json: %s %v", b, err)
	}
	// Resuming the ended continuation run re-applies the subset: it is
	// reported, not refused as a changed spec.
	f.mustExit(f.exec(nil, f.args("--mutation", "off", "--run", second.Run)...), 0)

	// --continue on a run with nothing left is an error, as is --only on an unknown task.
	if res := f.exec(nil, f.args("--continue", second.Run)...); res.code != 2 || !strings.Contains(res.stderr, "every task passed") {
		t.Errorf("--continue of a complete run: exit %d\n%s", res.code, res.stderr)
	}
	if res := f.exec(nil, f.args("--on-run", first.Run, "--only", "3.a")...); res.code != 2 || !strings.Contains(res.stderr, "add 2.b to --only") {
		t.Errorf("--only without a failed dep: exit %d\n%s", res.code, res.stderr)
	}
}

// TestRunE2EContinueOperatorBase: a run halts on a task that needs a change
// no task may make (here: a fix the operator commits by hand). `--continue
// RUN --base REF` builds on REF instead of the recorded base when REF
// descends from it, records both in subset.json, and refuses a REF that
// would drop the passed work. Without --base the recorded base is used, as
// before, whatever the integration branch ref points at.
func TestRunE2EContinueOperatorBase(t *testing.T) {
	f := runNewFix(t, "e2e-spec")
	runScenario(t, f.scn, "2.b", map[string][]map[string]any{"*": runCommitSteps("2.b", "BAD\n")})
	f.mustExit(f.run("--mutation", "off"), 1)
	first := f.report()
	if first.Status != "halted" || first.IntegrationSHA == "" {
		t.Fatalf("first run: %s, integration %q", first.Status, first.IntegrationSHA)
	}

	// The operator's fix, committed on top of the recorded base in a scratch
	// worktree (the project's checkout stays on master).
	wtDir := filepath.Join(t.TempDir(), "op")
	git(t, f.project, "worktree", "add", "-q", "--detach", wtDir, first.IntegrationSHA)
	write(t, wtDir, "operator-fix.txt", "by hand\n")
	git(t, wtDir, "add", "operator-fix.txt")
	git(t, wtDir, "commit", "-q", "-m", "operator: fix the locked file")
	fix := git(t, wtDir, "rev-parse", "HEAD")
	git(t, f.project, "worktree", "remove", "--force", wtDir)

	// Not a descendant: master is behind the passed work.
	res := f.run("--mutation", "off", "--continue", first.Run, "--base", f.master)
	if res.code != 2 || !strings.Contains(res.stderr, "does not descend from run "+first.Run) {
		t.Fatalf("--base behind the recorded base: exit %d\n%s", res.code, res.stderr)
	}

	runScenario(t, f.scn, "2.b", map[string][]map[string]any{"*": runCommitSteps("2.b", "ok\n")})
	res = f.run("--mutation", "off", "--continue", first.Run, "--base", fix)
	f.mustExit(res, 0)
	if !strings.Contains(res.stderr, "adopting 1 operator commit(s)") || !strings.Contains(res.stderr, "A operator-fix.txt") {
		t.Errorf("stderr does not show the adopted commit and file:\n%s", res.stderr)
	}
	second := f.report()
	if second.BaseSHA != fix {
		t.Errorf("second run base %s, want the operator commit %s", second.BaseSHA, fix)
	}
	tree := git(t, f.project, "ls-tree", "--name-only", second.IntegrationSHA)
	for _, name := range []string{"operator-fix.txt", "fake-1.a.txt", "fake-2.b.txt", "fake-3.a.txt"} {
		if !strings.Contains(tree, name) {
			t.Errorf("integration tree lacks %s:\n%s", name, tree)
		}
	}
	b, err := os.ReadFile(filepath.Join(f.state, "runs", second.Run, "subset.json"))
	if err != nil || !strings.Contains(string(b), `"base": "`+fix) || !strings.Contains(string(b), `"recorded_base": "`+first.IntegrationSHA) {
		t.Errorf("subset.json does not record the adopted base: %s %v", b, err)
	}
	// The first run's record is untouched.
	st := f.store()
	defer st.Close()
	rr, err := st.GetRun(context.Background(), first.Run)
	if err != nil || rr.IntegrationSHA != first.IntegrationSHA || rr.BaseSHA != first.BaseSHA {
		t.Errorf("first run's record changed: %+v %v", rr, err)
	}
}

// TestRunE2EContinueChained: a --continue of a continuation run. The first
// run halts on 2.b; the second (--continue first) passes 2.b and fails 3.a;
// the third (--continue second) runs 3.a alone. 3.a's other deps passed in
// the first run, not the second: their work is in the base, so they are not
// demanded in --only.
func TestRunE2EContinueChained(t *testing.T) {
	f := runNewFix(t, "e2e-spec")
	runScenario(t, f.scn, "2.b", map[string][]map[string]any{"*": runCommitSteps("2.b", "BAD\n")})
	f.mustExit(f.run("--mutation", "off"), 1)
	first := f.report()

	runScenario(t, f.scn, "2.b", map[string][]map[string]any{"*": runCommitSteps("2.b", "ok\n")})
	runScenario(t, f.scn, "3.a", map[string][]map[string]any{"*": runCommitSteps("3.a", "BAD\n")})
	f.exec(nil, f.args("--mutation", "off", "--continue", first.Run)...)
	second := f.report()
	if second.Run == first.Run || second.Status != "halted" || runTask(t, second, "2.b").Status != "passed" {
		t.Fatalf("second run %s: %s, tasks %+v", second.Run, second.Status, second.Tasks)
	}

	runScenario(t, f.scn, "3.a", map[string][]map[string]any{"*": runCommitSteps("3.a", "ok\n")})
	res := f.run("--mutation", "off", "--continue", second.Run)
	f.mustExit(res, 0)
	if !strings.Contains(res.stderr, "continuing run "+second.Run+": tasks 3.a") {
		t.Errorf("stderr lacks the continuation line:\n%s", res.stderr)
	}
	third := f.report()
	if third.Status != "complete" || len(third.Tasks) != 1 || third.Tasks[0].ID != "3.a" {
		t.Fatalf("third run %s: %s, tasks %+v", third.Run, third.Status, third.Tasks)
	}
	if third.BaseSHA != second.IntegrationSHA {
		t.Errorf("third run base %s, want the second run's integration tip %s", third.BaseSHA, second.IntegrationSHA)
	}
	tree := git(t, f.project, "ls-tree", "--name-only", third.IntegrationSHA)
	for _, id := range []string{"1.a", "2.a", "2.b", "2.c", "3.a"} {
		if !strings.Contains(tree, "fake-"+id+".txt") {
			t.Errorf("integration tree lacks fake-%s.txt:\n%s", id, tree)
		}
	}
}
