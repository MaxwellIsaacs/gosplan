// Package runner is the assembly behind `nr run` (spec.md §4): it imports a
// spec into the SQLite state, wires the reconciler to the real launcher
// (claude subprocesses), workspace (git worktrees), verifier (`nr verify` as
// a subprocess), window parsing, verdict signing and the advisory mutation
// run, then integrates the passed heads and writes the run report.
//
// The verdict comes only from `nr verify`. Mutation results and observed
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
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"forgejo.local/max/nightrunner/internal/attest"
	"forgejo.local/max/nightrunner/internal/core"
	"forgejo.local/max/nightrunner/internal/driver"
	"forgejo.local/max/nightrunner/internal/mutation"
	"forgejo.local/max/nightrunner/internal/reconcile"
	"forgejo.local/max/nightrunner/internal/report"
	"forgejo.local/max/nightrunner/internal/spec"
	"forgejo.local/max/nightrunner/internal/state"
	"forgejo.local/max/nightrunner/internal/verify"
	"forgejo.local/max/nightrunner/internal/verifyexec"
	"forgejo.local/max/nightrunner/internal/window"
	"forgejo.local/max/nightrunner/internal/wt"
)

// Mutation modes.
const (
	MutationAdvisory = "advisory"
	MutationOff      = "off"
)

// NoteUnsigned is the report note when no attest key is in use.
const NoteUnsigned = "Verdicts are unsigned: signing off until D7 (pass --attest-key PATH to opt in)."

// Options configures Run. Zero values take the defaults noted on each field.
type Options struct {
	SpecDir, Project, StateDir string        // StateDir default state.DefaultDir(Project)
	BaseRef                    string        // default "HEAD"; resolved once to a full SHA
	RunID                      string        // resume this run if set; else a new id
	MaxParallel                int           // 3
	MaxAttempts                int           // 3
	StallTimeout               time.Duration // 5m
	RetryBase                  time.Duration // 10s: delay = min(RetryBase·2^(n-1), 5m)
	Claude                     string        // "claude"
	Model, RetryModel          string        // "sonnet", "opus"
	MaxTurns                   int           // 200
	NRBin                      string        // default os.Executable()
	VerifyTimeout              time.Duration // 2h
	AttestKey                  string        // "" = unsigned; a missing file = unsigned + warning
	RequireAttest              bool          // no usable key -> error before any task runs
	Mutation                   string        // "advisory" | "off"; default "advisory"
	Gremlins                   string        // "gremlins"
	UsageProbe                 bool          // run the $0 /usage probe when due
	NRVersion                  string        // recorded in signed statements; default "dev"
	Stdout, Stderr             io.Writer     // default io.Discard
}

// Outcome is how a run ended.
type Outcome struct{ Run, Status, ReportPath, IntegrationBranch, IntegrationSHA string }

