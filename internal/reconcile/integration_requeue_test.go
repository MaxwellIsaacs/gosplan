package reconcile

import (
	"context"
	"testing"
	"time"
)

// A deadline that is due exactly now requeues the key at once. Before,
// adm.NotBefore.Sub(now) and retryAt.Sub(now) gave a zero RequeueAfter
// there, which processNextWorkItem reads as "done" and drops the key.
func TestRequeueAtDueDeadlineRequeuesAtOnce(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	if got := requeueAt(now.Add(time.Second), now).RequeueAfter; got != time.Second {
		t.Errorf("future deadline: RequeueAfter %v, want 1s", got)
	}
	for _, at := range []time.Time{now, now.Add(-time.Second)} {
		if got := requeueAt(at, now).RequeueAfter; got >= 0 {
			t.Errorf("due deadline %v: RequeueAfter %v, want negative (requeue at once)", at.Sub(now), got)
		}
	}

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
			return requeueAt(now, now), nil
		}
		return Result{}, nil
	}
	r.queue.Add("task/1.a")
	r.processNextWorkItem(context.Background())
	if n := r.queue.Len(); n != 1 {
		t.Fatalf("queue length after a deadline due exactly now = %d, want 1 (requeued at once)", n)
	}
}
