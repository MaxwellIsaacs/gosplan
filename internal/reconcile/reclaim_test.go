package reconcile

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
)

// TestReconcileDiskLowReclaimAvoidsHalt: under the floor, ReclaimDisk runs
// first; when it frees enough the run goes on and completes.
func TestReconcileDiskLowReclaimAvoidsHalt(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	h.cfg.MinFreeDisk = 3 << 30
	var free atomic.Int64
	free.Store(1 << 30)
	var calls atomic.Int32
	h.cfg.DiskFree = func() (int64, string, error) { return free.Load(), "/state", nil }
	h.cfg.ReclaimDisk = func(_ context.Context, need int64) (int64, string) {
		calls.Add(1)
		if need != 2<<30 {
			t.Errorf("need = %d, want 2 GB", need)
		}
		free.Store(5 << 30)
		return 4 << 30, ""
	}
	o := h.runOutcome()
	if o.Status != core.RunComplete {
		t.Fatalf("outcome = %s %q, want complete after reclaiming", o.Status, o.Reason)
	}
	if calls.Load() != 1 {
		t.Errorf("ReclaimDisk called %d times, want 1", calls.Load())
	}
}

// TestReconcileDiskLowReclaimNotEnoughHalts: a reclaim that cannot free
// enough still halts disk_low, with its note in the reason.
func TestReconcileDiskLowReclaimNotEnoughHalts(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	h.cfg.MinFreeDisk = 3 << 30
	h.cfg.DiskFree = func() (int64, string, error) { return 1 << 30, "/state", nil }
	h.cfg.ReclaimDisk = func(context.Context, int64) (int64, string) {
		return 0, "caches would free only 10 MB"
	}
	h.l.script = func(string, int) step { return step{hang: true, heartbeat: 20 * time.Millisecond} }
	o := h.runOutcome()
	if o.Status != core.RunHalted || !strings.HasPrefix(o.Reason, ReasonDiskLow+": 1.0 GB free on /state") ||
		!strings.Contains(o.Reason, "caches would free only 10 MB") {
		t.Fatalf("outcome = %s %q, want halted disk_low with the reclaim note", o.Status, o.Reason)
	}
}
