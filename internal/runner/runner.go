// Package runner is the assembly behind `gosplan run` (spec.md §4): it imports a
// spec into the SQLite state, wires the reconciler to the real launcher
// (claude subprocesses), workspace (git worktrees), verifier (`gosplan verify` as
// a subprocess), window parsing, verdict signing and the advisory mutation
// run, then integrates the passed heads and writes the run report.
//
// The verdict comes only from `gosplan verify`. Mutation results and observed
// windows are recorded, never used to decide anything. Workers run
// unsandboxed as the same OS user; the attest key is kept out of their argv,
// prompt and environment, but a worker can still read the key file.
package runner

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/attest"
	"github.com/MaxwellIsaacs/gosplan/internal/budgetrt"
	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/driver"
	"github.com/MaxwellIsaacs/gosplan/internal/reconcile"
	"github.com/MaxwellIsaacs/gosplan/internal/report"
	"github.com/MaxwellIsaacs/gosplan/internal/spec"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
	"github.com/MaxwellIsaacs/gosplan/internal/verifyexec"
	"github.com/MaxwellIsaacs/gosplan/internal/window"
	"github.com/MaxwellIsaacs/gosplan/internal/wt"
)

// Mutation modes.
const (
	MutationAdvisory = "advisory"
	MutationOff      = "off"
)

// noteUnsigned is the report note when no attest key is in use.
const noteUnsigned = "Verdicts are unsigned: signing is opt-in (pass --attest-key PATH)."

// Options configures Run. Zero values take Defaults.
type Options struct {
	SpecDir, Project, StateDir string        // StateDir default state.DefaultDir(Project)
	BaseRef                    string        // default "HEAD"; resolved once to a full SHA
	BaseExplicit               bool          // --base given: with --continue/--on-run, adoptBase
	RunID                      string        // resume this run if set; else a new id
	MaxParallel                int           // 3
	MaxAttempts                int           // 3
	StallTimeout               time.Duration // 5m
	RetryBase                  time.Duration // 10s: delay = min(RetryBase·2^(n-1), 5m)
	Claude                     string        // "claude"
	Model, RetryModel          string        // "sonnet", "opus"
	MaxTurns                   int           // 200
	GosplanBin                 string        // default os.Executable()
	VerifyTimeout              time.Duration // 2h
	AttestKey                  string        // "" = unsigned; a missing file = unsigned + warning
	RequireAttest              bool          // no usable key -> error before any task runs
	Mutation                   string        // "advisory" | "off"; default "advisory"
	Gremlins                   string        // "gremlins"
	UsageProbe                 bool          // run the $0 /usage probe when due
	GosplanVersion             string        // recorded in signed statements; default "dev"
	Stdout, Stderr             io.Writer     // default io.Discard

	// Budget gate (OPERATION_VITTLES). Budget is the --budget mode flag
	// ("" = from the config file, else observe); BudgetConfig the config
	// file (default <state>/budget.toml). Deadline, CapWindow and CapUSD are
	// run flags, enforced in observe and enforce mode, rejected with off.
	Budget       string
	BudgetConfig string
	Deadline     *time.Time
	CapWindow    map[string]float64
	CapUSD       *float64
	// MaxVerifyErrors and StallQuietMax are reconciler/driver rules, on in
	// every mode (0 = their policy defaults, 3 and 15m).
	MaxVerifyErrors int
	StallQuietMax   time.Duration

	// Environment and preflight. ClaudeExplicit / GosplanBinExplicit say the
	// flag was given, so [env] in the config does not override it.
	ClaudeExplicit, GosplanBinExplicit bool
	SkipPreflight                      bool  // skip the launch checks
	SkipBaseGates                      bool  // skip only the base-gates check (runs every gate once at the base)
	dryRun                             bool  // preflight writes nothing under StateDir
	MinFreeDisk                        int64 // bytes: halt disk_low below it, refuse to start below 2x; default DefaultMinFreeDisk

	// cleanCfg is [clean] from the config at the run base (prepareEnv).
	cleanCfg CleanConfig

	// Continuation runs. OnRun: build on that ended run's passed work (its
	// integration tip), running only the tasks in Only. Continue: OnRun with
	// Only = every task that did not pass in it.
	OnRun, Continue string
	Only            []string

	// Sandbox (OPERATION_IRONCLAD): "on", "off", or "" = off without the
	// stderr line (library callers). SandboxOpts are the --sandbox-* values.
	Sandbox     string
	SandboxOpts SandboxOptions

	// Merge and tip gates (OPERATION_TOUCHSTONE). MergeGates is "on" | "off"
	// ("" = on). MergeGateReruns is how many times a red gate run is rerun
	// before it counts as red; nil = DefaultMergeGateReruns (1, a policy
	// value). A pointer because 0 (no rerun) is meaningful.
	MergeGates      string
	MergeGateReruns *int
	// VerifyCache is --verify-cache: "auto" (or "") = on with the sandbox,
	// off without it; "on"; "off". See verifycache.go for what a hit trusts.
	VerifyCache string

	// Night are the night-shift policy keys (OPERATION_STAMINA, night.go).
	Night NightOptions

	budget     *budgetSetup  // resolved once by Run
	sb         *sandboxSetup // the sandbox decision, set when the sandbox is on
	envApplied bool          // [env] already applied (a sandboxed new run applies it before state.Open)
	spec       *spec.Spec    // the spec in memory (sidecar budget keys)
}

