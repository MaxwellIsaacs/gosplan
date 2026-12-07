package runner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/driver"
	"github.com/MaxwellIsaacs/gosplan/internal/reconcile"
	"github.com/MaxwellIsaacs/gosplan/internal/spec"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// startingGrace covers the gap in Run between ImportRun (the row says
// running) and lockRun (the lock file exists): a run younger than this with
// no lock file is starting, not dead.
const startingGrace = 5 * time.Second

// lockPaths are the names a process's /proc/<pid>/fd link to the run lock
// by: the path (as given and with symlinks resolved) and, once the run
// directory is removed, either with " (deleted)".
func lockPaths(lock string) []string {
	ps := []string{lock}
	rest, dir := "", filepath.Dir(lock)
	for {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			ps = append(ps, filepath.Join(r, rest, filepath.Base(lock)))
			break
		}
		if parent := filepath.Dir(dir); parent == dir {
			break
		} else {
			rest, dir = filepath.Join(filepath.Base(dir), rest), parent
		}
	}
	for _, p := range ps {
		ps = append(ps, p+" (deleted)")
	}
	return ps
}

// fdHolders reports whether another process of this user has the lock file
// open (also after the file was removed: the holder keeps its flock on the
// unlinked inode). usable is false when /proc cannot be read.
func fdHolders(lock string) (held, usable bool) {
	want := map[string]bool{}
	for _, p := range lockPaths(lock) {
		want[p] = true
	}
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return false, false
	}
	self := fmt.Sprint(os.Getpid())
	seen := false
	for _, pe := range procs {
		if pe.Name() == self || pe.Name() == "" || pe.Name()[0] < '0' || pe.Name()[0] > '9' {
			continue
		}
		fds, err := os.ReadDir("/proc/" + pe.Name() + "/fd")
		if err != nil {
			continue // gone, or not ours
		}
		seen = true
		for _, fd := range fds {
			if t, err := os.Readlink("/proc/" + pe.Name() + "/fd/" + fd.Name()); err == nil && want[t] {
				return true, true
			}
		}
	}
	return false, seen
}

// procLocksHeld reports whether /proc/locks has a FLOCK on lock's inode
// ("N: FLOCK  ADVISORY  WRITE pid maj:min:inode 0 EOF"). usable is false
// when it cannot say (no file, unreadable /proc/locks).
func procLocksHeld(lock string) (held, usable bool) {
	fi, err := os.Stat(lock)
	if err != nil {
		return false, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	b, err := os.ReadFile("/proc/locks")
	if !ok || err != nil {
		return false, false
	}
	dev := uint64(st.Dev)
	maj, min := (dev>>8)&0xfff|(dev>>32)&^0xfff, dev&0xff|(dev>>12)&^0xff
	want := fmt.Sprintf("%02x:%02x:%d", maj, min, st.Ino)
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 6 && f[1] == "FLOCK" && f[5] == want {
			return true, true
		}
	}
	return false, len(b) > 0
}

// tryRunLock is the --continue probe: it really takes <runDir>/lock and,
// when that works, keeps it until release, so nobody can start the run
// between the probe and the caller's write. dead is false when another
// process holds the lock. With no lock file the run directory was removed,
// which does not stop a live orchestrator (its flock lives on the unlinked
// inode): it is dead only if no process has the file open, and an unreadable
// /proc counts as alive.
func tryRunLock(runDir string) (dead bool, release func(), path string, err error) {
	path = filepath.Join(runDir, "lock")
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		held, usable := fdHolders(path)
		return usable && !held, func() {}, path, nil
	}
	if err != nil {
		return false, nil, path, fmt.Errorf("run lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return false, nil, path, nil
		}
		return false, nil, path, fmt.Errorf("run lock %s: %w", path, err)
	}
	return true, func() { f.Close() }, path, nil
}

