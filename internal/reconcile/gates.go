package reconcile

// Merge gates and the tip gate (OPERATION_TOUCHSTONE). Every task is
// verified on its own base only, so two tasks that each pass can fail the
// gates once merged. The merge gate runs the project's [verify] commands on
// the base of a task with two or more deps before it is dispatched (a red
// base is its dependencies' fault: the task is blocked with no attempt);
// the tip gate runs them on the integration tip after the merges, and on a
// red tip bisects the merge sequence to the first merge that turns it red.
//
// A per-run, in-memory green set (trees of pass verdicts, trees a gate run
// found green, the run base's tree when preflight's base gates passed in
// this process) keeps a tree from being gated twice; a finished gate run is
// cached by tree for the rest of the run, red as well as green, and
// concurrent requests for one tree share one gate run.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/events"
	"github.com/MaxwellIsaacs/gosplan/internal/resources"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// Reasons of the merge and tip gates.
const (
	// ReasonTipGate halts a run whose integration tip fails the gates.
	ReasonTipGate = "tip_gate"
	// ReasonMergeGate prefixes the blocked_reason of a task whose merged
	// base fails the gates (the run is not halted by it).
	ReasonMergeGate = "merge_gate"
)

// gateDir is the directory of gate logs and records inside the run dir.
const gateDir = "merge-gates"

// GateRunner runs the project's verify gate commands on one commit.
type GateRunner interface {
	// Tree is the tree SHA of commit.
	Tree(ctx context.Context, commit string) (string, error)
	// Run runs every gate command once on commit. Failed names the red gates
	// (cmd:<name>); empty means green. err is an infrastructure failure
	// (export failed, sandbox did not start, interrupted): never red, never green.
	// rerun is set when an earlier run of the same gate run was red: a green
	// rerun is not a single clean pass, so it must not be written to the
	// verify cache, where a later `gosplan verify` (which runs each command
	// once) would take it as one.
	Run(ctx context.Context, commit, logTag, logDir string, rerun bool) (GateResult, error)
}

// GateResult is one run of every gate command on one commit.
type GateResult struct {
	Failed  []string
	Details []GateCommand
}

// GateCommand is one command of a gate run.
type GateCommand struct {
	Name       string `json:"name"`
	ExitCode   int    `json:"exit_code"`
	DurationMS int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out"`
	Log        string `json:"log,omitempty"`
	Cached     bool   `json:"cached,omitempty"` // a verify-cache hit: nothing ran
}

// gateWhy is why a tree was gated (recorded, never decides anything).
type gateWhy struct {
	Task      string   `json:"task,omitempty"`
	Deps      []string `json:"deps,omitempty"`
	TipPrefix *int     `json:"tip_prefix,omitempty"` // prefix k of the merge sequence
	TipMerges int      `json:"tip_merges,omitempty"` // n: the number of merges of the tip
}

// gateEntry is one gate run on a tree: up to 1+GateReruns runs of Run.
type gateEntry struct {
	commit, tree string
	ch           chan struct{} // closed when done
	done         bool
	failed       []string // red gates of the last run; empty = green
	runs         int      // runs of Run that finished
	err          error    // infrastructure failure: neither red nor green
	retryAt      time.Time
	waiters      map[string]bool // task ids to Add when done
	admKey       string          // the gate run's key in the admission table (admission.go)
}

func gateKey(tree string) string { return "gate/" + tree }

func (e *gateEntry) red() bool { return e.done && e.err == nil && len(e.failed) > 0 }

// tipRun is the tip gate (with its bisection) of one integration tip.
type tipRun struct {
	tip     string
	done    bool
	err     error
	retryAt time.Time
	out     tipOutcome
}

// tipOutcome is what the tip gate found.
type tipOutcome struct {
	green      bool
	baseFailed []string // the run base itself is red: nothing to blame
	heads, ids []string // what integrate merged, in order
	hi         int      // first red prefix (1-based count of merges)
	prev       string   // prefix hi-1: the last green merge
	failed     []string // red gates of prefix hi
}

// gateState is the run's gate bookkeeping. Lock order: r.mu before g.mu;
// nothing takes r.mu or stateMu while holding g.mu.
type gateState struct {
	mu         sync.Mutex
	entries    map[string]*gateEntry // tree -> gate run
	green      map[string]bool       // trees a gate run found green, and the run base's when RunBaseGreen
	seq        map[string]int        // tree -> last log dir number used
	waiting    map[string]string     // task id -> tree its merge gate waits for
	active     int                   // gate runs in flight (each holds a --max-parallel slot)
	errs       int                   // consecutive gate infrastructure errors in the run
	baseSeeded bool
	tip        *tipRun
}