// Outcome is how a run ended. Reason is the halt reason (see
// docs/gosplan-run.md, "Halt reasons").
type Outcome struct{ Run, Status, Reason, ReportPath, IntegrationBranch, IntegrationSHA string }

// Defaults are gosplan run's defaults, in one place: cmd/gosplan shows them as flag
// defaults and withDefaults fills any zero field from them.
var Defaults = Options{
	BaseRef:        "HEAD",
	MaxParallel:    3,
	MaxAttempts:    3,
	StallTimeout:   core.StallTimeout,
	RetryBase:      core.BaseRetryDelay,
	Claude:         "claude",
	Model:          "sonnet",
	RetryModel:     "opus",
	MaxTurns:       200,
	VerifyTimeout:  2 * time.Hour,
	Mutation:       MutationAdvisory,
	Gremlins:       "gremlins",
	GosplanVersion: "dev",

	MaxVerifyErrors: 3,                           // policy (spec §12.3)
	StallQuietMax:   driver.DefaultStallQuietMax, // policy (spec §12.5)

	SandboxOpts: SandboxDefaults,
}

func (o Options) withDefaults() (Options, error) {
	d := Defaults
	str := func(v *string, def string) {
		if *v == "" {
			*v = def
		}
	}
	num := func(v *int, def int) {
		if *v <= 0 {
			*v = def
		}
	}
	dur := func(v *time.Duration, def time.Duration) {
		if *v <= 0 {
			*v = def
		}
	}
	str(&o.BaseRef, d.BaseRef)
	num(&o.MaxParallel, d.MaxParallel)
	num(&o.MaxAttempts, d.MaxAttempts)
	dur(&o.StallTimeout, d.StallTimeout)
	dur(&o.RetryBase, d.RetryBase)
	str(&o.Claude, d.Claude)
	str(&o.Model, d.Model)
	str(&o.RetryModel, d.RetryModel)
	num(&o.MaxTurns, d.MaxTurns)
	dur(&o.VerifyTimeout, d.VerifyTimeout)
	num(&o.MaxVerifyErrors, d.MaxVerifyErrors)
	dur(&o.StallQuietMax, d.StallQuietMax)
	str(&o.Mutation, d.Mutation)
	str(&o.Gremlins, d.Gremlins)
	str(&o.GosplanVersion, d.GosplanVersion)
	if o.MinFreeDisk <= 0 {
		o.MinFreeDisk = DefaultMinFreeDisk
	}
	if o.Mutation != MutationAdvisory && o.Mutation != MutationOff {
		return o, fmt.Errorf("--mutation must be %q or %q, got %q", MutationAdvisory, MutationOff, o.Mutation)
	}
	switch o.Sandbox {
	case "", SandboxOn, SandboxOff:
	default:
		return o, fmt.Errorf("--sandbox must be on or off, got %q", o.Sandbox)
	}
	o.SandboxOpts = o.SandboxOpts.withDefaults(o.StallTimeout)
	if o.Sandbox == SandboxOn {
		if err := o.SandboxOpts.validate(); err != nil {
			return o, err
		}
	}
	switch o.MergeGates {
	case "", MergeGatesOn, MergeGatesOff:
	default:
		return o, fmt.Errorf("--merge-gates must be on or off, got %q", o.MergeGates)
	}
	if o.MergeGateReruns != nil && *o.MergeGateReruns < 0 {
		return o, fmt.Errorf("--merge-gate-reruns must be 0 or more, got %d", *o.MergeGateReruns)
	}
	switch o.VerifyCache {
	case "", VerifyCacheAuto, VerifyCacheOn, VerifyCacheOff:
	default:
		return o, fmt.Errorf("--verify-cache must be auto, on or off, got %q", o.VerifyCache)
	}
	night, err := o.Night.withDefaults(o.MinFreeDisk)
	if err != nil {
		return o, err
	}
	o.Night = night
	if o.Stdout == nil {
		o.Stdout = io.Discard
	}
	if o.Stderr == nil {
		o.Stderr = io.Discard
	}
	if o.SpecDir == "" || o.Project == "" {
		return o, errors.New("--spec and --project are required")
	}
	if o.Project, err = filepath.Abs(o.Project); err != nil {
		return o, err
	}
	if o.SpecDir, err = filepath.Abs(o.SpecDir); err != nil {
		return o, err
	}
	if o.StateDir == "" {
		if o.StateDir, err = state.DefaultDir(o.Project); err != nil {
			return o, err
		}
	}
	if o.StateDir, err = filepath.Abs(o.StateDir); err != nil {
		return o, err
	}
	if o.GosplanBin == "" {
		if o.GosplanBin, err = os.Executable(); err != nil {
			return o, fmt.Errorf("locate gosplan binary: %w", err)
		}
	}
	return o, nil
}