// orchestratorAlive is the read-only probe (status, preflight, dry-run). It
// never takes the flock, which would make an orchestrator starting at that
// instant fail "in use": it reads /proc/locks for a FLOCK on the lock's
// inode, then looks for an open fd on it, and only if /proc tells nothing
// does it fall back to a momentary flock. When it cannot tell it says alive.
func orchestratorAlive(runDir string) bool {
	lock := filepath.Join(runDir, "lock")
	if _, err := os.Stat(lock); err != nil {
		held, usable := fdHolders(lock)
		return held || !usable
	}
	lheld, lusable := procLocksHeld(lock)
	fheld, fusable := fdHolders(lock)
	if lheld || fheld {
		return true
	}
	if lusable || fusable {
		return false
	}
	dead, release, _, err := tryRunLock(runDir)
	if err != nil || !dead {
		return true
	}
	release()
	return false
}

// StaleRun reports whether rr is marked running although its orchestrator
// is gone (read-only probe), and the lock path it probed.
func StaleRun(stateDir string, rr state.RunRow) (bool, string) {
	if rr.Status != core.RunRunning {
		return false, ""
	}
	runDir := filepath.Join(stateDir, "runs", rr.ID)
	lock := filepath.Join(runDir, "lock")
	if _, err := os.Stat(lock); errors.Is(err, os.ErrNotExist) && time.Since(rr.StartedAt) < startingGrace {
		return false, lock
	}
	return !orchestratorAlive(runDir), lock
}

// haltStale is the --continue / --on-run entry: when the on-run is marked
// running but its orchestrator is gone, it reaps the run's verified leased
// workers and marks the run halted (orchestrator_dead), so loadOnRun then
// treats it as any halted run. A live orchestrator, any other status or an
// unknown run is left alone (loadOnRun gives the usual answer).
func haltStale(ctx context.Context, opt Options, store *state.Store) error {
	rr, err := store.GetRun(ctx, opt.OnRun)
	if err != nil || rr.Project != opt.Project || rr.Status != core.RunRunning {
		return nil
	}
	runDir := filepath.Join(opt.StateDir, "runs", rr.ID)
	lock := filepath.Join(runDir, "lock")
	if _, err := os.Stat(lock); errors.Is(err, os.ErrNotExist) && time.Since(rr.StartedAt) < startingGrace {
		return nil
	}
	// The lock stays held while the run is marked, so a concurrent resume
	// cannot take it in between.
	dead, release, _, err := tryRunLock(runDir)
	if err != nil || !dead {
		return nil
	}
	defer release()
	fmt.Fprintf(opt.Stderr, "gosplan run: run %s is marked running but its orchestrator is gone (lock %s is free): marking it halted (%s)\n",
		rr.ID, lock, reconcile.ReasonOrchestratorDead)
	reapWorkers(ctx, opt, store, rr.ID)
	now := store.Now()
	if err := store.Immediate(ctx, func(tx *sql.Tx) error {
		return state.FinishRun(tx, now, rr.ID, core.RunHalted, reconcile.ReasonOrchestratorDead)
	}); err != nil {
		return fmt.Errorf("mark stale run %s halted: %w", rr.ID, err)
	}
	// The log is only flushed when the run directory survived; otherwise the
	// event stays in the outbox.
	if _, err := os.Stat(runDir); err == nil {
		if _, err := store.FlushEvents(ctx, rr.ID, filepath.Join(runDir, "events.jsonl")); err != nil {
			fmt.Fprintf(opt.Stderr, "gosplan run: warning: flush events of run %s: %v\n", rr.ID, err)
		}
	}
	return nil
}

