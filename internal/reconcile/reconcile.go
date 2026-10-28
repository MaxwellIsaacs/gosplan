// Package reconcile is the level-triggered reconciler behind `nr run`
// (spec.md §7). Each Reconcile call reads the current SQLite rows plus the
// in-memory table of live worker handles and in-flight verifies, and takes at
// most one step toward "every task passed". Process exits, verifier
// completions and timers only Add keys to the client-go workqueue; they never
// change state themselves.
//
// The verdict comes only from core.Verifier. Nothing here reads a file in a
// task worktree.
package reconcile

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"k8s.io/client-go/util/workqueue"

	"forgejo.local/max/nightrunner/internal/core"
	"forgejo.local/max/nightrunner/internal/driver"
	"forgejo.local/max/nightrunner/internal/events"
	"forgejo.local/max/nightrunner/internal/spec"
	"forgejo.local/max/nightrunner/internal/state"
	"forgejo.local/max/nightrunner/internal/streamjson"
)

// Config wires a Reconciler. Zero durations and counts take the defaults
// documented on each field.
type Config struct {
	Run              string
	Project          string                    // absolute
	WorktreeRoot     string                    // <state>/worktrees
	RunDir           string                    // <state>/runs/<run>
	MaxParallel      int                       // default 3
	MaxAttempts      int                       // default 3
	StallTimeout     time.Duration             // default core.StallTimeout
	LeaseCheck       time.Duration             // default 15s
	VerifyRetryDelay time.Duration             // default 30s
	RetryDelay       func(n int) time.Duration // default core.RetryDelay
	Workers          int                       // queue workers, default 2

	Store     *state.Store
	Launcher  core.Launcher
	Verifier  core.Verifier
	Workspace core.Workspace
	// BuildLaunch turns a task + attempt into argv/env (5.a supplies the real
	// claude argv). Prompt text comes from BuildPrompt. The reconciler
	// overrides Ref and StreamPath, and fills Dir and StderrPath when empty.
	BuildLaunch func(t state.TaskRow, ref core.AttemptRef, prompt, sessionID, model string, wt core.Prepared) core.LaunchRequest
	BuildPrompt func(t state.TaskRow, attempt int, lastFailure string) (string, error) // default: DefaultPrompt
	Model       func(attempt int) string                                               // default: "sonnet" for 1, "opus" after
	OnLine      core.LineHook                                                          // optional
	OnVerdict   core.VerdictHook                                                       // optional, runs after the verdict is recorded
	EventLog    string                                                                 // default <RunDir>/events.jsonl, flushed after each applied step
	Now         func() time.Time                                                       // default time.Now
}

// Result tells the worker loop when to look at the key again.
type Result struct{ RequeueAfter time.Duration }

const (
	runKey     = "run"
	taskPrefix = "task/"

	// pollInterval is the requeue for the run key while the run is not done
	// and for a ready task waiting for a free slot.
	pollInterval = 2 * time.Second
	// maxFailureBytes bounds tasks.last_failure.
	maxFailureBytes = 4096
	// verifyErrorLimit consecutive could-not-verify results block the task.
	verifyErrorLimit = 2
)

type liveTask struct {
	ref        core.AttemptRef
	h          core.Handle
	streamPath string
	lastLine   time.Time
	exited     bool
	exit       core.Exit
	stallKill  bool // killed by Reconcile's own heartbeat check
}

type verifyTask struct {
	ref  core.AttemptRef
	req  core.VerifyRequest
	done bool
	out  core.VerifyOutcome
	err  error
}

// Reconciler drives one run. Create it with New; call Run once.
type Reconciler struct {
	cfg   Config
	owner string
	queue workqueue.TypedRateLimitingInterface[string]

	mu       sync.Mutex
	live     map[string]*liveTask   // task id -> worker started by this process
	verifies map[string]*verifyTask // task id -> verify started by this process
	verifyAt map[string]time.Time   // task id -> earliest verify retry

	finished   chan struct{}
	finishOnce sync.Once
	bg         sync.WaitGroup // supervisor and verify goroutines

	// Test hooks.
	reconcileFn    func(ctx context.Context, key string) (Result, error)
	afterPlan      func(key string)
	afterReconcile func(key string, res Result, err error)
}