func newGateState() *gateState {
	return &gateState{entries: map[string]*gateEntry{}, green: map[string]bool{}, seq: map[string]int{}, waiting: map[string]string{}}
}

// lookup (g.mu held) is the gate run of tree; an errored one whose retry
// is due is dropped, so the caller starts a new one.
func (g *gateState) lookup(tree string, now time.Time) *gateEntry {
	e := g.entries[tree]
	if e != nil && e.done && e.err != nil && !e.retryAt.After(now) {
		delete(g.entries, tree)
		return nil
	}
	return e
}

// gatesActive is the number of gate runs in flight.
func (r *Reconciler) gatesActive() int {
	g := r.gates
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.active
}

// gateHolds reports whether task id is waiting for its merge gate: a gate
// run in flight for its base's tree, or an infrastructure retry pending.
// liveness does not count such a task as ready but not dispatched.
func (r *Reconciler) gateHolds(id string) bool {
	g := r.gates
	g.mu.Lock()
	defer g.mu.Unlock()
	tree, ok := g.waiting[id]
	if !ok {
		return false
	}
	e := g.entries[tree]
	return e != nil && (!e.done || (e.err != nil && e.retryAt.After(r.cfg.Now())))
}

// seedRunBase puts the run base's tree in the green set once, when
// preflight's base gates passed on it in this process.
func (r *Reconciler) seedRunBase(ctx context.Context, snap *memState) {
	if !r.cfg.RunBaseGreen {
		return
	}
	g := r.gates
	g.mu.Lock()
	seeded := g.baseSeeded
	g.mu.Unlock()
	if seeded {
		return
	}
	tree, err := r.cfg.Gates.Tree(ctx, snap.run.BaseSHA)
	if err != nil {
		return // not seeded: the run base is gated if it is ever needed
	}
	g.mu.Lock()
	g.green[tree], g.baseSeeded = true, true
	g.mu.Unlock()
}

// treeGreen reports whether tree is in the green set: a tree a gate run
// found green, the run base's (RunBaseGreen), or the tree of a pass verdict
// this orchestrator recorded (the verifier ran the same commands on it).
func (r *Reconciler) treeGreen(snap *memState, tree string) bool {
	if tree == "" {
		return false
	}
	g := r.gates
	g.mu.Lock()
	ok := g.green[tree]
	g.mu.Unlock()
	if ok {
		return true
	}
	for _, v := range snap.verdicts {
		if v.result == "pass" && v.tree == tree {
			return true
		}
	}
	return false
}

// startGateLocked (g.mu held) registers a new gate run of tree and starts
// it in a goroutine under r.bg.
func (r *Reconciler) startGateLocked(ctx context.Context, commit, tree string, why gateWhy) *gateEntry {
	g := r.gates
	e := &gateEntry{commit: commit, tree: tree, ch: make(chan struct{}), waiters: map[string]bool{}, admKey: gateKey(tree)}
	g.entries[tree] = e
	g.active++
	r.bg.Add(1)
	go r.runGate(ctx, e, why)
	return e
}

// gateRecord is <RunDir>/merge-gates/<tree>.json: the inputs and result of
// one gate run.
type gateRecord struct {
	Commit string          `json:"commit"`
	Tree   string          `json:"tree"`
	Why    gateWhy         `json:"why"`
	Reruns int             `json:"reruns"` // GateReruns in force (a policy value)
	Runs   []gateRunRecord `json:"runs"`
	Result string          `json:"result"` // green | red | error
	Error  string          `json:"error,omitempty"`
}

type gateRunRecord struct {
	K        int           `json:"k"`
	LogDir   string        `json:"log_dir"`
	Failed   []string      `json:"failed"`
	Commands []GateCommand `json:"commands"`
	Error    string        `json:"error,omitempty"`
}