// reapWorkers kills the dead orchestrator's leased workers under the same
// identity rules a resume uses (driver.KillVerified: /proc start time or
// nonce must match the lease). Processes that still carry one of the run's
// nonces afterwards are not lease-verified, so they are listed, not killed.
func reapWorkers(ctx context.Context, opt Options, store *state.Store, run string) {
	leases, err := store.Leases(ctx, run)
	if err != nil {
		fmt.Fprintf(opt.Stderr, "gosplan run: WARNING: cannot read run %s's leases to reap its workers: %v\n", run, err)
		return
	}
	var killed []string
	for _, l := range leases {
		for _, p := range driver.KillVerified(l.PID, l.PGID, l.StartTime, l.Nonce, run) {
			killed = append(killed, fmt.Sprintf("%s:%d", l.Task, p))
		}
	}
	if len(killed) > 0 {
		fmt.Fprintf(opt.Stderr, "gosplan run: reaped %d leased worker process(es) of run %s (task:pid): %s\n", len(killed), run, strings.Join(killed, " "))
	}
	var left []int
	for pid := range driver.NonceHolders(run + ".") {
		if driver.Alive(pid) {
			left = append(left, pid)
		}
	}
	if len(left) > 0 {
		sort.Ints(left)
		fmt.Fprintf(opt.Stderr, "gosplan run: WARNING: pid(s) %v still carry run %s's attempt nonce but match no verified lease; not killed (check them, kill by hand if they are its workers)\n", left, run)
	}
}

// staleRuns lists the project's other runs (not the one being resumed) that
// are marked running although their orchestrator is gone. It opens the
// state db read-only, only if it exists, so a dry-run creates nothing.
func staleRuns(ctx context.Context, opt Options) (notes []string) {
	db := filepath.Join(opt.StateDir, "gosplan.db")
	if _, err := os.Stat(db); err != nil {
		return nil
	}
	store, err := state.OpenReadOnly(db)
	if err != nil {
		return nil
	}
	defer store.Close()
	runs, err := store.RunsByStatus(ctx, opt.Project, core.RunRunning)
	if err != nil {
		return nil
	}
	for _, rr := range runs {
		if rr.ID == opt.RunID {
			continue
		}
		if stale, _ := StaleRun(opt.StateDir, rr); stale {
			notes = append(notes, fmt.Sprintf("stale run %s: marked running but its orchestrator is gone; gosplan run --continue %s marks it halted and reruns what did not pass", rr.ID, rr.ID))
		}
	}
	return notes
}

// ContinuationSpec filters sp to the tasks a continuation of onRun would
// run: only if given, else every task that did not pass there. It is
// read-only (the state db is opened read-only) and accepts a run that is
// still running. skipped lists the dropped spec tasks in spec order. A
// missing db wraps os.ErrNotExist. project "" skips the project check.
func ContinuationSpec(ctx context.Context, stateDir, project string, sp *spec.Spec, onRun string, only []string) (*spec.Spec, []string, error) {
	store, err := openRO(stateDir)
	if err != nil {
		return nil, nil, err
	}
	defer store.Close()
	st, err := readOnRun(ctx, store, stateDir, project, onRun, false)
	if err != nil {
		return nil, nil, err
	}
	if len(only) == 0 {
		if only = st.notPassed; len(only) == 0 {
			return nil, nil, fmt.Errorf("--continue %s: every task passed; nothing to continue", onRun)
		}
	}
	out, err := filterSpec(sp, only, onRun, st.passed)
	if err != nil {
		return nil, nil, err
	}
	kept := map[string]bool{}
	for _, t := range out.Tasks {
		kept[t.ID] = true
	}
	var skipped []string
	for _, t := range sp.Tasks {
		if !kept[t.ID] {
			skipped = append(skipped, t.ID)
		}
	}
	return out, skipped, nil
}

