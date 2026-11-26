package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/reconcile"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
	"github.com/MaxwellIsaacs/gosplan/internal/wt"
)

// CleanOptions selects which runs' worktrees `gosplan clean` removes.
type CleanOptions struct {
	StateDir string
	Run      string // this run only; ended, or aborted (resumable) with a warning
	Ended    bool   // every complete or halted run
	DryRun   bool   // report, remove nothing
}

// CleanedRun is the outcome for one run.
type CleanedRun struct {
	Run, Status string
	Worktrees   []string // task worktree dirs found
	Bytes       int64    // their size on disk before removal
	Removed     bool     // false for a dry run or a refusal
	Refused     string   // why nothing was removed, if refused
	Warnings    []string
}

// CleanResult is what `gosplan clean` did.
type CleanResult struct {
	Runs  []CleanedRun
	Bytes int64 // total removed (or removable, in a dry run)
}

// Clean removes the task worktrees of ended runs (`git worktree remove
// --force`, then `git worktree prune`) and the run's worktree directory
// under <state>/worktrees. Branches, gosplan.db, events.jsonl, verdicts and
// reports are kept: the worktrees are rebuildable from the branches, and
// one project's state dir reached 11 GB of them before runs halted
// disk_low. A run whose lock is held (a live gosplan run) or that is still
// `running` is refused; an aborted run is removed only when named with Run,
// since `--run ID` could still resume it.
func Clean(ctx context.Context, opt CleanOptions) (CleanResult, error) {
	var res CleanResult
	if (opt.Run == "") == !opt.Ended {
		return res, errors.New("give exactly one of --run ID or --ended")
	}
	db := filepath.Join(opt.StateDir, "gosplan.db")
	store, err := state.OpenReadOnly(db)
	if err != nil {
		return res, err
	}
	defer store.Close()
	var runs []state.RunRow
	if opt.Run != "" {
		rr, err := store.GetRun(ctx, opt.Run)
		if err != nil {
			return res, err
		}
		runs = []state.RunRow{rr}
	} else if runs, err = store.ListRuns(ctx); err != nil {
		return res, err
	}
	for _, rr := range runs {
		if opt.Ended && !reconcile.Ended(rr.Status) {
			continue
		}
		c := cleanOne(ctx, opt, rr)
		res.Runs = append(res.Runs, c)
		if c.Refused == "" {
			res.Bytes += c.Bytes
		}
	}
	return res, nil
}

func cleanOne(ctx context.Context, opt CleanOptions, rr state.RunRow) CleanedRun {
	c := CleanedRun{Run: rr.ID, Status: rr.Status}
	root := filepath.Join(opt.StateDir, "worktrees", rr.ID)
	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.Refused = err.Error()
		return c
	}
	for _, e := range entries {
		if e.IsDir() {
			c.Worktrees = append(c.Worktrees, filepath.Join(root, e.Name()))
		}
	}
	sort.Strings(c.Worktrees)
	c.Bytes = dirSize(root)
	switch {
	case rr.Status == core.RunRunning:
		c.Refused = "run is running (resume it with --run, or wait for it to end)"
		return c
	case rr.Status == core.RunAborted && opt.Run == "":
		c.Refused = "run is aborted and resumable; name it with --run to clean it anyway"
		return c
	}
	// A live gosplan run holds <run>/lock; a lock we can take is free.
	unlock, err := lockRun(filepath.Join(opt.StateDir, "runs", rr.ID), rr.ID, false)
	if err != nil {
		c.Refused = err.Error()
		return c
	}
	defer unlock()
	if rr.Status == core.RunAborted {
		c.Warnings = append(c.Warnings, "aborted run: its worktrees are removed; a later --run resume recreates them from the branches")
	}
	if opt.DryRun || len(entries) == 0 {
		return c
	}
	g := wt.Git{}
	for _, dir := range c.Worktrees {
		if err := g.Remove(ctx, rr.Project, dir); err != nil {
			// Not a registered worktree any more (pruned, project moved):
			// the directory still holds the space, so drop it and prune.
			c.Warnings = append(c.Warnings, fmt.Sprintf("%s: git worktree remove: %v; removed the directory", dir, err))
			if err := os.RemoveAll(dir); err != nil {
				c.Refused = err.Error()
				return c
			}
			_ = g.Remove(ctx, rr.Project, dir) // prune only
		}
	}
	if err := os.RemoveAll(root); err != nil {
		c.Refused = err.Error()
		return c
	}
	c.Removed = true
	return c
}

// dirSize sums the file sizes under dir (0 if it does not exist).
func dirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			n += info.Size()
		}
		return nil
	})
	return n
}
