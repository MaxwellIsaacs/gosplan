package runner

import (
	"context"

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
// This is the seam OPERATION_STAMINA's base commit left for task 1.b, which
// owns this file. Until that task lands nothing is notified.
func startNotifier(ctx context.Context, opt Options, store *state.Store, run, runDir string) (finish func()) {
	return func() {}
}