// runGate is one gate run: up to 1+GateReruns runs of Run, stopping at the
// first green; red every time is red. It changes no task state: it stores
// the result and Adds the waiting task keys and the run key.
func (r *Reconciler) runGate(ctx context.Context, e *gateEntry, why gateWhy) {
	defer r.bg.Done()
	g := r.gates
	reruns := max(r.cfg.GateReruns, 0)
	base := filepath.Join(r.cfg.RunDir, gateDir)
	rec := gateRecord{Commit: e.commit, Tree: e.tree, Why: why, Reruns: reruns}
	var failed []string
	var err error
	runs := 0
	for i := 0; i <= reruns; i++ {
		g.mu.Lock()
		g.seq[e.tree]++
		k := g.seq[e.tree]
		g.mu.Unlock()
		logDir := filepath.Join(base, e.tree, strconv.Itoa(k))
		res, rerr := r.cfg.Gates.Run(ctx, e.commit, fmt.Sprintf("%s-%d", short(e.tree), k), logDir, i > 0)
		r.harvest(filepath.Join(logDir, resources.PeaksFile)) // what this call wrote, once
		rr := gateRunRecord{K: k, LogDir: logDir, Failed: res.Failed, Commands: res.Details}
		if rerr != nil {
			rr.Error = rerr.Error()
			rec.Runs = append(rec.Runs, rr)
			err = rerr
			break
		}
		if rr.Failed == nil {
			rr.Failed = []string{}
		}
		rec.Runs = append(rec.Runs, rr)
		runs++
		failed = res.Failed
		if len(failed) == 0 {
			break
		}
	}
	switch {
	case err != nil:
		rec.Result, rec.Error = "error", err.Error()
	case len(failed) == 0:
		rec.Result = "green"
	default:
		rec.Result = "red"
	}
	writeGateRecord(filepath.Join(base, e.tree+".json"), rec)

	g.mu.Lock()
	e.done, e.failed, e.runs, e.err = true, failed, runs, err
	if err != nil {
		g.errs++
		e.retryAt = r.cfg.Now().Add(r.cfg.VerifyRetryDelay)
	} else {
		g.errs = 0
		if len(failed) == 0 {
			g.green[e.tree] = true
		}
	}
	g.active--
	waiters := make([]string, 0, len(e.waiters))
	for id := range e.waiters {
		waiters = append(waiters, id)
	}
	close(e.ch)
	g.mu.Unlock()
	r.release(e.admKey)
	r.admissionWake()
	for _, id := range waiters {
		r.queue.Add(taskKey(id))
	}
	r.queue.Add(runKey)
}

// writeGateRecord writes rec 0600 (best effort: the record explains a
// decision, it never makes one).
func writeGateRecord(path string, rec gateRecord) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return
	}
	_ = os.Chmod(tmp, 0o600)
	_ = os.Rename(tmp, path)
}

// mergeGate is the merge gate of t, a pending task with two or more deps,
// all passed, and a free slot. proceed means dispatch t now (its base's
// tree is green, or the base could not be computed: dispatch handles a
// merge conflict); otherwise res and err are the step's result.
func (r *Reconciler) mergeGate(ctx context.Context, snap *memState, t state.TaskRow) (proceed bool, res Result, err error) {
	base, err := r.computeBase(ctx, snap, t)
	if err != nil {
		return true, Result{}, nil // dispatch recomputes it and blocks on a conflict
	}
	tree, err := r.cfg.Gates.Tree(ctx, base)
	if err != nil {
		return false, Result{}, fmt.Errorf("merge gate: tree of %s: %w", short(base), err)
	}
	r.seedRunBase(ctx, snap)
	g := r.gates
	if r.treeGreen(snap, tree) {
		g.mu.Lock()
		delete(g.waiting, t.ID)
		g.mu.Unlock()
		return true, Result{}, nil
	}
	wait := Result{RequeueAfter: pollInterval}
	g.mu.Lock()
	e := g.lookup(tree, r.cfg.Now())
	switch {
	case e == nil:
		// A gate run holds a slot: re-check under g.mu, so two keys cannot
		// both take the last one.
		if r.slotsUsed(snap)+g.active >= r.cfg.MaxParallel {
			g.mu.Unlock()
			return false, wait, nil
		}
		if w, held := r.parkGate(stopsGates, r.cfg.Now()); held { // parkGate takes only the park table's leaf lock
			g.mu.Unlock()
			return false, Result{RequeueAfter: w}, nil
		}
		// Admission (verify slot, runs alone, memory) reads a file: not
		// under g.mu. What it decided is re-checked after.
		g.mu.Unlock()
		ar := r.admit(startReq{kind: startGate, task: t.ID, key: gateKey(tree)})
		if !ar.ok {
			r.adm.setWait(startGate, t.ID, true) // waiting for gate admission: not stuck
			return false, wait, r.memParkSync(ctx)
		}
		g.mu.Lock()
		if g.lookup(tree, r.cfg.Now()) != nil || r.slotsUsed(snap)+g.active >= r.cfg.MaxParallel {
			g.mu.Unlock()
			r.release(gateKey(tree))
			return false, wait, nil
		}
		e = r.startGateLocked(ctx, base, tree, gateWhy{Task: t.ID, Deps: append([]string{}, t.Deps...)})
		e.waiters[t.ID] = true
		g.waiting[t.ID] = tree
		g.mu.Unlock()
		r.adm.setWait(startGate, t.ID, false)
		return false, wait, r.memParkSync(ctx)
	case !e.done:
		e.waiters[t.ID] = true
		g.waiting[t.ID] = tree
		g.mu.Unlock()
		return false, wait, nil
	case e.err != nil:
		g.waiting[t.ID] = tree
		errs, gerr := g.errs, e.err
		g.mu.Unlock()
		if errs >= r.cfg.MaxVerifyErrors {
			r.halt(ctx, fmt.Sprintf("%s: merge gate: %s", ReasonVerifierError, firstLine(gerr.Error())))
			return false, Result{}, errHalted
		}
		return false, wait, nil
	case e.red():
		failed, runs := append([]string{}, e.failed...), e.runs
		delete(g.waiting, t.ID)
		g.mu.Unlock()
		return false, Result{}, r.blockMergeGate(ctx, snap, t, base, tree, failed, runs)
	default: // green (already in the green set)
		delete(g.waiting, t.ID)
		g.mu.Unlock()
		return true, Result{}, nil
	}
}