// New validates cfg, applies defaults and builds the work queue.
func New(cfg Config) (*Reconciler, error) {
	switch {
	case cfg.Run == "":
		return nil, errors.New("reconcile: Config.Run is required")
	case cfg.RunDir == "":
		return nil, errors.New("reconcile: Config.RunDir is required")
	case cfg.Store == nil, cfg.Launcher == nil, cfg.Verifier == nil, cfg.Workspace == nil:
		return nil, errors.New("reconcile: Config.Store, Launcher, Verifier and Workspace are required")
	case cfg.BuildLaunch == nil:
		return nil, errors.New("reconcile: Config.BuildLaunch is required")
	}
	if cfg.MaxParallel <= 0 {
		cfg.MaxParallel = 3
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 3
	}
	if cfg.StallTimeout <= 0 {
		cfg.StallTimeout = core.StallTimeout
	}
	if cfg.LeaseCheck <= 0 {
		cfg.LeaseCheck = 15 * time.Second
	}
	if cfg.VerifyRetryDelay <= 0 {
		cfg.VerifyRetryDelay = 30 * time.Second
	}
	if cfg.RetryDelay == nil {
		cfg.RetryDelay = core.RetryDelay
	}
	if cfg.Workers <= 0 {
		cfg.Workers = 2
	}
	if cfg.BuildPrompt == nil {
		cfg.BuildPrompt = DefaultPrompt
	}
	if cfg.Model == nil {
		cfg.Model = func(attempt int) string {
			if attempt <= 1 {
				return "sonnet"
			}
			return "opus"
		}
	}
	if cfg.EventLog == "" {
		cfg.EventLog = filepath.Join(cfg.RunDir, "events.jsonl")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if err := os.MkdirAll(filepath.Join(cfg.RunDir, "attempts"), 0o755); err != nil {
		return nil, fmt.Errorf("reconcile: %w", err)
	}
	r := &Reconciler{
		cfg:      cfg,
		owner:    driver.LeaseOwner(),
		queue:    workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]()),
		live:     map[string]*liveTask{},
		verifies: map[string]*verifyTask{},
		verifyAt: map[string]time.Time{},
		finished: make(chan struct{}),
	}
	r.reconcileFn = r.Reconcile
	return r, nil
}

func taskKey(id string) string { return taskPrefix + id }

// Run seeds the queue with every task key and "run", processes keys with
// cfg.Workers goroutines until the run reaches a terminal status (complete,
// halted) or ctx is cancelled (then: kill every live group, finish attempts
// as killed, run aborted). Returns the final run status. Cancellation is a
// normal outcome: it returns core.RunAborted with a nil error.
func (r *Reconciler) Run(ctx context.Context) (string, error) {
	run, err := r.cfg.Store.GetRun(ctx, r.cfg.Run)
	if err != nil {
		return "", err
	}
	if run.Status != core.RunRunning {
		return run.Status, nil
	}
	tasks, err := r.cfg.Store.ListTasks(ctx, r.cfg.Run)
	if err != nil {
		return "", err
	}
	if err := r.flush(ctx); err != nil {
		return "", err
	}
	for _, t := range tasks {
		r.queue.Add(taskKey(t.ID))
	}
	r.queue.Add(runKey)

	var workers sync.WaitGroup
	for i := 0; i < r.cfg.Workers; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for r.processNextWorkItem(ctx) {
			}
		}()
	}

	select {
	case <-r.finished:
		r.queue.ShutDown()
		workers.Wait()
		r.bg.Wait()
		run, err := r.cfg.Store.GetRun(context.WithoutCancel(ctx), r.cfg.Run)
		if err != nil {
			return "", err
		}
		return run.Status, nil
	case <-ctx.Done():
		r.queue.ShutDown()
		workers.Wait()
		return r.abort(context.WithoutCancel(ctx))
	}
}

// abort kills every live group, finishes this process's open attempts as
// killed and marks the run aborted. Task statuses are left as they are;
// a later reconciler recovers them (no live handle -> retry path).
func (r *Reconciler) abort(ctx context.Context) (string, error) {
	r.mu.Lock()
	lives := make(map[string]*liveTask, len(r.live))
	for id, lt := range r.live {
		lives[id] = lt
	}
	r.mu.Unlock()
	for _, lt := range lives {
		_ = lt.h.Kill()
	}
	r.bg.Wait()

	leases, err := r.cfg.Store.Leases(ctx, r.cfg.Run)
	if err != nil {
		return "", err
	}
	now := r.cfg.Now()
	status := core.RunAborted
	err = r.cfg.Store.Immediate(ctx, func(tx *sql.Tx) error {
		for _, l := range leases {
			if l.Owner != r.owner {
				continue
			}
			end := state.AttemptEnd{Outcome: "killed"}
			r.mu.Lock()
			if lt := lives[l.Task]; lt != nil && lt.exited {
				code := lt.exit.Code
				end.ExitCode = &code
			}
			r.mu.Unlock()
			ref := core.AttemptRef{Run: l.Run, Task: l.Task, Attempt: l.Attempt, AttemptID: l.AttemptID}
			if err := state.FinishAttempt(tx, now, ref, end); err != nil {
				return err
			}
		}
		var cur string
		if err := tx.QueryRow(`SELECT status FROM runs WHERE id = ?`, r.cfg.Run).Scan(&cur); err != nil {
			return fmt.Errorf("reconcile: abort: %w", err)
		}
		if cur != core.RunRunning {
			status = cur
			return nil
		}
		return state.FinishRun(tx, now, r.cfg.Run, core.RunAborted, "context cancelled")
	})
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	r.live = map[string]*liveTask{}
	r.mu.Unlock()
	if err := r.flush(ctx); err != nil {
		return status, err
	}
	return status, nil
}

