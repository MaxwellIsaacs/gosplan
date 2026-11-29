package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// staleFix runs the e2e spec to a halt (2.b fails, 3.a abandoned), then
// rewrites the run row as a crashed orchestrator leaves it: status running,
// no finish time, started long ago. The lock file the run took is left in
// place, free (its holder is gone).
func staleFix(t *testing.T) (*runFix, string) {
	t.Helper()
	f := runNewFix(t, "e2e-spec")
	runScenario(t, f.scn, "2.b", map[string][]map[string]any{"*": runCommitSteps("2.b", "BAD\n")})
	f.mustExit(f.run("--mutation", "off"), 1)
	first := f.report()
	if first.Status != "halted" {
		t.Fatalf("first run: %s", first.Status)
	}
	st, err := state.Open(filepath.Join(f.state, "gosplan.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.DB().Exec(`UPDATE runs SET status = 'running', finished_at = NULL, started_at = '2020-01-01T00:00:00Z' WHERE id = ?`, first.Run); err != nil {
		t.Fatal(err)
	}
	runScenario(t, f.scn, "2.b", map[string][]map[string]any{"*": runCommitSteps("2.b", "ok\n")})
	return f, first.Run
}

func runStatus(t *testing.T, f *runFix, run string) string {
	t.Helper()
	rr, err := f.store().GetRun(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	return rr.Status
}

// TestRunE2EContinueStaleRun: a run row left running with no orchestrator
// (the lock is free) is flagged by status and by the dry-run preflight;
// --continue says so, marks it halted (orchestrator_dead) and runs on.
func TestRunE2EContinueStaleRun(t *testing.T) {
	f, run := staleFix(t)

	res := f.exec(nil, "status", "--state-dir", f.state, "--run", run)
	if !strings.Contains(res.stdout, "running (stale: orchestrator gone; --continue marks it halted)") {
		t.Errorf("status does not show the run as stale:\n%s", res.stdout)
	}
	if res := f.exec(nil, "status", "--state-dir", f.state, "--run", run, "--json"); !strings.Contains(res.stdout, `"stale": true`) {
		t.Errorf("status --json lacks stale: true:\n%s", res.stdout)
	}
	res = f.exec(nil, "run", "--dry-run", "--spec", f.spec, "--project", f.project, "--state-dir", f.state, "--claude", f.bins.fake, "--continue", run)
	if !strings.Contains(res.stdout, "the real run marks it halted (orchestrator_dead)") || strings.Contains(res.stdout, "FAIL: --on-run") {
		t.Errorf("dry-run --continue of a stale run:\n%s", res.stdout)
	}
	res = f.exec(nil, "run", "--dry-run", "--spec", f.spec, "--project", f.project, "--state-dir", f.state, "--claude", f.bins.fake)
	if !strings.Contains(res.stdout, "stale run "+run+": marked running but its orchestrator is gone; gosplan run --continue "+run+" marks it halted and reruns what did not pass") {
		t.Errorf("dry-run preflight does not note the stale run:\n%s", res.stdout)
	}
	if got := runStatus(t, f, run); got != "running" {
		t.Fatalf("dry-run and status changed the run: %s", got)
	}

	res = f.run("--mutation", "off", "--continue", run)
	f.mustExit(res, 0)
	if !strings.Contains(res.stderr, "run "+run+" is marked running but its orchestrator is gone (lock ") ||
		!strings.Contains(res.stderr, "is free): marking it halted (orchestrator_dead)") {
		t.Errorf("stderr lacks the stale line:\n%s", res.stderr)
	}
	if !strings.Contains(res.stderr, "continuing run "+run+": tasks 2.b 3.a") {
		t.Errorf("the continuation did not run 2.b and 3.a:\n%s", res.stderr)
	}
	if got := runStatus(t, f, run); got != "halted" {
		t.Errorf("stale run is %s, want halted", got)
	}
	ev, err := os.ReadFile(filepath.Join(f.state, "runs", run, "events.jsonl"))
	if err != nil || !strings.Contains(string(ev), `"reason":"orchestrator_dead"`) {
		t.Errorf("events.jsonl lacks the orchestrator_dead run_finished: %v\n%s", err, ev)
	}
	if r := f.report(); r.Run == run || r.Status != "complete" {
		t.Errorf("continuation run %s: %s", r.Run, r.Status)
	}
}

// TestRunE2EContinueStaleRunDirGone: the run directory (and its lock) was
// deleted; the row alone still counts as dead.
func TestRunE2EContinueStaleRunDirGone(t *testing.T) {
	f, run := staleFix(t)
	if err := os.RemoveAll(filepath.Join(f.state, "runs", run)); err != nil {
		t.Fatal(err)
	}
	res := f.run("--mutation", "off", "--continue", run)
	f.mustExit(res, 0)
	if !strings.Contains(res.stderr, "marking it halted (orchestrator_dead)") {
		t.Errorf("stderr lacks the stale line:\n%s", res.stderr)
	}
	if got := runStatus(t, f, run); got != "halted" {
		t.Errorf("stale run is %s, want halted", got)
	}
}

// TestRunE2EContinueLiveRunRefused: while another process holds the run
// lock the run is alive: --continue refuses and the row is untouched.
func TestRunE2EContinueLiveRunRefused(t *testing.T) {
	f, run := staleFix(t)
	lock, err := os.OpenFile(filepath.Join(f.state, "runs", run, "lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	res := f.run("--mutation", "off", "--continue", run)
	if res.code != 2 || !strings.Contains(res.stderr, "--on-run "+run+" is still running") {
		t.Fatalf("live run: want exit 2 'still running', got %d\n%s", res.code, res.stderr)
	}
	if strings.Contains(res.stderr, "orchestrator is gone") {
		t.Errorf("a live run was called dead:\n%s", res.stderr)
	}
	if got := runStatus(t, f, run); got != "running" {
		t.Errorf("live run is %s, want running", got)
	}
	if res := f.exec(nil, "status", "--state-dir", f.state, "--run", run); strings.Contains(res.stdout, "stale") {
		t.Errorf("status calls a live run stale:\n%s", res.stdout)
	}
}

// TestRunE2EContinueRunDirGoneButLive: someone removed the run directory of
// a live orchestrator, which still holds its flock on the unlinked lock:
// it is alive, so --continue refuses, status does not call it stale, and the
// dry-run preflight fails like the real run would.
func TestRunE2EContinueRunDirGoneButLive(t *testing.T) {
	f, run := staleFix(t)
	runDir := filepath.Join(f.state, "runs", run)
	lock, err := os.OpenFile(filepath.Join(runDir, "lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(runDir); err != nil {
		t.Fatal(err)
	}
	res := f.run("--mutation", "off", "--continue", run)
	if res.code != 2 || !strings.Contains(res.stderr, "--on-run "+run+" is still running") || strings.Contains(res.stderr, "orchestrator is gone") {
		t.Fatalf("live run, dir removed: want exit 2 'still running', got %d\n%s", res.code, res.stderr)
	}
	if got := runStatus(t, f, run); got != "running" {
		t.Errorf("live run is %s, want running", got)
	}
	if res := f.exec(nil, "status", "--state-dir", f.state, "--run", run, "--json"); strings.Contains(res.stdout, `"stale": true`) {
		t.Errorf("status --json calls a live run stale:\n%s", res.stdout)
	}
	res = f.exec(nil, "run", "--dry-run", "--spec", f.spec, "--project", f.project, "--state-dir", f.state, "--claude", f.bins.fake, "--continue", run)
	if !strings.Contains(res.stdout, "FAIL: --on-run "+run+" is still running; resume it with --run "+run) {
		t.Errorf("dry-run does not fail on a live on-run:\n%s", res.stdout)
	}
}
