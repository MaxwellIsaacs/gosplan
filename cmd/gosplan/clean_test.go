package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestCleanRemovesEndedWorktrees: after a complete run, `gosplan clean
// --dry-run` lists its worktrees and removes nothing; `clean --ended`
// removes them (git no longer lists them) while the task branches,
// gosplan.db, events.jsonl and report.json stay; a run whose lock is held
// is refused.
func TestCleanRemovesEndedWorktrees(t *testing.T) {
	f := runNewFix(t, "e2e-spec")
	f.mustExit(f.run("--mutation", "off"), 0)
	run := f.runID()
	wtRoot := filepath.Join(f.state, "worktrees", run)
	if _, err := os.Stat(filepath.Join(wtRoot, "1.a")); err != nil {
		t.Fatalf("no worktree after the run: %v", err)
	}
	if !strings.Contains(git(t, f.project, "worktree", "list"), wtRoot) {
		t.Fatal("git does not list the task worktrees")
	}

	clean := func(args ...string) runResult {
		return f.exec(nil, append([]string{"clean", "--state-dir", f.state}, args...)...)
	}
	if res := clean(); res.code != exitError {
		t.Errorf("clean without --run/--ended: exit %d", res.code)
	}
	res := clean("--ended", "--dry-run")
	if res.code != exitPass || !strings.Contains(res.stdout, "run "+run+" (complete): would remove 5 worktree(s)") {
		t.Fatalf("dry run: exit %d\n%s%s", res.code, res.stdout, res.stderr)
	}
	if _, err := os.Stat(filepath.Join(wtRoot, "1.a")); err != nil {
		t.Fatal("dry run removed a worktree")
	}

	// A held lock means a live gosplan run: refuse.
	lockf, err := os.OpenFile(filepath.Join(f.state, "runs", run, "lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lockf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	res = clean("--run", run)
	if res.code != exitFail || !strings.Contains(res.stdout, "refused") || !strings.Contains(res.stdout, "in use by another gosplan run") {
		t.Fatalf("locked run: exit %d\n%s", res.code, res.stdout)
	}
	if _, err := os.Stat(filepath.Join(wtRoot, "1.a")); err != nil {
		t.Fatal("a refused clean removed a worktree")
	}
	lockf.Close()

	res = clean("--ended")
	if res.code != exitPass || !strings.Contains(res.stdout, "removed 5 worktree(s)") {
		t.Fatalf("clean: exit %d\n%s%s", res.code, res.stdout, res.stderr)
	}
	if _, err := os.Stat(wtRoot); !os.IsNotExist(err) {
		t.Fatalf("worktree root still there: %v", err)
	}
	if strings.Contains(git(t, f.project, "worktree", "list"), wtRoot) {
		t.Fatal("git still lists the removed worktrees")
	}
	if b := git(t, f.project, "branch", "--list", "gosplan/"+run+"/*"); strings.Count(b, "gosplan/") != 6 {
		t.Fatalf("branches must be kept (5 tasks + integration), got:\n%s", b)
	}
	for _, p := range []string{"gosplan.db", "runs/" + run + "/events.jsonl", "runs/" + run + "/report.json"} {
		if _, err := os.Stat(filepath.Join(f.state, p)); err != nil {
			t.Errorf("%s removed: %v", p, err)
		}
	}
	// A second clean is a no-op.
	if res := clean("--ended"); res.code != exitPass || !strings.Contains(res.stdout, "no worktrees") {
		t.Fatalf("second clean: exit %d\n%s", res.code, res.stdout)
	}
	// The run can still be continued: its branches are intact.
	if st := f.exec(nil, "status", "--state-dir", f.state, "--run", run); st.code != exitPass {
		t.Fatalf("status after clean: exit %d\n%s", st.code, st.stderr)
	}
}