// processNextWorkItem handles one key with the controller-runtime contract.
// It returns false once the queue is shut down and drained.
func (r *Reconciler) processNextWorkItem(ctx context.Context) bool {
	key, shutdown := r.queue.Get()
	if shutdown {
		return false
	}
	defer r.queue.Done(key)
	res, err := r.reconcileFn(ctx, key)
	if r.afterReconcile != nil {
		r.afterReconcile(key, res, err)
	}
	switch {
	case err != nil:
		r.queue.AddRateLimited(key)
	case res.RequeueAfter > 0:
		r.queue.Forget(key)
		r.queue.AddAfter(key, res.RequeueAfter)
	default:
		r.queue.Forget(key)
	}
	return true
}

// Reconcile takes one step for key "task/<id>" or "run". A failed apply-step
// re-check returns core.ErrConflict (the worker requeues it).
func (r *Reconciler) Reconcile(ctx context.Context, key string) (Result, error) {
	if key == runKey {
		return r.reconcileRun(ctx)
	}
	id, ok := strings.CutPrefix(key, taskPrefix)
	if !ok || id == "" {
		return Result{}, fmt.Errorf("reconcile: bad key %q", key)
	}
	return r.reconcileTask(ctx, id)
}

func (r *Reconciler) reconcileTask(ctx context.Context, id string) (Result, error) {
	run, err := r.cfg.Store.GetRun(ctx, r.cfg.Run)
	if err != nil {
		return Result{}, err
	}
	if run.Status != core.RunRunning {
		return Result{}, nil
	}
	tasks, err := r.cfg.Store.ListTasks(ctx, r.cfg.Run)
	if err != nil {
		return Result{}, err
	}
	var t *state.TaskRow
	for i := range tasks {
		if tasks[i].ID == id {
			t = &tasks[i]
		}
	}
	if t == nil {
		return Result{}, fmt.Errorf("reconcile: no task %s in run %s", id, r.cfg.Run)
	}
	switch t.Status {
	case core.StatusPending:
		return r.reconcilePending(ctx, run, tasks, *t)
	case core.StatusRunning:
		return r.reconcileRunning(ctx, tasks, *t)
	case core.StatusVerifying:
		return r.reconcileVerifying(ctx, tasks, *t)
	default:
		return Result{}, nil
	}
}

// depsPassed reports whether every dep of t is passed in tasks.
func depsPassed(tasks []state.TaskRow, t state.TaskRow) bool {
	status := map[string]string{}
	for _, x := range tasks {
		status[x.ID] = x.Status
	}
	for _, d := range t.Deps {
		if status[d] != core.StatusPassed {
			return false
		}
	}
	return true
}

func countActive(tasks []state.TaskRow) int {
	n := 0
	for _, t := range tasks {
		if t.Status == core.StatusRunning || t.Status == core.StatusVerifying {
			n++
		}
	}
	return n
}

// reconcilePending plans a dispatch from the rows read outside any tx.
func (r *Reconciler) reconcilePending(ctx context.Context, run state.RunRow, tasks []state.TaskRow, t state.TaskRow) (Result, error) {
	now := r.cfg.Now()
	if t.NotBefore != nil && t.NotBefore.After(now) {
		return Result{RequeueAfter: t.NotBefore.Sub(now)}, nil
	}
	if !depsPassed(tasks, t) {
		return Result{}, nil // a dep's step Adds this key
	}
	if countActive(tasks) >= r.cfg.MaxParallel {
		return Result{RequeueAfter: pollInterval}, nil
	}
	if r.afterPlan != nil {
		r.afterPlan(taskKey(t.ID))
	}
	return r.dispatch(ctx, run, tasks, t)
}

