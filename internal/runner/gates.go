package runner

// The real reconcile.GateRunner of the merge and tip gates
// (OPERATION_TOUCHSTONE): the [verify] commands of nightrunner.toml at the
// run base, run by verify.RunGates on one commit, sandboxed like a verify
// command when the sandbox is on.

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/MaxwellIsaacs/gosplan/internal/reconcile"
	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
	"github.com/MaxwellIsaacs/gosplan/internal/verify"
)

// Merge gate modes (--merge-gates).
const (
	MergeGatesOn  = "on"
	MergeGatesOff = "off"
)

// DefaultMergeGateReruns is how many times a red merge or tip gate run is
// rerun before it counts as red. Policy: there is no flake-rate data
// behind 1.
const DefaultMergeGateReruns = 1

// mergeGatesOn resolves --merge-gates ("" = on).
func mergeGatesOn(opt Options) bool { return opt.MergeGates != MergeGatesOff }

// mergeGateReruns resolves --merge-gate-reruns (nil = the policy default).
func mergeGateReruns(opt Options) int {
	if opt.MergeGateReruns == nil {
		return DefaultMergeGateReruns
	}
	return max(*opt.MergeGateReruns, 0)
}

// gateRunner is the runner's reconcile.GateRunner.
type gateRunner struct {
	project string
	// runBase returns the run base (the commit whose nightrunner.toml names
	// the commands).
	runBase func(ctx context.Context) (string, error)
	// profilePath is the run's verify profile template; "" = unsandboxed.
	profilePath string
	cacheDir    string // verify cache partition; "" = no cache

	once sync.Once
	cmds []verify.Command
	tmpl *sandbox.Profile
	err  error
}

var _ reconcile.GateRunner = (*gateRunner)(nil)

// load reads the commands and the sandbox profile once, at first use.
func (g *gateRunner) load(ctx context.Context) error {
	g.once.Do(func() {
		base, err := g.runBase(ctx)
		if err != nil {
			g.err = fmt.Errorf("gates: run base: %w", err)
			return
		}
		cfg, err := verify.LoadConfig(gitx.Repo{Dir: g.project}, base)
		if err != nil {
			g.err = fmt.Errorf("gates: %w", err)
			return
		}
		g.cmds = cfg.Commands()
		if g.profilePath != "" {
			if g.tmpl, err = verify.LoadSandboxProfile(g.profilePath); err != nil {
				g.err = fmt.Errorf("gates: %w", err)
			}
		}
	})
	return g.err
}

func (g *gateRunner) Tree(ctx context.Context, commit string) (string, error) {
	return gitx.Repo{Dir: g.project}.TreeSHA(commit)
}

// Run runs every command once on commit, each limited to its configured
// timeout: a gate is red when its exit code is not 0 or it hit that timeout.
// A rerun neither reads nor writes the verify cache (see GateRunner).
func (g *gateRunner) Run(ctx context.Context, commit, logTag, logDir string, rerun bool) (reconcile.GateResult, error) {
	if err := g.load(ctx); err != nil {
		return reconcile.GateResult{}, err
	}
	cacheDir := g.cacheDir
	if rerun {
		cacheDir = ""
	}
	res, err := verify.RunGates(ctx, gitx.Repo{Dir: g.project}, commit, g.cmds, logDir, verify.GateOptions{
		Sandbox:  g.tmpl,
		Cap:      func(t time.Duration) time.Duration { return t },
		LogTag:   logTag,
		CacheDir: cacheDir,
	})
	if err != nil {
		return reconcile.GateResult{}, err
	}
	var out reconcile.GateResult
	for _, r := range res {
		out.Details = append(out.Details, reconcile.GateCommand{Name: r.Name, ExitCode: r.ExitCode,
			DurationMS: r.Duration.Milliseconds(), TimedOut: r.TimedOut, Log: r.Log, Cached: r.Cached})
		if r.ExitCode != 0 || r.TimedOut {
			out.Failed = append(out.Failed, "cmd:"+r.Name)
		}
	}
	return out, nil
}

// applyGates sets the merge and tip gate fields of cfg: Gates (nil with
// --merge-gates off), GateReruns, RunBaseGreen. profilePath is the run's
// verify profile ("" = sandbox off); cacheDir the verify cache partition.
func applyGates(opt Options, cfg *reconcile.Config, store *state.Store, run, profilePath, cacheDir string) {
	cfg.GateReruns = mergeGateReruns(opt)
	// Preflight's base gates passed on the run base in this process: a new
	// run (not a resume) that ran preflight without --skip-base-gates.
	cfg.RunBaseGreen = opt.RunID == "" && !opt.SkipPreflight && !opt.SkipBaseGates
	cfg.Gates = nil
	if !mergeGatesOn(opt) {
		return
	}
	cfg.Gates = &gateRunner{
		project: opt.Project,
		runBase: func(ctx context.Context) (string, error) {
			rr, err := store.GetRun(ctx, run)
			if err != nil {
				return "", err
			}
			return rr.BaseSHA, nil
		},
		profilePath: profilePath,
		cacheDir:    cacheDir,
	}
}