func (o Options) withDefaults() (Options, error) {
	if o.BaseRef == "" {
		o.BaseRef = "HEAD"
	}
	if o.MaxParallel <= 0 {
		o.MaxParallel = 3
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 3
	}
	if o.StallTimeout <= 0 {
		o.StallTimeout = core.StallTimeout
	}
	if o.RetryBase <= 0 {
		o.RetryBase = core.BaseRetryDelay
	}
	if o.Claude == "" {
		o.Claude = "claude"
	}
	if o.Model == "" {
		o.Model = "sonnet"
	}
	if o.RetryModel == "" {
		o.RetryModel = "opus"
	}
	if o.MaxTurns <= 0 {
		o.MaxTurns = 200
	}
	if o.VerifyTimeout <= 0 {
		o.VerifyTimeout = 2 * time.Hour
	}
	if o.Mutation == "" {
		o.Mutation = MutationAdvisory
	}
	if o.Mutation != MutationAdvisory && o.Mutation != MutationOff {
		return o, fmt.Errorf("--mutation must be %q or %q, got %q", MutationAdvisory, MutationOff, o.Mutation)
	}
	if o.Gremlins == "" {
		o.Gremlins = "gremlins"
	}
	if o.NRVersion == "" {
		o.NRVersion = "dev"
	}
	if o.Stdout == nil {
		o.Stdout = io.Discard
	}
	if o.Stderr == nil {
		o.Stderr = io.Discard
	}
	if o.SpecDir == "" || o.Project == "" {
		return o, errors.New("--spec and --project are required")
	}
	var err error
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
	if o.NRBin == "" {
		if o.NRBin, err = os.Executable(); err != nil {
			return o, fmt.Errorf("locate nr binary: %w", err)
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

// WorkerArgv is the claude argv of spec.md §8 (argv[0] is the binary).
func WorkerArgv(claude, prompt, sessionID, model string, maxTurns int) []string {
	return []string{claude, "-p", prompt,
		"--output-format", "stream-json", "--verbose",
		"--permission-mode", "bypassPermissions",
		"--session-id", sessionID,
		"--model", model,
		"--max-turns", strconv.Itoa(maxTurns)}
}

// secretEnv reports whether an environment variable must not reach a worker.
// NR_RUN/NR_TASK/NR_ATTEMPT are dropped too, so the per-attempt values the
// runner adds are the only ones.
func secretEnv(name string) bool {
	switch name {
	case "NR_RUN", "NR_TASK", "NR_ATTEMPT":
		return true
	}
	return strings.HasPrefix(name, "NR_ATTEST") || strings.HasPrefix(name, "NIGHTRUNNER_")
}

// FilterEnv returns base without any NR_ATTEST* or NIGHTRUNNER_* variable
// (and without NR_RUN, NR_TASK, NR_ATTEMPT).
func FilterEnv(base []string) []string {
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

// WorkerEnv is FilterEnv(base) plus NR_RUN, NR_TASK and NR_ATTEMPT.
func WorkerEnv(base []string, run, task string, attempt int) []string {
	return append(FilterEnv(base), "NR_RUN="+run, "NR_TASK="+task, "NR_ATTEMPT="+strconv.Itoa(attempt))
}

// NewRunID returns a run id in the events schema form YYYYMMDD-HHMMSS-<rand4>.
func NewRunID(now time.Time) string {
	var b [2]byte
	_, _ = rand.Read(b[:])
	return now.UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b[:])
}

// ResolveBase resolves ref in project to a full commit SHA.
func ResolveBase(ctx context.Context, project, ref string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", project, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	out, err := cmd.Output()
	sha := strings.TrimSpace(string(out))
	if err != nil || len(sha) != 40 {
		return "", fmt.Errorf("resolve base %q in %s: not a commit", ref, project)
	}
	return sha, nil
}

// attemptLauncher wraps the real launcher. Before attempt n > 1 it resets the
// task worktree to tasks.base_sha (git reset --hard + clean -fdx), so every
// retry starts fresh from the task base with only the failure summary in its
// prompt (spec.md §8, D5). It records each attempt's argv next to its stream
// file (<task>.<n>.argv.json) before launching. The environment is not
// recorded.
type attemptLauncher struct {
	next  core.Launcher
	store *state.Store
}

func (l attemptLauncher) Launch(ctx context.Context, req core.LaunchRequest) (core.Handle, error) {
	if req.Ref.Attempt > 1 {
		t, err := l.store.GetTask(ctx, req.Ref.Run, req.Ref.Task)
		if err != nil {
			return nil, err
		}
		if err := resetWorktree(ctx, req.Dir, t.BaseSHA); err != nil {
			return nil, err
		}
	}
	if b, err := json.Marshal(req.Argv); err == nil {
		_ = os.WriteFile(strings.TrimSuffix(req.StreamPath, ".stream.jsonl")+".argv.json", append(b, '\n'), 0o600)
	}
	return l.next.Launch(ctx, req)
}

// resetWorktree puts the worktree (and its task branch) back at base.
func resetWorktree(ctx context.Context, dir, base string) error {
	if dir == "" || len(base) != 40 {
		return fmt.Errorf("reset worktree %q: no task base recorded", dir)
	}
	for _, args := range [][]string{{"reset", "-q", "--hard", base}, {"clean", "-q", "-f", "-d", "-x"}} {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("reset worktree %s: git %s: %v: %s", dir, args[0], err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// ArgvPath is where the runner records the argv of one attempt.
func ArgvPath(runDir, task string, attempt int) string {
	return filepath.Join(runDir, "attempts", fmt.Sprintf("%s.%d.argv.json", task, attempt))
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

// loadKey applies the --attest-key / --require-attest rules.
func loadKey(opt Options) (ed25519.PrivateKey, []string, error) {
	if opt.AttestKey == "" {
		if opt.RequireAttest {
			return nil, nil, errors.New("--require-attest needs --attest-key PATH")
		}
		return nil, []string{NoteUnsigned}, nil
	}
	if _, err := os.Stat(opt.AttestKey); errors.Is(err, os.ErrNotExist) {
		if opt.RequireAttest {
			return nil, nil, fmt.Errorf("--require-attest: attest key %s does not exist", opt.AttestKey)
		}
		fmt.Fprintf(opt.Stderr, "nr run: warning: attest key %s does not exist; verdicts will be unsigned\n", opt.AttestKey)
		return nil, []string{NoteUnsigned, "The attest key given with --attest-key was missing; verdicts are unsigned."}, nil
	}
	key, err := attest.LoadPrivateKey(opt.AttestKey)
	if err != nil {
		return nil, nil, err
	}
	return key, nil, nil
}

// specSHA returns the content_sha256 of the spec a run was imported from.
func specSHA(ctx context.Context, s *state.Store, run string) (string, error) {
	var sha string
	err := s.DB().QueryRowContext(ctx,
		`SELECT s.content_sha256 FROM runs r JOIN specs s ON s.id = r.spec_id WHERE r.id = ?`, run).Scan(&sha)
	if err != nil {
		return "", fmt.Errorf("run %s: %w", run, err)
	}
	return sha, nil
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
		fmt.Fprintf(opt.Stderr, "nr run: warning: %s\n", w)
	}
	var base string
	if opt.RunID == "" {
		if base, err = ResolveBase(ctx, opt.Project, opt.BaseRef); err != nil {
			return Outcome{}, err
		}
	}

	store, err := state.Open(filepath.Join(opt.StateDir, "nr.db"))
	if err != nil {
		return Outcome{}, err
	}
	defer store.Close()

	run := opt.RunID
	if run == "" {
		run = NewRunID(store.Now())
		if err := store.ImportRun(ctx, run, opt.Project, base, sp); err != nil {
			return Outcome{}, err
		}
	} else {
		got, err := specSHA(ctx, store, run)
		if err != nil {
			return Outcome{}, err
		}
		if got != sp.ContentSHA256 {
			return Outcome{}, fmt.Errorf("run %s: spec changed since import (stored %s, now %s)", run, short(got), short(sp.ContentSHA256))
		}
		rr, err := store.GetRun(ctx, run)
		if err != nil {
			return Outcome{}, err
		}
		if rr.Project != opt.Project {
			return Outcome{}, fmt.Errorf("run %s belongs to project %s, not %s", run, rr.Project, opt.Project)
		}
	}
	runDir := filepath.Join(opt.StateDir, "runs", run)
	for _, d := range runDirs(opt.StateDir, run) {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return Outcome{}, err
		}
	}
	fmt.Fprintf(opt.Stderr, "nr run: run %s, state %s\n", run, opt.StateDir)

	if opt.UsageProbe {
		p := window.Prober{ClaudeBin: opt.Claude, Env: FilterEnv(os.Environ()), Now: store.Now}
		due, err := p.Due(ctx, store)
		if err != nil {
			fmt.Fprintf(opt.Stderr, "nr run: warning: usage probe: %v\n", err)
		} else if due {
			if _, err := p.Probe(ctx, store); err != nil {
				fmt.Fprintf(opt.Stderr, "nr run: warning: usage probe: %v\n", err)
			}
		}
	}

	var mut sync.WaitGroup
	cfg := buildConfig(opt, store, run, runDir, key, &mut)
	rec, err := reconcile.New(cfg)
	if err != nil {
		return Outcome{}, err
	}
	status, err := rec.Run(ctx)
	mut.Wait()
	if err != nil {
		return Outcome{Run: run}, err
	}

	// Bookkeeping below must finish even after a cancel.
	post := context.WithoutCancel(ctx)
	out := Outcome{Run: run, Status: status}
	if status == core.RunComplete || status == core.RunHalted {
		branch, tip, note, err := integrate(post, store, run)
		if err != nil {
			return out, err
		}
		if note != "" {
			notes = append(notes, note)
			fmt.Fprintf(opt.Stderr, "nr run: warning: %s\n", note)
		}
		out.IntegrationBranch, out.IntegrationSHA = branch, tip
	}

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
	out.ReportPath = filepath.Join(runDir, "report.json")
	if err := report.Write(out.ReportPath, rep); err != nil {
		return out, err
	}
	fmt.Fprint(opt.Stdout, report.Text(rep, now))
	return out, nil
}

// buildConfig wires the reconciler to the real parts.
func buildConfig(opt Options, store *state.Store, run, runDir string, key ed25519.PrivateKey, mut *sync.WaitGroup) reconcile.Config {
	base := os.Environ()
	return reconcile.Config{
		Run:          run,
		Project:      opt.Project,
		WorktreeRoot: filepath.Join(opt.StateDir, "worktrees"),
		RunDir:       runDir,
		MaxParallel:  opt.MaxParallel,
		MaxAttempts:  opt.MaxAttempts,
		StallTimeout: opt.StallTimeout,
		RetryDelay:   RetryDelay(opt.RetryBase),
		Store:        store,
		Launcher:     attemptLauncher{next: driver.Exec{}, store: store},
		Verifier:     verifyexec.Exec{NRBin: opt.NRBin, Timeout: opt.VerifyTimeout, OutDir: filepath.Join(runDir, "verify")},
		Workspace:    wt.Git{},
		EventLog:     filepath.Join(runDir, "events.jsonl"),
		Now:          store.Now,
		Model: func(n int) string {
			if n <= 1 {
				return opt.Model
			}
			return opt.RetryModel
		},
		BuildLaunch: func(t state.TaskRow, ref core.AttemptRef, prompt, sessionID, model string, p core.Prepared) core.LaunchRequest {
			return core.LaunchRequest{
				Argv: WorkerArgv(opt.Claude, prompt, sessionID, model, opt.MaxTurns),
				Dir:  p.Dir,
				Env:  WorkerEnv(base, run, t.ID, ref.Attempt),
			}
		},
		OnLine: func(ref core.AttemptRef, line []byte) {
			id := ref.AttemptID
			obs := window.FromLine(line, &id, store.Now())
			if len(obs) == 0 {
				return
			}
			if err := store.RecordWindows(context.Background(), obs); err != nil {
				fmt.Fprintf(opt.Stderr, "nr run: warning: record windows: %v\n", err)
			}
		},
		OnVerdict: func(ctx context.Context, ref core.AttemptRef, req core.VerifyRequest, out core.VerifyOutcome) {
			if key != nil && len(out.VerdictJSON) > 0 {
				if err := sign(ctx, store, key, opt.NRVersion, runDir, ref, out.VerdictJSON); err != nil {
					fmt.Fprintf(opt.Stderr, "nr run: warning: sign %s attempt %d: %v\n", ref.Task, ref.Attempt, err)
				}
			}
			if out.Exit == 0 && out.Result == "pass" && opt.Mutation == MutationAdvisory {
				mut.Add(1)
				go func() {
					defer mut.Done()
					rep := mutation.Run(ctx, mutation.Options{
						Project: req.Project, BaseSHA: req.Base, HeadSHA: req.Head, Gremlins: opt.Gremlins,
						OutPath: filepath.Join(runDir, "mutation", fmt.Sprintf("%s.%d.json", ref.Task, ref.Attempt)),
					})
					b, err := json.Marshal(rep)
					if err == nil {
						err = store.SetMutation(context.WithoutCancel(ctx), ref, b)
					}
					if err != nil {
						fmt.Fprintf(opt.Stderr, "nr run: warning: mutation %s attempt %d: %v\n", ref.Task, ref.Attempt, err)
					}
				}()
			}
		},
	}
}

// sign writes the DSSE envelope for one verdict and records its path.
func sign(ctx context.Context, store *state.Store, key ed25519.PrivateKey, version, runDir string, ref core.AttemptRef, verdictJSON []byte) error {
	var v verify.Verdict
	if err := json.Unmarshal(verdictJSON, &v); err != nil {
		return fmt.Errorf("parse verdict: %w", err)
	}
	env, err := attest.Sign(ctx, key, attest.Input{Run: ref.Run, Attempt: ref.Attempt, Verdict: v, NRVersion: version, Time: store.Now()})
	if err != nil {
		return err
	}
	path := filepath.Join(runDir, "attest", fmt.Sprintf("%s.%d.dsse.json", ref.Task, ref.Attempt))
	if err := attest.WriteEnvelope(path, env); err != nil {
		return err
	}
	return store.SetAttestation(context.WithoutCancel(ctx), ref, path)
}

// IntegrationBranch is the branch passed heads are merged into.
func IntegrationBranch(run string) string { return "nr/" + run + "/integration" }

// integrate merges the passed tasks' head SHAs, in (tier, id) order, into
// nr/<run>/integration from the run base. A merge conflict is returned as a
// note (the branch stays at the last good merge), not an error.
func integrate(ctx context.Context, store *state.Store, run string) (branch, tip, note string, err error) {
	rr, err := store.GetRun(ctx, run)
	if err != nil {
		return "", "", "", err
	}
	tasks, err := store.ListTasks(ctx, run)
	if err != nil {
		return "", "", "", err
	}
	sort.SliceStable(tasks, func(i, j int) bool {
		if tasks[i].Tier != tasks[j].Tier {
			return tasks[i].Tier < tasks[j].Tier
		}
		return tasks[i].ID < tasks[j].ID
	})
	var heads []string
	for _, t := range tasks {
		if t.Status == core.StatusPassed && t.HeadSHA != "" {
			heads = append(heads, t.HeadSHA)
		}
	}
	branch = IntegrationBranch(run)
	tip, err = wt.Git{}.Integrate(ctx, rr.Project, branch, rr.BaseSHA, heads)
	switch {
	case errors.Is(err, core.ErrMergeConflict):
		note = fmt.Sprintf("Integration: merge conflict on %s; the branch holds the passed heads merged before the conflict (%v).", branch, err)
	case err != nil:
		note = fmt.Sprintf("Integration of %s failed: %v", branch, err)
	}
	if tip == "" {
		if tip, err = (wt.Git{}).Head(ctx, rr.Project, branch); err != nil {
			return branch, "", note, nil
		}
	}
	if err := store.SetIntegration(ctx, run, branch, tip); err != nil {
		return branch, tip, note, err
	}
	return branch, tip, note, nil
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