// dispatch applies the plan in one IMMEDIATE tx with a re-check, then
// prepares the worktree and launches the worker.
func (r *Reconciler) dispatch(ctx context.Context, run state.RunRow, tasks []state.TaskRow, t state.TaskRow) (Result, error) {
	now := r.cfg.Now()
	sessionID, err := newUUID()
	if err != nil {
		return Result{}, err
	}
	var ref core.AttemptRef
	var model, streamPath string
	err = r.cfg.Store.Immediate(ctx, func(tx *sql.Tx) error {
		ready, err := state.IsReady(tx, r.cfg.Run, t.ID, now)
		if err != nil {
			return err
		}
		if !ready {
			return core.ErrConflict
		}
		active, err := state.CountActive(tx, r.cfg.Run)
		if err != nil {
			return err
		}
		if active >= r.cfg.MaxParallel {
			return core.ErrConflict
		}
		var used int
		if err := tx.QueryRow(`SELECT attempts_used FROM tasks WHERE run_id = ? AND id = ?`, r.cfg.Run, t.ID).Scan(&used); err != nil {
			return err
		}
		n := used + 1
		model = r.cfg.Model(n)
		streamPath = filepath.Join(r.cfg.RunDir, "attempts", fmt.Sprintf("%s.%d.stream.jsonl", t.ID, n))
		if err := state.Transition(tx, now, r.cfg.Run, t.ID, core.StatusPending, core.StatusRunning, fmt.Sprintf("attempt %d", n)); err != nil {
			return err
		}
		ref, err = state.StartAttempt(tx, now, state.AttemptStart{
			Run: r.cfg.Run, Task: t.ID, SessionID: sessionID, Model: model, Owner: r.owner, StreamPath: streamPath,
		})
		return err
	})
	if err != nil {
		return Result{}, err
	}
	t.Status = core.StatusRunning
	t.AttemptsUsed = ref.Attempt
	if err := r.afterStep(ctx); err != nil {
		return Result{}, err
	}

	wt := core.Prepared{Dir: t.Worktree, Branch: t.Branch, BaseSHA: t.BaseSHA}
	if t.Worktree == "" {
		heads := map[string]string{}
		for _, x := range tasks {
			heads[x.ID] = x.HeadSHA
		}
		var depHeads []string
		for _, d := range t.Deps {
			depHeads = append(depHeads, heads[d])
		}
		wt, err = r.cfg.Workspace.Prepare(ctx, core.PrepareRequest{
			Project: r.cfg.Project, Run: r.cfg.Run, Task: t.ID, BaseSHA: run.BaseSHA, DepHeads: depHeads, Root: r.cfg.WorktreeRoot,
		})
		if err != nil {
			return r.startFailed(ctx, tasks, t, ref, err, errors.Is(err, core.ErrMergeConflict))
		}
		err = r.cfg.Store.Immediate(ctx, func(tx *sql.Tx) error {
			return state.UpdateTask(tx, r.cfg.Run, t.ID, state.TaskUpdate{BaseSHA: &wt.BaseSHA, Branch: &wt.Branch, Worktree: &wt.Dir})
		})
		if err != nil {
			return r.startFailed(ctx, tasks, t, ref, err, false)
		}
		t.BaseSHA, t.Branch, t.Worktree = wt.BaseSHA, wt.Branch, wt.Dir
	}

	prompt, err := r.cfg.BuildPrompt(t, ref.Attempt, t.LastFailure)
	if err != nil {
		return r.startFailed(ctx, tasks, t, ref, err, false)
	}
	req := r.cfg.BuildLaunch(t, ref, prompt, sessionID, model, wt)
	req.Ref = ref
	req.StreamPath = streamPath
	if req.Dir == "" {
		req.Dir = wt.Dir
	}
	if req.StderrPath == "" {
		req.StderrPath = strings.TrimSuffix(streamPath, ".stream.jsonl") + ".stderr"
	}
	h, err := r.cfg.Launcher.Launch(ctx, req)
	if err != nil {
		return r.startFailed(ctx, tasks, t, ref, err, false)
	}
	lt := &liveTask{ref: ref, h: h, streamPath: streamPath, lastLine: r.cfg.Now()}
	r.mu.Lock()
	r.live[t.ID] = lt
	r.mu.Unlock()
	r.bg.Add(1)
	go r.supervise(ctx, t.ID, lt)
	if err := r.cfg.Store.SetLeaseProcess(ctx, ref, h.PID(), h.PGID()); err != nil {
		return Result{}, err
	}
	return Result{RequeueAfter: r.cfg.LeaseCheck}, nil
}

// supervise runs the driver Supervisor (heartbeat + stall kill), stores the
// exit in the live table and Adds the task key. It changes no state.
func (r *Reconciler) supervise(ctx context.Context, id string, lt *liveTask) {
	defer r.bg.Done()
	sup := driver.Supervisor{
		Store:        r.cfg.Store,
		StallTimeout: r.cfg.StallTimeout,
		Now:          r.cfg.Now,
		OnLine: func(line []byte) {
			r.mu.Lock()
			lt.lastLine = r.cfg.Now()
			r.mu.Unlock()
			if r.cfg.OnLine != nil {
				r.cfg.OnLine(lt.ref, line)
			}
		},
	}
	exit := sup.Run(ctx, lt.ref, lt.h)
	r.mu.Lock()
	lt.exit, lt.exited = exit, true
	r.mu.Unlock()
	r.queue.Add(taskKey(id))
}