// RetryDelay returns the backoff function min(base·2^(n-1), core.MaxRetryDelay).
// n < 1 is treated as 1.
func RetryDelay(base time.Duration) func(n int) time.Duration {
	return func(n int) time.Duration {
		if n < 1 {
			n = 1
		}
		d := base
		for i := 1; i < n; i++ {
			d *= 2
			if d >= core.MaxRetryDelay {
				return core.MaxRetryDelay
			}
		}
		if d > core.MaxRetryDelay {
			return core.MaxRetryDelay
		}
		return d
	}
}

// workerArgv is the claude argv of spec.md §8 (argv[0] is the binary).
func workerArgv(claude, prompt, sessionID, model string, maxTurns int) []string {
	return []string{claude, "-p", prompt,
		"--output-format", "stream-json", "--verbose",
		"--permission-mode", "bypassPermissions",
		"--session-id", sessionID,
		"--model", model,
		"--max-turns", strconv.Itoa(maxTurns)}
}

// secretEnv reports whether an environment variable must not reach a worker.
// GOSPLAN_RUN/GOSPLAN_TASK/GOSPLAN_ATTEMPT/GOSPLAN_ATTEMPT_NONCE/GOSPLAN_RESULT_FILE
// are dropped too, so the per-attempt values the orchestrator adds are the
// only ones. GOSPLAN_CLAUDE and GOSPLAN_BUDGET_CONFIG are operator settings
// for gosplan itself, not for workers.
func secretEnv(name string) bool {
	switch name {
	case "GOSPLAN_RUN", "GOSPLAN_TASK", "GOSPLAN_ATTEMPT", driver.EnvNonce, resultFileEnv,
		"GOSPLAN_CLAUDE", "GOSPLAN_BUDGET_CONFIG":
		return true
	}
	return strings.HasPrefix(name, "GOSPLAN_ATTEST") || strings.HasPrefix(name, "NIGHTRUNNER_")
}

// filterEnv returns base without any GOSPLAN_ATTEST* or NIGHTRUNNER_* variable
// (and without GOSPLAN_RUN, GOSPLAN_TASK, GOSPLAN_ATTEMPT, GOSPLAN_RESULT_FILE).
func filterEnv(base []string) []string {
	out := make([]string, 0, len(base))
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		if secretEnv(name) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// workerEnv is filterEnv(base) plus GOSPLAN_RUN, GOSPLAN_TASK and GOSPLAN_ATTEMPT.
func workerEnv(base []string, run, task string, attempt int) []string {
	return append(filterEnv(base), "GOSPLAN_RUN="+run, "GOSPLAN_TASK="+task, "GOSPLAN_ATTEMPT="+strconv.Itoa(attempt))
}

// resultFileEnv is the variable that names the file a worker writes its
// result to (OPERATION_STAMINA): <run dir>/results/<task>.<attempt>/
// result.json, outside the worktree, see resultFilePath.
const resultFileEnv = "GOSPLAN_RESULT_FILE"

// resultFilePath is where attempt n of task writes its result file.
func resultFilePath(runDir, task string, attempt int) string {
	return filepath.Join(runDir, "results", task+"."+strconv.Itoa(attempt), "result.json")
}

// withEffort inserts `--effort effort` right after `--model <m>` in a worker
// argv; an empty effort returns argv as it is. A pure function of its input:
// the reconciler builds the argv twice per attempt (a preview whose hash is
// recorded, then the launch) and refuses the attempt if the two differ.
func withEffort(argv []string, effort string) []string {
	if effort == "" {
		return argv
	}
	out := append([]string(nil), argv...)
	i := slices.Index(out, "--model")
	if i < 0 || i+1 >= len(out) {
		return out // no model flag to follow: unchanged
	}
	out = append(out, "", "")
	copy(out[i+4:], out[i+2:]) // what followed --model <m> moves up by two
	out[i+2], out[i+3] = "--effort", effort
	return out
}

// newRunID returns a run id in the events schema form YYYYMMDD-HHMMSS-<rand4>.
func newRunID(now time.Time) string {
	var b [2]byte
	_, _ = rand.Read(b[:])
	return now.UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b[:])
}

// attemptLauncher wraps the real launcher. It records each attempt's argv
// next to its stream file (<task>.<n>.argv.json) before launching. The
// environment is not recorded. It is the one launcher every worker launch
// passes through, sandboxed or not, so it is where the attempt's result
// directory is made ready, just before the process starts.
type attemptLauncher struct {
	next core.Launcher
}

// prepareResultDir makes the directory of the attempt's result file empty,
// 0700: created when missing; a leftover (an orchestrator that died after
// making it and before recording the launch) is removed with what it holds,
// so the worker never finds a result file at its path at launch. The worker
// owns that directory from here on: nothing removes it afterwards.
func prepareResultDir(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("result file path %q is not an absolute path", path)
	}
	dir := filepath.Dir(path)
	if _, err := os.Lstat(dir); err == nil {
		if err := removeTree(dir); err != nil {
			return fmt.Errorf("result directory %s: %w", dir, err)
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("result directory %s: %w", dir, err)
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return fmt.Errorf("result directory %s is not a directory", dir)
	}
	return nil
}