// ContinuationBase is the commit a continuation of onRun builds on, for the
// read-only callers (lint, dry-run), which must not write git objects: the
// run's integration tip, or, for a run that halted before integrating, its
// recorded base with merged=false (the real run merges the passed heads in;
// that merge writes objects, so it is not done here).
func ContinuationBase(ctx context.Context, stateDir, project, onRun string) (base string, merged bool, err error) {
	store, err := openRO(stateDir)
	if err != nil {
		return "", false, err
	}
	defer store.Close()
	rr, err := store.GetRun(ctx, onRun)
	if err != nil {
		return "", false, fmt.Errorf("--on-run %s: %w", onRun, err)
	}
	if project != "" && rr.Project != project {
		return "", false, fmt.Errorf("--on-run %s belongs to project %s, not %s", onRun, rr.Project, project)
	}
	if rr.IntegrationSHA != "" {
		return rr.IntegrationSHA, true, nil
	}
	return rr.BaseSHA, false, nil
}

// UnmergedBaseNote is printed where ContinuationBase returned merged=false.
func UnmergedBaseNote(run string) string {
	return fmt.Sprintf("run %s halted before integration: its passed heads are not merged in a read-only check, so protected-test lint covers the run base only", run)
}

func openRO(stateDir string) (*state.Store, error) {
	db := filepath.Join(stateDir, "gosplan.db")
	if _, err := os.Stat(db); err != nil {
		return nil, fmt.Errorf("no state database at %s: %w", db, err)
	}
	return state.OpenReadOnly(db)
}

// dryContinuation narrows a dry-run preflight to what --continue / --on-run
// --only would run: it filters opt.spec the way Run does and returns the
// continuation base in place of base, so the lint sees the tasks and test
// files of the real run, not already-passed ones. It reads the state db
// read-only and writes no git objects; with no db, or on any error, it says
// so and keeps the full spec at base. --base wins over the continuation
// base, as in Run. problems are what the real run would refuse: an on-run
// whose orchestrator is alive.
func dryContinuation(ctx context.Context, opt *Options, w io.Writer, base string) (string, []string) {
	onRun, only := opt.OnRun, opt.Only
	if opt.Continue != "" {
		onRun, only = opt.Continue, nil
	}
	if onRun == "" || opt.spec == nil {
		return base, nil
	}
	var problems []string
	if store, err := openRO(opt.StateDir); err == nil {
		if rr, err := store.GetRun(ctx, onRun); err == nil && rr.Project == opt.Project && rr.Status == core.RunRunning {
			if stale, lock := StaleRun(opt.StateDir, rr); stale {
				fmt.Fprintf(w, "  continuation: run %s is marked running but its orchestrator is gone (lock %s is free): the real run marks it halted (%s) and continues\n",
					onRun, lock, reconcile.ReasonOrchestratorDead)
			} else {
				problems = append(problems, fmt.Sprintf("--on-run %s is still running; resume it with --run %s, or wait for it to end", onRun, onRun))
			}
		}
		store.Close()
	}
	sp, skipped, err := ContinuationSpec(ctx, opt.StateDir, opt.Project, opt.spec, onRun, only)
	if err != nil {
		note := err.Error()
		if errors.Is(err, os.ErrNotExist) {
			note = "no state database at " + filepath.Join(opt.StateDir, "gosplan.db")
		}
		fmt.Fprintf(w, "  continuation: %s: linting the full spec at %s\n", note, short(base))
		return base, problems
	}
	opt.spec = sp
	what := "passed task(s)"
	if len(only) > 0 {
		what = "task(s) outside --only"
	}
	fmt.Fprintf(w, "  continuation: skipped %d %s of run %s: %s\n", len(skipped), what, onRun, strings.Join(skipped, " "))
	if opt.BaseExplicit {
		return base, problems
	}
	cb, merged, err := ContinuationBase(ctx, opt.StateDir, opt.Project, onRun)
	if err != nil {
		fmt.Fprintf(w, "  continuation: base of run %s: %v: protected tests at %s\n", onRun, err, short(base))
		return base, problems
	}
	fmt.Fprintf(w, "  continuation: protected tests at run %s's continuation base %s\n", onRun, short(cb))
	if !merged {
		fmt.Fprintf(w, "  continuation: %s\n", UnmergedBaseNote(onRun))
	}
	return cb, problems
}