// startFailed finishes the attempt as start_failed, then blocks the task
// (merge conflict) or takes the retry path.
func (r *Reconciler) startFailed(ctx context.Context, tasks []state.TaskRow, t state.TaskRow, ref core.AttemptRef, cause error, block bool) (Result, error) {
	now := r.cfg.Now()
	err := r.cfg.Store.Immediate(ctx, func(tx *sql.Tx) error {
		if err := state.FinishAttempt(tx, now, ref, state.AttemptEnd{Outcome: "start_failed"}); err != nil {
			return err
		}
		if block {
			reason := truncate("merge conflict preparing worktree: " + cause.Error())
			if err := state.Transition(tx, now, r.cfg.Run, t.ID, core.StatusRunning, core.StatusBlocked, reason); err != nil {
				return err
			}
			return state.UpdateTask(tx, r.cfg.Run, t.ID, state.TaskUpdate{BlockedReason: &reason})
		}
		return r.retryPath(tx, now, t, core.StatusRunning, fmt.Sprintf("attempt %d failed to start: %v", ref.Attempt, cause))
	})
	if err != nil {
		return Result{}, err
	}
	r.addPending(tasks, t.ID)
	return Result{}, r.afterStep(ctx)
}

// retryPath (inside a tx): back to pending with backoff while attempts
// remain, else failed. t.AttemptsUsed must count the attempt just ended.
func (r *Reconciler) retryPath(tx *sql.Tx, now time.Time, t state.TaskRow, from, failure string) error {
	failure = truncate(failure)
	zero := 0
	if t.AttemptsUsed < r.cfg.MaxAttempts {
		if err := state.Transition(tx, now, r.cfg.Run, t.ID, from, core.StatusPending, "retry: "+firstLine(failure)); err != nil {
			return err
		}
		nb := now.Add(r.cfg.RetryDelay(t.AttemptsUsed))
		p := &nb
		return state.UpdateTask(tx, r.cfg.Run, t.ID, state.TaskUpdate{NotBefore: &p, LastFailure: &failure, VerifyErrors: &zero})
	}
	reason := fmt.Sprintf("attempts exhausted (%d/%d): %s", t.AttemptsUsed, r.cfg.MaxAttempts, firstLine(failure))
	if err := state.Transition(tx, now, r.cfg.Run, t.ID, from, core.StatusFailed, reason); err != nil {
		return err
	}
	return state.UpdateTask(tx, r.cfg.Run, t.ID, state.TaskUpdate{LastFailure: &failure, VerifyErrors: &zero})
}

func (r *Reconciler) reconcileRunning(ctx context.Context, tasks []state.TaskRow, t state.TaskRow) (Result, error) {
	r.mu.Lock()
	lt := r.live[t.ID]
	var exited, stallKill bool
	var exit core.Exit
	var lastLine time.Time
	if lt != nil {
		exited, exit, stallKill, lastLine = lt.exited, lt.exit, lt.stallKill, lt.lastLine
	}
	r.mu.Unlock()
	switch {
	case lt == nil:
		return r.recoverLost(ctx, tasks, t)
	case exited:
		return r.handleExit(ctx, tasks, t, lt, exit, stallKill)
	case r.cfg.Now().Sub(lastLine) > r.cfg.StallTimeout:
		// Backstop for the Supervisor's own stall timer; the exit path
		// records the outcome as stalled and Adds the key.
		r.mu.Lock()
		lt.stallKill = true
		r.mu.Unlock()
		_ = lt.h.Kill()
		return Result{}, nil
	default:
		return Result{RequeueAfter: r.cfg.LeaseCheck}, nil
	}
}