// blockMergeGate blocks t (pending -> blocked) because its merged base is
// red. No attempt row, no worker: the fault is its dependencies'.
func (r *Reconciler) blockMergeGate(ctx context.Context, snap *memState, t state.TaskRow, base, tree string, failed []string, runs int) error {
	reason := truncate(fmt.Sprintf("%s: base of %s merging %s (%s) fails %s in %d run(s); log: %s",
		ReasonMergeGate, t.ID, strings.Join(t.Deps, ", "), short(base), strings.Join(failed, ", "), runs,
		filepath.Join(r.cfg.RunDir, gateDir, tree)))
	err := r.apply(ctx, func(x *txn) error {
		if err := x.transition(t.ID, core.StatusPending, core.StatusBlocked, reason); err != nil {
			return err
		}
		return x.update(t.ID, state.TaskUpdate{BlockedReason: &reason})
	})
	if err != nil {
		return err
	}
	r.addPending(snap, t.ID)
	return r.afterStep(ctx)
}

// gateBlocking gates commit (tree not green) through the shared per-tree
// gate runs and waits for the result: the red gates, or an infrastructure
// error (also when an earlier run of the tree failed and its retry is not
// due yet).
func (r *Reconciler) gateBlocking(ctx context.Context, commit, tree string, why gateWhy) ([]string, error) {
	g := r.gates
	g.mu.Lock()
	e := g.lookup(tree, r.cfg.Now())
	for e == nil {
		_, held := r.parkGate(stopsGates, r.cfg.Now())
		admitted := false
		if !held {
			// Admission reads a file: not under g.mu.
			g.mu.Unlock()
			admitted = r.admit(startReq{kind: startGate, key: gateKey(tree)}).ok
			if !admitted {
				_ = r.memParkSync(ctx)
			}
			g.mu.Lock()
			if e = g.lookup(tree, r.cfg.Now()); e != nil {
				if admitted {
					r.release(gateKey(tree)) // someone else started this tree meanwhile
				}
				break
			}
			if admitted {
				e = r.startGateLocked(ctx, commit, tree, why)
				break
			}
		}
		// A park or admission stops this gate run: wait without holding g.mu.
		g.mu.Unlock()
		select {
		case <-time.After(pollInterval):
		case <-ctx.Done():
			r.forget(gateKey(tree))
			_ = r.memParkSync(ctx)
			return nil, fmt.Errorf("interrupted: %w", ctx.Err())
		}
		g.mu.Lock()
		e = g.lookup(tree, r.cfg.Now())
	}
	g.mu.Unlock()
	select {
	case <-e.ch:
	case <-ctx.Done():
		return nil, fmt.Errorf("interrupted: %w", ctx.Err())
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), e.failed...), e.err
}

