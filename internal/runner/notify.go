package runner

import (
	"context"
	"path/filepath"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/notify"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// startNotifier starts the notifier of one run: the part of `gosplan run`
// that tells the operator when a task blocks, when a park outlasts
// --notify-after and when the run ends (opt.Night.NotifyCmd, NotifyAfter,
// NotifyTimeout; <runDir>/notify.jsonl). Run calls it once, before the
// reconciler starts, and calls the returned function on every return path
// after the reconciler has stopped; that call delivers every notification
// still owed, the run's end included, and returns.
//
// This file only wires internal/notify to the run: the rules are there.
func startNotifier(ctx context.Context, opt Options, store *state.Store, run, runDir string) (finish func()) {
	logPath := filepath.Join(runDir, "events.jsonl")
	return notify.Start(ctx, notify.Config{
		Run:           run,
		Project:       opt.Project,
		StateDir:      opt.StateDir,
		SpecDir:       opt.SpecDir,
		IntegrationBr: IntegrationBranch(run),
		EventsPath:    logPath,
		NotifyPath:    filepath.Join(runDir, "notify.jsonl"),
		Night:         nightConfig(opt, opt.spec),
		NotifyAfter:   opt.Night.NotifyAfter,
		NotifyCmd:     opt.Night.NotifyCmd,
		NotifyTimeout: opt.Night.NotifyTimeout,
		Stderr:        opt.Stderr,
		EventTime: func(ctx context.Context, eid int64) (time.Time, error) {
			// The time of the transition: the store writes this row in the
			// same transaction as the status change. A read; nothing here
			// writes the store.
			var ts string
			err := store.DB().QueryRowContext(ctx, `SELECT ts FROM events WHERE id = ?`, eid).Scan(&ts)
			if err != nil {
				return time.Time{}, err
			}
			return time.Parse(time.RFC3339Nano, ts)
		},
		BaseSHA: func(ctx context.Context) (string, error) {
			rr, err := store.GetRun(ctx, run)
			if err != nil {
				return "", err
			}
			return rr.BaseSHA, nil
		},
		Flush: func(ctx context.Context) error {
			_, err := store.FlushEvents(ctx, run, logPath)
			return err
		},
	})
}