// handleExit records a finished worker and routes the task.
func (r *Reconciler) handleExit(ctx context.Context, tasks []state.TaskRow, t state.TaskRow, lt *liveTask, exit core.Exit, stallKill bool) (Result, error) {
	now := r.cfg.Now()
	outcome := "exited"
	switch {
	case exit.Stalled || stallKill:
		outcome = "stalled"
	case exit.Killed:
		outcome = "killed"
	}
	var head string
	headErr := errors.New("task has no branch")
	if t.Branch != "" {
		head, headErr = r.cfg.Workspace.Head(ctx, r.cfg.Project, t.Branch)
	}
	res, found, perr := streamjson.LastResult(lt.streamPath)
	if perr != nil {
		found = false
	}
	blockedReason, blocked := "", false
	if found {
		blockedReason, blocked = res.BlockedRequest()
	}
	code := exit.Code
	end := state.AttemptEnd{
		Outcome: outcome, ExitCode: &code, BlockedRequest: blockedReason, HeadSHA: head,
	}
	if found {
		end.ResultSubtype, end.IsError, end.NumTurns = res.Subtype, res.IsError, res.NumTurns
		end.DurationMS, end.CostUSDEstimate, end.Usage = res.DurationMS, res.CostUSDEstimate, res.Usage
	}
	toVerify := false
	err := r.cfg.Store.Immediate(ctx, func(tx *sql.Tx) error {
		if err := state.FinishAttempt(tx, now, lt.ref, end); err != nil {
			return err
		}
		if headErr == nil {
			if err := state.UpdateTask(tx, r.cfg.Run, t.ID, state.TaskUpdate{HeadSHA: &head}); err != nil {
				return err
			}
		}
		switch {
		case blocked:
			reason := truncate("NR_BLOCKED: " + blockedReason)
			if err := state.Transition(tx, now, r.cfg.Run, t.ID, core.StatusRunning, core.StatusBlocked, reason); err != nil {
				return err
			}
			if err := state.UpdateTask(tx, r.cfg.Run, t.ID, state.TaskUpdate{BlockedReason: &reason}); err != nil {
				return err
			}
			return state.AppendEvent(tx, now, r.cfg.Run, t.ID, events.Blocker, events.BlockerData{Reason: blockedReason})
		case outcome == "exited" && code == 0 && headErr == nil:
			toVerify = true
			zero := 0
			if err := state.Transition(tx, now, r.cfg.Run, t.ID, core.StatusRunning, core.StatusVerifying, ""); err != nil {
				return err
			}
			return state.UpdateTask(tx, r.cfg.Run, t.ID, state.TaskUpdate{VerifyErrors: &zero})
		default:
			return r.retryPath(tx, now, t, core.StatusRunning, describeExit(lt.ref.Attempt, outcome, code, res, found, headErr, r.cfg.StallTimeout))
		}
	})
	if err != nil {
		return Result{}, err
	}
	r.mu.Lock()
	delete(r.live, t.ID)
	r.mu.Unlock()
	if toVerify {
		r.queue.Add(taskKey(t.ID)) // start the verify at once
	} else {
		r.addPending(tasks, t.ID)
	}
	return Result{}, r.afterStep(ctx)
}

func describeExit(n int, outcome string, code int, res streamjson.Result, found bool, headErr error, stall time.Duration) string {
	var s string
	switch {
	case outcome == "stalled":
		s = fmt.Sprintf("attempt %d stalled: no output for %s, process group killed", n, stall)
	case outcome == "killed":
		s = fmt.Sprintf("attempt %d was killed", n)
	case code != 0:
		s = fmt.Sprintf("attempt %d exited with code %d", n, code)
	default:
		s = fmt.Sprintf("attempt %d: could not resolve the branch head: %v", n, headErr)
	}
	if found && strings.TrimSpace(res.Result) != "" {
		msg := res.Result
		if len(msg) > 1000 {
			msg = msg[len(msg)-1000:]
		}
		s += "\nfinal message (tail):\n" + msg
	}
	return s
}

// recoverLost handles a running task with no live handle in this process.
func (r *Reconciler) recoverLost(ctx context.Context, tasks []state.TaskRow, t state.TaskRow) (Result, error) {
	leases, err := r.cfg.Store.Leases(ctx, r.cfg.Run)
	if err != nil {
		return Result{}, err
	}
	var lease *state.LeaseRow
	for i := range leases {
		if leases[i].Task == t.ID {
			lease = &leases[i]
		}
	}
	if lease != nil && lease.Owner != r.owner && driver.GroupAlive(lease.PGID) {
		if err := driver.KillGroup(lease.PGID); err != nil {
			return Result{}, err
		}
	}
	now := r.cfg.Now()
	err = r.cfg.Store.Immediate(ctx, func(tx *sql.Tx) error {
		if lease == nil {
			return r.retryPath(tx, now, t, core.StatusRunning,
				fmt.Sprintf("attempt %d ended without a recorded exit", t.AttemptsUsed))
		}
		ref := core.AttemptRef{Run: lease.Run, Task: lease.Task, Attempt: lease.Attempt, AttemptID: lease.AttemptID}
		if err := state.FinishAttempt(tx, now, ref, state.AttemptEnd{Outcome: "lost"}); err != nil {
			return err
		}
		return r.retryPath(tx, now, t, core.StatusRunning,
			fmt.Sprintf("attempt %d lost: lease owner %s has no live worker in this orchestrator", lease.Attempt, lease.Owner))
	})
	if err != nil {
		return Result{}, err
	}
	r.addPending(tasks, t.ID)
	return Result{}, r.afterStep(ctx)
}

type verdictKind int

const (
	verdictError verdictKind = iota
	verdictPass
	verdictFail
)

// classify maps a verifier outcome. Anything but a consistent pass or fail
// is could-not-verify, never a pass (spec.md §9).
func classify(out core.VerifyOutcome, err error) verdictKind {
	switch {
	case err != nil:
		return verdictError
	case out.Exit == 0 && out.Result == "pass" && len(out.FailedGates) == 0:
		return verdictPass
	case out.Exit == 1 && out.Result == "fail":
		return verdictFail
	default:
		return verdictError
	}
}