func (l attemptLauncher) Launch(ctx context.Context, req core.LaunchRequest) (core.Handle, error) {
	if path, ok := envValue(req.Env, resultFileEnv); ok && path != "" {
		if err := prepareResultDir(path); err != nil {
			return nil, err
		}
	}
	if b, err := json.Marshal(req.Argv); err == nil {
		_ = os.WriteFile(strings.TrimSuffix(req.StreamPath, ".stream.jsonl")+".argv.json", append(b, '\n'), 0o600)
	}
	return l.next.Launch(ctx, req)
}

// runDirs are the spec.md §15 directories of one run.
func runDirs(stateDir, run string) []string {
	rd := filepath.Join(stateDir, "runs", run)
	return []string{
		filepath.Join(stateDir, "worktrees", run),
		filepath.Join(rd, "attempts"),
		filepath.Join(rd, "verify"),
		filepath.Join(rd, "verify-logs"),
		filepath.Join(rd, "attest"),
		filepath.Join(rd, "mutation"),
	}
}

// lockRun takes an exclusive flock on <runDir>/lock for the life of this
// gosplan run, so a second `gosplan run --run ID` on the same run fails at once
// instead of stealing leases. The lock dies with the process (crash
// included). A worker, same uid, could take it too; that only stops the
// next resume.
func lockRun(runDir, run string, create bool) (func(), error) {
	path := filepath.Join(runDir, "lock")
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if !create && errors.Is(err, os.ErrNotExist) {
		return func() {}, nil // nobody has locked this run
	}
	if err != nil {
		return nil, fmt.Errorf("run lock: %w", err)
	}
	// A few short retries: a --continue marking this run halted holds the
	// lock for a moment, and that is not "in use".
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	for i := 0; i < 2 && errors.Is(err, syscall.EWOULDBLOCK); i++ {
		time.Sleep(100 * time.Millisecond)
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("run %s is in use by another gosplan run (lock %s is held)", run, path)
		}
		return nil, fmt.Errorf("run lock %s: %w", path, err)
	}
	return func() { f.Close() }, nil
}

// loadKey applies the --attest-key / --require-attest rules.
func loadKey(opt Options) (ed25519.PrivateKey, []string, error) {
	if opt.AttestKey == "" {
		if opt.RequireAttest {
			return nil, nil, errors.New("--require-attest needs --attest-key PATH")
		}
		return nil, []string{noteUnsigned}, nil
	}
	if _, err := os.Stat(opt.AttestKey); errors.Is(err, os.ErrNotExist) {
		if opt.RequireAttest {
			return nil, nil, fmt.Errorf("--require-attest: attest key %s does not exist", opt.AttestKey)
		}
		fmt.Fprintf(opt.Stderr, "gosplan run: warning: attest key %s does not exist; verdicts will be unsigned\n", opt.AttestKey)
		return nil, []string{noteUnsigned, "The attest key given with --attest-key was missing; verdicts are unsigned."}, nil
	}
	key, err := attest.LoadPrivateKey(opt.AttestKey)
	if err != nil {
		return nil, nil, err
	}
	return key, nil, nil
}