// gateRunError is an infrastructure failure of a gate run during the tip
// gate's bisection; runGate has already counted it in gateState.errs.
type gateRunError struct{ err error }

func (e *gateRunError) Error() string { return e.err.Error() }
func (e *gateRunError) Unwrap() error { return e.err }

// passedSeq is the merge sequence integrate used: the passed tasks in
// (tier, id) order with their verified heads.
func passedSeq(snap *memState) (heads, ids []string) {
	for _, t := range snap.rows() {
		if t.Status != core.StatusPassed {
			continue
		}
		heads, ids = append(heads, snap.verdicts[t.ID].head), append(ids, t.ID)
	}
	return heads, ids
}

// tipBusy reports whether a tip gate is running: the run key then waits
// without integrating again.
func (r *Reconciler) tipBusy() bool {
	g := r.gates
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.tip != nil && !g.tip.done
}

// tipBlock is the culprit of a red integration tip: blocked in the final
// apply, its merge and every later one left out of the branch.
type tipBlock struct {
	task, head, prev string
	failed           []string
	notIntegrated    []string
}

func (b *tipBlock) blockedReason() string {
	return fmt.Sprintf("%s: merging %s (head %s) onto %s turns %s red; not integrated: %s",
		ReasonTipGate, b.task, short(b.head), short(b.prev), strings.Join(b.failed, ", "), strings.Join(b.notIntegrated, ", "))
}

func (b *tipBlock) runReason() string {
	return fmt.Sprintf("%s: task %s (head %s) turns %s red on the integration tip; not integrated: %s",
		ReasonTipGate, b.task, short(b.head), strings.Join(b.failed, ", "), strings.Join(b.notIntegrated, ", "))
}

// apply (inside the final apply) blocks the culprit, as the integration
// conflict path does.
func (b *tipBlock) apply(x *txn) error {
	why := truncate(b.blockedReason())
	if err := x.transition(b.task, core.StatusPassed, core.StatusBlocked, why); err != nil {
		return err
	}
	if err := x.update(b.task, state.TaskUpdate{BlockedReason: &why}); err != nil {
		return err
	}
	return state.AppendEvent(x.tx, x.now, x.run, b.task, events.Blocker, events.BlockerData{Reason: why})
}

// tipGate is the tip gate of tip (integrated, no conflict). wait: it is
// running (the run key polls). A nil tipBlock with nil error and !wait:
// green, finish as before. A tipBlock: the branch has been moved back to
// the last green merge; the caller blocks the culprit and halts the run.
func (r *Reconciler) tipGate(ctx context.Context, snap *memState, tip string) (tb *tipBlock, wait bool, err error) {
	g := r.gates
	now := r.cfg.Now()
	g.mu.Lock()
	tr := g.tip
	if tr != nil && tr.tip != tip {
		tr, g.tip = nil, nil
	}
	g.mu.Unlock()
	if tr == nil {
		r.seedRunBase(ctx, snap)
		tree, err := r.cfg.Gates.Tree(ctx, tip)
		if err != nil {
			return nil, false, fmt.Errorf("tip gate: tree of %s: %w", short(tip), err)
		}
		if r.treeGreen(snap, tree) {
			return nil, false, nil
		}
	}
	g.mu.Lock()
	switch {
	case tr == nil, tr.done && tr.err != nil && !tr.retryAt.After(now):
		if tr != nil && g.errs >= r.cfg.MaxVerifyErrors {
			gerr := tr.err
			g.mu.Unlock()
			r.halt(ctx, fmt.Sprintf("%s: tip gate: %s", ReasonVerifierError, firstLine(gerr.Error())))
			return nil, false, errHalted
		}
		tr = &tipRun{tip: tip}
		g.tip = tr
		r.bg.Add(1)
		go r.runTip(ctx, tr, snap)
		g.mu.Unlock()
		return nil, true, nil
	case !tr.done:
		g.mu.Unlock()
		return nil, true, nil
	case tr.err != nil:
		errs, gerr := g.errs, tr.err
		g.mu.Unlock()
		if errs >= r.cfg.MaxVerifyErrors {
			r.halt(ctx, fmt.Sprintf("%s: tip gate: %s", ReasonVerifierError, firstLine(gerr.Error())))
			return nil, false, errHalted
		}
		return nil, true, nil
	}
	out := tr.out
	g.mu.Unlock()
	switch {
	case out.green:
		return nil, false, nil
	case out.baseFailed != nil:
		r.halt(ctx, fmt.Sprintf("%s: the run base fails %s; no merge to blame", ReasonTipGate, strings.Join(out.baseFailed, ", ")))
		return nil, false, errHalted
	}
	// Move the branch back to the last green merge (Integrate sets it
	// unconditionally) and check it is there.
	branch := r.cfg.IntegrationBranch
	keep := out.heads[:out.hi-1]
	if _, err := r.cfg.Workspace.Integrate(ctx, r.cfg.Project, branch, snap.run.BaseSHA, keep); err != nil {
		r.halt(ctx, fmt.Sprintf("%s: integrating %s back to its last green merge: %v", ReasonIntegrationFailed, branch, err))
		return nil, false, errHalted
	}
	got, err := r.cfg.Workspace.Head(ctx, r.cfg.Project, branch)
	if err != nil {
		return nil, false, err
	}
	if got != out.prev {
		r.halt(ctx, fmt.Sprintf("%s: tip gate: branch %s is at %s after moving it back, the last green merge is %s",
			ReasonInconsistent, branch, got, out.prev))
		return nil, false, errHalted
	}
	c := out.hi - 1
	return &tipBlock{task: out.ids[c], head: out.heads[c], prev: out.prev, failed: out.failed,
		notIntegrated: append([]string{}, out.ids[c:]...)}, false, nil
}

