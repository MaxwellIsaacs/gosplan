package reconcile

import (
	"context"
	"errors"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
)

// While a failed launch's backoff park is not open yet (infraSettling), no
// worker starts. The failure frees its slot in its own transaction and
// opens the park in a later one; a second queue worker that took the slot in
// between launched inside the backoff (TestParkInfraBackoffEscalatesAndResets
// failed 36 runs of 40 on one CPU). Both places that start a worker hold
// back: reconcilePending (a start that has not planned one yet) and
// dispatch's transaction (a start that passed the check just before).
func TestInfraSettlingHoldsWorkerStarts(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, task("1.a", 1))
	r, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.load(ctx); err != nil {
		t.Fatal(err)
	}
	snap := r.snapshot()
	row := *snap.tasks["1.a"]

	done := r.settleInfra(snap, "1.a")
	res, err := r.reconcilePending(ctx, snap, row)
	if err != nil || res != (Result{}) {
		t.Fatalf("reconcilePending while settling = %+v, %v; want Result{} (dropped: the failure's step Adds the key)", res, err)
	}
	if _, err := r.dispatch(ctx, snap, row); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("dispatch while settling: err %v, want core.ErrConflict", err)
	}
	if func() int { l, _ := h.l.snapshot(); return len(l) }() != 0 {
		t.Fatalf("a worker launched while a backoff park was being opened")
	}
	if got := r.snapshot().tasks["1.a"].Status; got != core.StatusPending {
		t.Fatalf("1.a is %s after the held starts, want pending", got)
	}

	done()
	done() // closing twice is harmless
	if n := r.infraSettling.Load(); n != 0 {
		t.Fatalf("infraSettling = %d after done, want 0", n)
	}
	if r.queue.Len() == 0 {
		t.Errorf("done did not re-add the pending keys: the held tasks would never be asked again")
	}
}