// Run executes (or resumes) one run to a terminal status and writes its
// report. The returned error is for setup and bookkeeping failures; a halted
// or aborted run is an Outcome, not an error.
func Run(ctx context.Context, opt Options) (Outcome, error) {
	opt, err := opt.withDefaults()
	if err != nil {
		return Outcome{}, err
	}
	key, notes, err := loadKey(opt)
	if err != nil {
		return Outcome{}, err
	}
	sp, err := spec.Load(opt.SpecDir)
	if err != nil {
		return Outcome{}, err
	}
	for _, w := range sp.Warnings {
		fmt.Fprintf(opt.Stderr, "gosplan run: warning: %s\n", w)
	}
	if opt.Continue != "" {
		if opt.OnRun != "" && opt.OnRun != opt.Continue {
			return Outcome{}, fmt.Errorf("--continue %s and --on-run %s name different runs", opt.Continue, opt.OnRun)
		}
		if len(opt.Only) > 0 {
			return Outcome{}, errors.New("--continue runs every task that did not pass; to pick tasks, use --on-run with --only")
		}
		opt.OnRun = opt.Continue
	}
	if opt.OnRun != "" && opt.RunID != "" {
		return Outcome{}, errors.New("--continue and --on-run start a new run; resume a continuation run with --run alone")
	}
	if len(opt.Only) > 0 && opt.OnRun == "" {
		return Outcome{}, errors.New("--only needs --on-run RUN (the run whose passed work it builds on)")
	}

	// The sandbox decision comes before anything is written (spec §8).
	if err := startSandbox(ctx, &opt); err != nil {
		return Outcome{}, err
	}

	store, err := state.Open(filepath.Join(opt.StateDir, "gosplan.db"))
	if err != nil {
		return Outcome{}, err
	}
	defer store.Close()

	// A continuation run (--continue / --only --on-run) is some of the spec's
	// tasks on top of an ended run's passed work; a resume of one filters
	// the spec the same way, from its subset.json.
	var sub *subset
	var onBase string
	var cont *state.Continuation
	if opt.OnRun != "" {
		if err := haltStale(ctx, opt, store); err != nil {
			return Outcome{}, err
		}
		st, err := loadOnRun(ctx, store, opt.StateDir, opt.Project, opt.OnRun)
		if err != nil {
			return Outcome{}, err
		}
		only := opt.Only
		if opt.Continue != "" {
			if only = st.notPassed; len(only) == 0 {
				return Outcome{}, fmt.Errorf("--continue %s: every task passed; nothing to continue", opt.OnRun)
			}
		}
		if sp, err = filterSpec(sp, only, opt.OnRun, st.passed); err != nil {
			return Outcome{}, err
		}
		sub, onBase = &subset{OnRun: opt.OnRun, Only: only}, st.base
		cont = &state.Continuation{OnRun: opt.OnRun, OnRunBase: st.base}
		if opt.BaseExplicit {
			if onBase, err = adoptBase(ctx, opt, st); err != nil {
				return Outcome{}, err
			}
			sub.Base, sub.RecordedBase = onBase, st.base
		}
		fmt.Fprintf(opt.Stderr, "gosplan run: continuing run %s: tasks %s on %s\n", opt.OnRun, strings.Join(only, " "), short(onBase))
	} else if opt.RunID != "" {
		if opt.BaseExplicit {
			fmt.Fprintf(opt.Stderr, "gosplan run: warning: --base ignored: resuming run %s, whose base is recorded\n", opt.RunID)
		}
		s, ok, err := readSubset(filepath.Join(opt.StateDir, "runs", opt.RunID))
		if err != nil {
			return Outcome{}, err
		}
		if ok {
			st, err := loadOnRun(ctx, store, opt.StateDir, opt.Project, s.OnRun)
			if err != nil {
				return Outcome{}, err
			}
			if sp, err = filterSpec(sp, s.Only, s.OnRun, st.passed); err != nil {
				return Outcome{}, err
			}
		}
	}

	// The budget config is read once, here, before anything is written:
	// an invalid one stops the run before any task runs.
	if opt.budget, err = resolveBudget(opt, sp); err != nil {
		return Outcome{}, err
	}
	opt.spec = sp
	var base string
	if opt.RunID == "" {
		if onBase != "" {
			base = onBase
		} else if base, err = (wt.Git{}).ResolveCommit(ctx, opt.Project, opt.BaseRef); err != nil {
			return Outcome{}, err
		}
	}

	run := opt.RunID
	if run == "" {
		pnotes, err := prepareEnv(ctx, &opt, base)
		if err != nil {
			return Outcome{}, err
		}
		notes = append(notes, pnotes...)
		run = newRunID(store.Now())
		if err := store.ImportRunFrom(ctx, run, opt.Project, base, sp, cont); err != nil {
			return Outcome{}, err
		}
		// Workers get their prompts from this snapshot only (prompts.go).
		if err := snapshotPrompts(filepath.Join(opt.StateDir, "runs", run), sp); err != nil {
			return Outcome{}, fmt.Errorf("run %s: %w", run, err)
		}
		if err := store.ImportBudgetTasks(ctx, run, sp); err != nil {
			return Outcome{}, err
		}
		if sub != nil {
			d := filepath.Join(opt.StateDir, "runs", run)
			if err := os.MkdirAll(d, 0o700); err != nil {
				return Outcome{}, err
			}
			from := filepath.Join(opt.StateDir, "runs", sub.OnRun)
			fresh, err := freshAnswers(from, sub.OnRun, sub.Only)
			if err != nil {
				return Outcome{}, fmt.Errorf("operator answers from run %s: %w", sub.OnRun, err)
			}
			sub.Answered = &fresh
			if err := writeSubset(d, *sub); err != nil {
				return Outcome{}, err
			}
			got, err := copyAnswers(from, d, sub.Only)
			if err != nil {
				return Outcome{}, fmt.Errorf("operator answers from run %s: %w", sub.OnRun, err)
			}
			if len(got) > 0 {
				fmt.Fprintf(opt.Stderr, "gosplan run: operator answers from run %s for %s\n", sub.OnRun, strings.Join(got, " "))
			}
		}
	} else {
		got, err := store.SpecSHA(ctx, run)
		if err != nil {
			return Outcome{}, err
		}
		if got != sp.ContentSHA256 {
			return Outcome{}, fmt.Errorf("run %s: spec changed since import (stored %s, now %s): %s", run, short(got), short(sp.ContentSHA256),
				promptChanges(filepath.Join(opt.StateDir, "runs", run), sp))
		}
		rr, err := store.GetRun(ctx, run)
		if err != nil {
			return Outcome{}, err
		}
		if rr.Project != opt.Project {
			return Outcome{}, fmt.Errorf("run %s belongs to project %s, not %s", run, rr.Project, opt.Project)
		}
		if reconcile.Ended(rr.Status) {
			// Still refuse while another gosplan run holds the run; an existing
			// lock file is only opened, never created.
			unlock, err := lockRun(filepath.Join(opt.StateDir, "runs", run), run, false)
			if err != nil {
				return Outcome{}, err
			}
			defer unlock()
			if rr.Status == core.RunHalted {
				fmt.Fprintf(opt.Stderr, "gosplan run: run %s halted; to run its unfinished tasks on its passed work: gosplan run --spec %s --project %s --continue %s\n",
					run, opt.SpecDir, opt.Project, run)
			}
			return reportEnded(ctx, opt, store, rr, notes)
		}
		pnotes, err := prepareEnv(ctx, &opt, rr.BaseSHA)
		if err != nil {
			return Outcome{}, err
		}
		notes = append(notes, pnotes...)
	}
	runDir := filepath.Join(opt.StateDir, "runs", run)
	for _, d := range runDirs(opt.StateDir, run) {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return Outcome{}, err
		}
	}
	unlock, err := lockRun(runDir, run, true)
	if err != nil {
		return Outcome{}, err
	}
	defer unlock()
	if opt.RunID != "" {
		// A --continue may have marked this run halted while preflight ran.
		if rr, err := store.GetRun(ctx, run); err == nil && reconcile.Ended(rr.Status) {
			return Outcome{}, fmt.Errorf("run %s ended (%s) while this resume was starting; follow its continuation: gosplan run --spec %s --project %s --continue %s",
				run, rr.Status, opt.SpecDir, opt.Project, run)
		}
		// A run created before prompt snapshots: its spec is byte-identical
		// to its import (the hash check above passed), so snapshot it now.
		if _, ok, err := readPromptIndex(runDir); err != nil {
			return Outcome{}, fmt.Errorf("run %s: %w", run, err)
		} else if !ok {
			if err := snapshotPrompts(runDir, sp); err != nil {
				return Outcome{}, fmt.Errorf("run %s: %w", run, err)
			}
			fmt.Fprintf(opt.Stderr, "gosplan run: run %s: prompts snapshotted on resume (created before snapshots)\n", run)
		}
	}
	if err := writeSandboxRecord(runDir, newSandboxRecord(opt)); err != nil {
		return Outcome{}, fmt.Errorf("sandbox record: %w", err)
	}
	sbNotes, err := prepareSandboxRun(&opt, run, runDir)
	if err != nil {
		return Outcome{}, fmt.Errorf("sandbox: %w", err)
	}
	notes = append(notes, sbNotes...)
	fmt.Fprintf(opt.Stderr, "gosplan run: run %s, state %s\n", run, opt.StateDir)

	gate, bnotes, err := newBudgetGate(opt, store, run, runDir)
	if err != nil {
		return Outcome{}, err
	}
	notes = append(notes, bnotes...)
	bgate, _ := gate.(*budgetrt.Gate)
	observed := func(obs []state.WindowObservation) {
		if bgate == nil {
			return
		}
		for _, o := range obs {
			bgate.Observed(o)
		}
	}
	// budget.jsonl is flushed once more after the reconciler returns, on
	// every exit path: a halt through haltLocked must not lose the last
	// breaker or halt events.
	defer func() {
		if bgate != nil {
			bgate.Wait()
			if err := bgate.Flush(context.WithoutCancel(ctx)); err != nil {
				fmt.Fprintf(opt.Stderr, "gosplan run: warning: budget: flush: %v\n", err)
			}
		}
	}()

	if opt.UsageProbe {
		p := window.Prober{ClaudeBin: opt.Claude, Env: filterEnv(os.Environ()), Dir: probeDir(opt, runDir), Now: store.Now}
		due, err := p.Due(ctx, store)
		if err != nil {
			fmt.Fprintf(opt.Stderr, "gosplan run: warning: usage probe: %v\n", err)
		} else if due {
			obs, err := p.Probe(ctx, store)
			if err != nil {
				fmt.Fprintf(opt.Stderr, "gosplan run: warning: usage probe: %v\n", err)
			} else {
				observed(obs)
			}
		}
	}

	// Window observations are written off the stdout read path: a locked
	// gosplan.db must not stall reading a worker.
	win := make(chan []state.WindowObservation, 64)
	var winDone sync.WaitGroup
	winDone.Add(1)
	go func() {
		defer winDone.Done()
		for obs := range win {
			if err := store.RecordWindows(context.WithoutCancel(ctx), obs); err != nil {
				fmt.Fprintf(opt.Stderr, "gosplan run: warning: record windows: %v\n", err)
				continue
			}
			observed(obs)
		}
	}()
	var mut sync.WaitGroup
	cfg := buildConfig(opt, sp, store, run, runDir, key, &mut, win)
	if opt.sandboxOn() && opt.SandboxOpts.Credential == CredentialToken {
		// A credential too short to launch with parks new attempts instead
		// of spending them on start failures (credpark.go).
		cp := newCredPark(ctx, credOptions(opt), credRefresh(opt, runDir, store), opt.SandboxOpts.CredentialRecheck, opt.Stderr)
		cfg.LaunchReady = cp.ready
	}
	if gate != nil {
		cfg.Budget = gate
	}
	rec, err := reconcile.New(cfg)
	if err != nil {
		close(win)
		return Outcome{}, err
	}
	// The notifier follows the run's events (notify.go). finishNotify is
	// called on every return below, once the run's last event is in the
	// store: it delivers what is still pending and returns.
	finishNotify := startNotifier(ctx, opt, store, run, runDir)
	defer finishNotify()
	status, err := rec.Run(ctx)
	mut.Wait()
	close(win)
	winDone.Wait()
	if bgate != nil {
		bgate.Wait()
		if ferr := bgate.Flush(context.WithoutCancel(ctx)); ferr != nil {
			fmt.Fprintf(opt.Stderr, "gosplan run: warning: budget: flush: %v\n", ferr)
		}
	}
	if err != nil {
		return Outcome{Run: run}, err
	}
	ro := rec.Outcome()
	out := Outcome{Run: run, Status: status, Reason: ro.Reason, IntegrationBranch: ro.IntegrationBranch, IntegrationSHA: ro.IntegrationSHA}

	// Bookkeeping below must finish even after a cancel.
	post := context.WithoutCancel(ctx)
	logPath := filepath.Join(runDir, "events.jsonl")
	if _, err := store.FlushEvents(post, run, logPath); err != nil {
		return out, err
	}
	if err := store.WriteStateJSON(post, run, filepath.Join(runDir, "state.json")); err != nil {
		return out, err
	}
	now := store.Now()
	rep, err := report.Build(post, store, run, now)
	if err != nil {
		return out, err
	}
	rep.Notes = append(rep.Notes, notes...)
	if err := fillSandbox(&rep, runDir); err != nil {
		return out, err
	}
	out.ReportPath = filepath.Join(runDir, "report.json")
	if err := report.Write(out.ReportPath, rep); err != nil {
		return out, err
	}
	fmt.Fprint(opt.Stdout, report.Text(rep, now))
	return out, nil
}