func (r *Reconciler) reconcileVerifying(ctx context.Context, tasks []state.TaskRow, t state.TaskRow) (Result, error) {
	now := r.cfg.Now()
	r.mu.Lock()
	vt := r.verifies[t.ID]
	at := r.verifyAt[t.ID]
	var done bool
	var out core.VerifyOutcome
	var verr error
	if vt != nil {
		done, out, verr = vt.done, vt.out, vt.err
	}
	r.mu.Unlock()

	if vt == nil {
		if at.After(now) {
			return Result{RequeueAfter: at.Sub(now)}, nil
		}
		att, ok, err := r.cfg.Store.LatestAttempt(ctx, r.cfg.Run, t.ID)
		if err != nil {
			return Result{}, err
		}
		if !ok {
			return Result{}, fmt.Errorf("reconcile: task %s is verifying with no attempt", t.ID)
		}
		vt = &verifyTask{
			ref: core.AttemptRef{Run: r.cfg.Run, Task: t.ID, Attempt: att.N, AttemptID: att.ID},
			req: core.VerifyRequest{
				Project: r.cfg.Project, Run: r.cfg.Run, Task: t.ID, Attempt: att.N,
				Base: t.BaseSHA, Head: t.HeadSHA, Scope: t.Scope, AllowNewProtected: t.AllowNewProtected,
				EventLog: r.cfg.EventLog,
				LogsDir:  filepath.Join(r.cfg.RunDir, "verify-logs", t.ID, fmt.Sprint(att.N)),
			},
		}
		r.mu.Lock()
		r.verifies[t.ID] = vt
		delete(r.verifyAt, t.ID)
		r.mu.Unlock()
		r.bg.Add(1)
		go func() {
			defer r.bg.Done()
			o, err := r.cfg.Verifier.Verify(ctx, vt.req)
			r.mu.Lock()
			vt.out, vt.err, vt.done = o, err, true
			r.mu.Unlock()
			r.queue.Add(taskKey(t.ID))
		}()
		return Result{}, nil
	}
	if !done {
		return Result{}, nil // the verify goroutine Adds the key
	}

	kind := classify(out, verr)
	if verr != nil {
		out = core.VerifyOutcome{Exit: 2, Detail: verr.Error()}
	}
	detail := out.Detail
	if kind == verdictError && detail == "" {
		detail = fmt.Sprintf("verifier exit %d, result %q", out.Exit, out.Result)
	}
	retryVerify := false
	err := r.cfg.Store.Immediate(ctx, func(tx *sql.Tx) error {
		rec := state.VerdictRecord{VerdictJSON: out.VerdictJSON, FailedGates: out.FailedGates, HeadSHA: vt.req.Head}
		switch kind {
		case verdictPass:
			rec.Result = "pass"
		case verdictFail:
			rec.Result = "fail"
		default:
			rec.Result = "error"
		}
		if err := state.SetVerdict(tx, vt.ref, rec); err != nil {
			return err
		}
		switch kind {
		case verdictPass:
			zero := 0
			if err := state.Transition(tx, now, r.cfg.Run, t.ID, core.StatusVerifying, core.StatusPassed, ""); err != nil {
				return err
			}
			return state.UpdateTask(tx, r.cfg.Run, t.ID, state.TaskUpdate{VerifyErrors: &zero})
		case verdictFail:
			failure := fmt.Sprintf("attempt %d failed verification.\nfailed gates: %s\n%s",
				vt.ref.Attempt, strings.Join(out.FailedGates, ", "), detail)
			return r.retryPath(tx, now, t, core.StatusVerifying, failure)
		default:
			n := t.VerifyErrors + 1
			if err := state.UpdateTask(tx, r.cfg.Run, t.ID, state.TaskUpdate{VerifyErrors: &n}); err != nil {
				return err
			}
			if n < verifyErrorLimit {
				retryVerify = true
				return nil
			}
			reason := truncate("could not verify: " + detail)
			if err := state.Transition(tx, now, r.cfg.Run, t.ID, core.StatusVerifying, core.StatusBlocked, reason); err != nil {
				return err
			}
			return state.UpdateTask(tx, r.cfg.Run, t.ID, state.TaskUpdate{BlockedReason: &reason})
		}
	})
	if errors.Is(err, core.ErrConflict) {
		r.mu.Lock()
		delete(r.verifies, t.ID)
		r.mu.Unlock()
		return Result{}, nil
	}
	if err != nil {
		return Result{}, err
	}
	r.mu.Lock()
	delete(r.verifies, t.ID)
	if retryVerify {
		r.verifyAt[t.ID] = now.Add(r.cfg.VerifyRetryDelay)
	}
	r.mu.Unlock()
	if r.cfg.OnVerdict != nil {
		r.cfg.OnVerdict(ctx, vt.ref, vt.req, out)
	}
	if retryVerify {
		return Result{RequeueAfter: r.cfg.VerifyRetryDelay}, r.afterStep(ctx)
	}
	r.addPending(tasks, t.ID)
	return Result{}, r.afterStep(ctx)
}

