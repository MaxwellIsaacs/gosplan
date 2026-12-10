package reconcile

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
)

// slotsRun runs three independent tasks whose verify takes 300ms, and
// returns the most verifies that overlapped.
func slotsRun(t *testing.T, maxParallel, slots int) (*harness, int32) {
	t.Helper()
	h := harnessOf(t, []taskDef{{"1.a", 1, nil}, {"1.b", 1, nil}, {"1.c", 1, nil}})
	h.cfg.MaxParallel = maxParallel
	h.cfg.Night = NightConfig{VerifySlots: slots}
	var cur, peak atomic.Int32
	h.v.outcomeReq = func(req core.VerifyRequest) core.VerifyOutcome {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(300 * time.Millisecond)
		cur.Add(-1)
		return passOutcome
	}
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("outcome %+v", o)
	}
	return h, peak.Load()
}

func TestSlotsVerifySlotsBoundOverlap(t *testing.T) {
	if _, p := slotsRun(t, 3, 1); p != 1 {
		t.Errorf("VerifySlots 1: %d verifies overlapped", p)
	}
	if _, p := slotsRun(t, 3, 2); p != 2 {
		t.Errorf("VerifySlots 2: peak %d verifies, want 2", p)
	}
	if _, p := slotsRun(t, 3, 0); p != 3 {
		t.Errorf("VerifySlots 0 (no separate cap): peak %d, want 3", p)
	}
	if _, p := slotsRun(t, 2, 5); p != 2 {
		t.Errorf("VerifySlots 5 above MaxParallel 2: peak %d, want 2 (the same as equal)", p)
	}
}

// With --max-parallel 2 the third worker starts while a verify waits for
// the slot: the waiting verify holds no worker slot.
func TestSlotsWaitingVerifyHoldsNoWorkerSlot(t *testing.T) {
	h, _ := slotsRun(t, 2, 1)
	ls, _ := h.l.snapshot()
	if len(ls) != 3 {
		t.Fatalf("%d launches", len(ls))
	}
	h.v.mu.Lock()
	second := h.v.times[1]
	h.v.mu.Unlock()
	if !ls[2].at.Before(second) {
		t.Errorf("the third worker launched at %s, after the second verify started (%s): a waiting verify held a worker slot", ls[2].at, second)
	}
}

// The merge gate runs and the tip gate run take a verify slot like any
// verify: with one slot nothing overlaps.
func TestSlotsGateRunsTakeASlot(t *testing.T) {
	h := gateDiamond(t)
	h.cfg.MaxParallel = 3
	h.cfg.Night = NightConfig{VerifySlots: 1}
	var cur, peak atomic.Int32
	enter := func() {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
	}
	g := &fakeGates{delay: 150 * time.Millisecond}
	g.onRun = func(start bool) {
		if start {
			enter()
		} else {
			cur.Add(-1)
		}
	}
	h.cfg.Gates = g
	h.v.outcomeReq = func(req core.VerifyRequest) core.VerifyOutcome {
		enter()
		time.Sleep(150 * time.Millisecond)
		cur.Add(-1)
		return passOutcome
	}
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("outcome %+v", o)
	}
	if len(g.all()) < 2 {
		t.Fatalf("gate runs %v, want the merge gate and the tip gate", g.all())
	}
	if peak.Load() != 1 {
		t.Errorf("peak %d verifies and gate runs together, want 1", peak.Load())
	}
}