// runTip runs the tip gate and, on a red tip, the bisection, then stores
// the outcome and Adds the run key.
func (r *Reconciler) runTip(ctx context.Context, tr *tipRun, snap *memState) {
	defer r.bg.Done()
	out, err := r.bisectTip(ctx, snap, tr.tip)
	g := r.gates
	g.mu.Lock()
	tr.done, tr.out, tr.err = true, out, err
	if err != nil {
		tr.retryAt = r.cfg.Now().Add(r.cfg.VerifyRetryDelay)
		// A failed gate run already counted itself (runGate); a tree or
		// prefix that could not be computed did not, and without this a
		// persistent git error would retry the tip gate forever.
		var gre *gateRunError
		if !errors.As(err, &gre) {
			g.errs++
		}
	}
	g.mu.Unlock()
	r.queue.Add(runKey)
}

// bisectTip gates the tip (prefix n of the merge sequence) and, when it is
// red, finds the first red prefix: prefix 0 (the run base) must be green
// (from the green set, or gated); then binary search keeping lo green and
// hi red until hi == lo+1. The culprit is ids[hi-1].
func (r *Reconciler) bisectTip(ctx context.Context, snap *memState, tip string) (tipOutcome, error) {
	heads, ids := passedSeq(snap)
	n := len(heads)
	out := tipOutcome{heads: heads, ids: ids}
	runBase := snap.run.BaseSHA
	prefix := func(k int) (string, error) {
		switch k {
		case 0:
			return runBase, nil
		case n:
			return tip, nil
		}
		return r.base.ComputeBase(ctx, r.cfg.Project, runBase, heads[:k])
	}
	gate := func(k int) (string, []string, error) {
		commit, err := prefix(k)
		if err != nil {
			return "", nil, err
		}
		tree, err := r.cfg.Gates.Tree(ctx, commit)
		if err != nil {
			return "", nil, err
		}
		if r.treeGreen(snap, tree) {
			return commit, nil, nil
		}
		kk := k
		failed, err := r.gateBlocking(ctx, commit, tree, gateWhy{TipPrefix: &kk, TipMerges: n})
		if err != nil {
			return commit, nil, &gateRunError{err}
		}
		return commit, failed, nil
	}
	_, failed, err := gate(n)
	if err != nil {
		return out, err
	}
	if len(failed) == 0 {
		out.green = true
		return out, nil
	}
	lo, hi := 0, n
	prev, bf, err := gate(0)
	if err != nil {
		return out, err
	}
	if len(bf) > 0 {
		out.baseFailed = bf
		return out, nil
	}
	for hi > lo+1 {
		mid := (lo + hi) / 2
		c, f, err := gate(mid)
		if err != nil {
			return out, err
		}
		if len(f) > 0 {
			hi, failed = mid, f
		} else {
			lo, prev = mid, c
		}
	}
	out.hi, out.prev, out.failed = hi, prev, failed
	return out, nil
}
