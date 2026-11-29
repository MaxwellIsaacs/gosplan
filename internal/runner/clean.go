package runner

import (
	"context"
	"fmt"
	"io"
	"path/filepath"

	"github.com/BurntSushi/toml"

	"github.com/MaxwellIsaacs/gosplan/internal/clean"
	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/MaxwellIsaacs/gosplan/internal/verify"
)

// CleanConfig is the [clean] table of nightrunner.toml, read from the run
// base like [env]:
//
//	[clean]
//	sweep_caches_on_pass = true  # delete target/, node_modules/, ... of a task once it passes
//	reclaim_on_disk_low = true   # under --min-free-disk, sweep passed tasks' caches before halting
//
// Both are off by default. Caches are the regenerable build dirs of
// internal/clean (never a dir holding a git-tracked file); the worktree,
// its branch and the run's records stay.
type CleanConfig struct {
	SweepCachesOnPass bool `toml:"sweep_caches_on_pass"`
	ReclaimOnDiskLow  bool `toml:"reclaim_on_disk_low"`
}

// LoadCleanConfig reads [clean] from nightrunner.toml at base. A missing
// file or table is the zero config.
func LoadCleanConfig(project, base string) (CleanConfig, error) {
	src, ok, err := gitx.Repo{Dir: project}.ShowFile(base, verify.ConfigPath)
	if err != nil || !ok {
		return CleanConfig{}, err
	}
	var c struct {
		Clean CleanConfig `toml:"clean"`
	}
	if _, err := toml.Decode(src, &c); err != nil {
		return CleanConfig{}, fmt.Errorf("%s at %s: %w", verify.ConfigPath, short(base), err)
	}
	return c.Clean, nil
}

// sweepPassed deletes the caches of a task that just passed.
func sweepPassed(ctx context.Context, stateDir, project, run, task string, w io.Writer) {
	dir := filepath.Join(stateDir, "worktrees", run, task)
	freed, err := clean.SweepTask(ctx, stateDir, project, dir)
	if err != nil {
		fmt.Fprintf(w, "gosplan run: warning: sweep caches of %s: %v\n", task, err)
	}
	if freed > 0 {
		fmt.Fprintf(w, "gosplan run: clean: swept %s of caches from passed task %s\n", clean.HumanBytes(freed), task)
	}
}

// reclaimDisk is reconcile.Config.ReclaimDisk: it sweeps the caches of
// passed tasks in every run of the state dir that is not live (this run
// included), but only if together they free need bytes.
func reclaimDisk(stateDir, project, run string, w io.Writer) func(ctx context.Context, need int64) (int64, string) {
	return func(ctx context.Context, need int64) (int64, string) {
		opt := clean.Options{StateDir: stateDir, Project: project, CachesOnly: true, SelfRun: run, TempDir: "-"}
		plan, err := clean.Scan(ctx, opt)
		if err != nil {
			return 0, "reclaim: " + err.Error()
		}
		if plan.Total < need {
			return 0, fmt.Sprintf("reclaim skipped: caches of passed tasks would free only %s of the %s needed",
				clean.HumanBytes(plan.Total), clean.HumanBytes(need))
		}
		res := clean.Apply(ctx, opt, plan)
		fmt.Fprintf(w, "gosplan run: clean: disk under the floor; reclaimed %s from %d cache dir(s) of passed tasks\n",
			clean.HumanBytes(res.Freed), len(res.Removed))
		if res.Freed < need {
			return res.Freed, fmt.Sprintf("reclaimed %s of caches, not enough", clean.HumanBytes(res.Freed))
		}
		return res.Freed, ""
	}
}
