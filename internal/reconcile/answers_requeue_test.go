package reconcile

import (
	"context"
	"testing"
	"time"
)

// A negative RequeueAfter (a backoff deadline that passed while the step
// ran) requeues the key at once. Before, the key was dropped, and a task
// backed off after a could-not-verify was never reconciled again: the
// answer step on the run key made that step slow enough to hit it
// (TestAdmissionHarvestOnce hung until its 40 s abort).
func TestRequeueNegativeWaitRequeuesAtOnce(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	r, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer r.queue.ShutDown()
	calls := 0
	r.reconcileFn = func(ctx context.Context, key string) (Result, error) {
		calls++
		if calls == 1 {
			return Result{RequeueAfter: -10 * time.Millisecond}, nil
		}
		return Result{}, nil
	}
	const key = "task/1.a"
	r.queue.Add(key)
	r.processNextWorkItem(context.Background())
	if n := r.queue.Len(); n != 1 {
		t.Fatalf("queue length after a negative RequeueAfter = %d, want 1 (the key requeued at once)", n)
	}
	r.processNextWorkItem(context.Background())
	if calls != 2 {
		t.Errorf("Reconcile calls = %d, want 2", calls)
	}
	if n := r.queue.Len(); n != 0 {
		t.Errorf("queue length after a zero RequeueAfter = %d, want 0 (done)", n)
	}
}