var badStatus = map[string]bool{core.StatusFailed: true, core.StatusBlocked: true, core.StatusAbandoned: true}

// reconcileRun is spec.md §7 "Run completion".
func (r *Reconciler) reconcileRun(ctx context.Context) (Result, error) {
	run, err := r.cfg.Store.GetRun(ctx, r.cfg.Run)
	if err != nil {
		return Result{}, err
	}
	if run.Status != core.RunRunning {
		r.signalDone()
		return Result{}, nil
	}
	tasks, err := r.cfg.Store.ListTasks(ctx, r.cfg.Run)
	if err != nil {
		return Result{}, err
	}
	now := r.cfg.Now()
	for _, t := range tasks {
		switch {
		case t.Status == core.StatusRunning, t.Status == core.StatusVerifying:
			return Result{RequeueAfter: pollInterval}, nil
		case t.Status != core.StatusPending:
		case t.NotBefore != nil && t.NotBefore.After(now):
			return Result{RequeueAfter: pollInterval}, nil
		case depsPassed(tasks, t):
			return Result{RequeueAfter: pollInterval}, nil
		}
	}

	// Pending tasks with a failed/blocked/abandoned ancestor are abandoned;
	// the reason names the first such ancestor in (tier, id) order.
	sp := &spec.Spec{}
	status := map[string]string{}
	for _, t := range tasks {
		sp.Tasks = append(sp.Tasks, spec.Task{ID: t.ID, Tier: t.Tier, Deps: t.Deps})
		status[t.ID] = t.Status
	}
	type abandon struct{ id, reason string }
	var abandons []abandon
	seen := map[string]bool{}
	for _, t := range tasks {
		if !badStatus[t.Status] {
			continue
		}
		for _, d := range sp.Descendants(t.ID) {
			if status[d] == core.StatusPending && !seen[d] {
				seen[d] = true
				abandons = append(abandons, abandon{d, fmt.Sprintf("dependency %s is %s", t.ID, t.Status)})
			}
		}
	}
	var notPassed []string
	for _, t := range tasks {
		st := t.Status
		if seen[t.ID] {
			st = core.StatusAbandoned
		}
		if st != core.StatusPassed {
			notPassed = append(notPassed, fmt.Sprintf("%s (%s)", t.ID, st))
		}
	}
	final, reason := core.RunComplete, ""
	if len(notPassed) > 0 {
		final, reason = core.RunHalted, "not passed: "+strings.Join(notPassed, ", ")
	}

	err = r.cfg.Store.Immediate(ctx, func(tx *sql.Tx) error {
		active, err := state.CountActive(tx, r.cfg.Run)
		if err != nil {
			return err
		}
		if active > 0 {
			return core.ErrConflict
		}
		for _, t := range tasks {
			if t.Status != core.StatusPending {
				continue
			}
			ready, err := state.IsReady(tx, r.cfg.Run, t.ID, now)
			if err != nil {
				return err
			}
			if ready {
				return core.ErrConflict
			}
		}
		for _, a := range abandons {
			if err := state.Transition(tx, now, r.cfg.Run, a.id, core.StatusPending, core.StatusAbandoned, a.reason); err != nil {
				return err
			}
			reason := a.reason
			if err := state.UpdateTask(tx, r.cfg.Run, a.id, state.TaskUpdate{BlockedReason: &reason}); err != nil {
				return err
			}
		}
		return state.FinishRun(tx, now, r.cfg.Run, final, reason)
	})
	if err != nil {
		return Result{}, err
	}
	if err := r.flush(ctx); err != nil {
		return Result{}, err
	}
	r.signalDone()
	return Result{}, nil
}

func (r *Reconciler) signalDone() { r.finishOnce.Do(func() { close(r.finished) }) }

// addPending Adds self and every task that was pending in the snapshot: a
// slot freed or a dependency may have passed, and self may now be pending
// with a backoff to wait out.
func (r *Reconciler) addPending(tasks []state.TaskRow, self string) {
	r.queue.Add(taskKey(self))
	for _, t := range tasks {
		if t.Status == core.StatusPending {
			r.queue.Add(taskKey(t.ID))
		}
	}
}

// afterStep runs after every committed task step: flush the outbox, write
// state.json, and Add the run key.
func (r *Reconciler) afterStep(ctx context.Context) error {
	err := r.flush(ctx)
	r.queue.Add(runKey)
	return err
}

func (r *Reconciler) flush(ctx context.Context) error {
	if _, err := r.cfg.Store.FlushEvents(ctx, r.cfg.Run, r.cfg.EventLog); err != nil {
		return err
	}
	return r.cfg.Store.WriteStateJSON(ctx, r.cfg.Run, filepath.Join(r.cfg.RunDir, "state.json"))
}

func truncate(s string) string {
	if len(s) <= maxFailureBytes {
		return s
	}
	return s[:maxFailureBytes]
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