// reportEnded is a resume of a run that already ended: it prints the
// report rebuilt from gosplan.db and returns the recorded status. Nothing is
// written: no DB row, log line, state.json or report.json.
func reportEnded(ctx context.Context, opt Options, store *state.Store, rr state.RunRow, notes []string) (Outcome, error) {
	runDir := filepath.Join(opt.StateDir, "runs", rr.ID)
	out := Outcome{Run: rr.ID, Status: rr.Status, IntegrationBranch: rr.IntegrationBranch, IntegrationSHA: rr.IntegrationSHA}
	if _, err := os.Stat(filepath.Join(runDir, "report.json")); err == nil {
		out.ReportPath = filepath.Join(runDir, "report.json")
	}
	fmt.Fprintf(opt.Stderr, "gosplan run: run %s already ended %s; reporting it, nothing written\n", rr.ID, rr.Status)
	now := store.Now()
	rep, err := report.Build(ctx, store, rr.ID, now)
	if err != nil {
		return out, err
	}
	rep.Notes = append(rep.Notes, notes...)
	if err := fillSandbox(&rep, runDir); err != nil {
		return out, err
	}
	fmt.Fprint(opt.Stdout, report.Text(rep, now))
	return out, nil
}

// buildConfig wires the reconciler to the real parts.
func buildConfig(opt Options, sp *spec.Spec, store *state.Store, run, runDir string, key ed25519.PrivateKey, mut *sync.WaitGroup,
	win chan<- []state.WindowObservation) reconcile.Config {
	base := os.Environ()
	turns, efforts := sidecarMaxTurns(sp), sidecarEffort(sp)
	cfg := reconcile.Config{
		Run:               run,
		Project:           opt.Project,
		WorktreeRoot:      filepath.Join(opt.StateDir, "worktrees"),
		RunDir:            runDir,
		IntegrationBranch: IntegrationBranch(run),
		Resume:            opt.RunID != "",
		Spec:              sp,
		MaxParallel:       opt.MaxParallel,
		MaxAttempts:       opt.MaxAttempts,
		StallTimeout:      opt.StallTimeout,
		MaxVerifyErrors:   opt.MaxVerifyErrors,
		StallQuietMax:     opt.StallQuietMax,
		Night:             nightConfig(opt, sp),
		MinFreeDisk:       opt.MinFreeDisk,
		DiskFree: func() (int64, string, error) {
			// Worktrees and logs live under the state dir; objects in the project.
			free, at, err := FreeDisk(opt.StateDir)
			if f2, at2, err2 := FreeDisk(opt.Project); err2 == nil && (err != nil || f2 < free) {
				free, at, err = f2, at2, nil
			}
			return free, at, err
		},
		ReclaimDisk: func() func(context.Context, int64) (int64, string) {
			if !opt.cleanCfg.ReclaimOnDiskLow {
				return nil
			}
			return reclaimDisk(opt.StateDir, opt.Project, run, opt.Stderr)
		}(),
		RetryDelay: RetryDelay(opt.RetryBase),
		Store:      store,
		Launcher:   attemptLauncher{next: driver.Exec{}},
		Verifier:   verifyexec.Exec{GosplanBin: opt.GosplanBin, Timeout: opt.VerifyTimeout, OutDir: filepath.Join(runDir, "verify")},
		Workspace:  wt.Git{},
		// Before every launch: back to the recomputed base, so a retry starts
		// fresh with only the failure summary in its prompt (spec.md §8, D5).
		ResetWorktree: wt.Git{}.Reset,
		EventLog:      filepath.Join(runDir, "events.jsonl"),
		Now:           store.Now,
		// The operator's answer to a blocker (`gosplan unblock`), copied into
		// this run's dir when a continuation was created; none otherwise.
		// The task text comes from the run's prompt snapshot (prompts.go),
		// never from the spec dir.
		BuildPrompt: func(t state.TaskRow, attempt int, lastFailure string) (string, error) {
			body, err := snapshotPrompt(runDir, t.ID)
			if err != nil {
				return "", err
			}
			a, _, err := ReadAnswer(runDir, t.ID)
			if err != nil {
				return "", err
			}
			return reconcile.PromptWithAnswerBody(t, body, attempt, lastFailure, a.BlockedReason, a.Answer), nil
		},
		Model: func(n int) string {
			if n <= 1 {
				return opt.Model
			}
			return opt.RetryModel
		},
		BuildLaunch: func(t state.TaskRow, ref core.AttemptRef, prompt, sessionID, model string, p core.Prepared) core.LaunchRequest {
			maxTurns := opt.MaxTurns
			if n, ok := turns[t.ID]; ok {
				maxTurns = n // sidecar max_turns (spec §13.1), from the spec in memory
			}
			return core.LaunchRequest{
				Argv: withEffort(workerArgv(opt.Claude, prompt, sessionID, model, maxTurns), efforts[t.ID]),
				Dir:  p.Dir,
				// workerEnv dropped an inherited GOSPLAN_RESULT_FILE
				// (secretEnv); this attempt's own path is the only one.
				Env: append(workerEnv(base, run, t.ID, ref.Attempt), resultFileEnv+"="+resultFilePath(runDir, t.ID, ref.Attempt)),
			}
		},
		OnLine: func(ref core.AttemptRef, line []byte) {
			id := ref.AttemptID
			obs := window.FromLine(line, &id, store.Now())
			if len(obs) == 0 {
				return
			}
			select {
			case win <- obs:
			default:
				fmt.Fprintf(opt.Stderr, "gosplan run: warning: window observations dropped (writer busy)\n")
			}
		},
		OnVerdict: func(ctx context.Context, ref core.AttemptRef, req core.VerifyRequest, out core.VerifyOutcome) {
			if key != nil && len(out.VerdictJSON) > 0 {
				if err := sign(ctx, store, key, opt.GosplanVersion, runDir, ref, out.VerdictJSON); err != nil {
					fmt.Fprintf(opt.Stderr, "gosplan run: warning: sign %s attempt %d: %v\n", ref.Task, ref.Attempt, err)
				}
			}
			if out.Exit == 0 && out.Result == "pass" && opt.cleanCfg.SweepCachesOnPass {
				mut.Add(1)
				go func() {
					defer mut.Done()
					sweepPassed(context.WithoutCancel(ctx), opt.StateDir, opt.Project, run, ref.Task, opt.Stderr)
				}()
			}
			if out.Exit == 0 && out.Result == "pass" && opt.Mutation == MutationAdvisory {
				mut.Add(1)
				go func() {
					defer mut.Done()
					rep := runMutation(ctx, opt, run, runDir, ref, req)
					b, err := json.Marshal(rep)
					if err == nil {
						err = store.SetMutation(context.WithoutCancel(ctx), ref, b)
					}
					if err != nil {
						fmt.Fprintf(opt.Stderr, "gosplan run: warning: mutation %s attempt %d: %v\n", ref.Task, ref.Attempt, err)
					}
				}()
			}
		},
	}
	if !opt.sandboxOn() {
		// With the sandbox on, sandboxConfig keys the cache and the gates on
		// the run's verify profile instead (keying here too would hash the
		// binary twice and print any warning twice).
		cacheDir := applyVerifyCache(opt, &cfg, "")
		applyGates(opt, &cfg, store, run, "", cacheDir)
	}
	return sandboxConfig(opt, cfg, run, runDir, store) // the sandbox's one hook (3.a wires it)
}

// sign writes the DSSE envelope for one verdict and records its path.
func sign(ctx context.Context, store *state.Store, key ed25519.PrivateKey, version, runDir string, ref core.AttemptRef, verdictJSON []byte) error {
	path := filepath.Join(runDir, "attest", fmt.Sprintf("%s.%d.dsse.json", ref.Task, ref.Attempt))
	in := attest.Input{Run: ref.Run, Attempt: ref.Attempt, GosplanVersion: version, Time: store.Now()}
	if err := attest.SignVerdictJSON(ctx, key, verdictJSON, in, path); err != nil {
		return err
	}
	return store.SetAttestation(context.WithoutCancel(ctx), ref, path)
}

// IntegrationBranch is the branch passed heads are merged into.
func IntegrationBranch(run string) string { return "gosplan/" + run + "/integration" }

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
