package reconcile

// Parks (OPERATION_STAMINA): the run, or one task, starts nothing (or
// nothing of one class) and waits, to resume by itself. A park never changes
// a task's status, never charges an attempt and never kills a process; a
// halt ends the run. Every wait for a park condition, and every `park`
// event, goes through beginPark and endPark.
//
// The kinds (events.Park*):
//
//	kind            begins                                   stops            held back by          ends
//	credential      LaunchReady says not ready               worker starts    not_before (retryAt)  the dispatch whose LaunchReady says ready
//	usage_limit     a worker is refused by the usage limit   worker starts    not_before (until)    the first dispatch at or after until
//	disk            free space under DiskSoftFloor           workers, verifies, gates   the gate    free space back at the soft floor
//	infrastructure  the k-th failed launch, k < the budget   worker starts    the gate              until
//	verifier        the k-th could-not-verify, k < the max   verifies, gates  the gate              until
//	memory          (admission)                              by admission itself
//	answer          (a blocked task waits for the operator)  nothing
//
// Locks: parkTable.op serialises beginPark/endPark and is held across their
// apply, so it is never taken while holding stateMu, r.mu or the gate lock
// g.mu. parkTable.mu is a leaf guarding the map; openPark and parkGate take
// nothing else and write nothing, so they may be called under r.mu and g.mu.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/clean"
	"github.com/MaxwellIsaacs/gosplan/internal/events"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// ReasonParkedTooLong halts a run whose disk, memory or credential park
// stayed open for NightConfig.MaxPark.
const ReasonParkedTooLong = "parked_too_long"

// parkStops is the classes of start a run-level park holds back.
type parkStops uint8

const (
	stopsWorkers parkStops = 1 << iota
	stopsVerifies
	stopsGates // merge and tip gate runs
)

type park struct {
	Kind    string // events.Park*
	Task    string // "" = run-level
	Reason  string
	Until   time.Time     // zero = not known
	Recheck time.Duration // 0 = waits only for Until
	Rule    string        // answer parks only
	Since   time.Time     // set by beginPark: the begin event's time (this process)

	// Backoff, when set, makes beginPark take Until = the begin event's
	// time + Backoff, so a backoff's until is exact against its event.
	Backoff time.Duration
}

type parkKey struct{ kind, task string }

// parkTable is the in-memory table of open parks. It changes only after the
// transaction that wrote the matching event committed.
type parkTable struct {
	op sync.Mutex // serialises beginPark/endPark, held across their apply
	// givenUp (under op) is set when --max-park gives up on a park: the run
	// halts next, and no park may open in the gap between that park's end
	// and the halt (a dispatch would otherwise reopen the same park).
	givenUp bool

	mu        sync.Mutex // leaf: guards open and reclaimed
	open      map[parkKey]park
	reclaimed bool // the disk park's one reclaim has run
}

func newParkTable() *parkTable { return &parkTable{open: map[parkKey]park{}} }

// gateKinds maps a kind to the classes the gate holds back; notBeforeKinds
// hold worker starts through not_before instead (the dispatch path is where
// they are asked and ended, so a gate in front of it would stop the recheck
// itself), and only the liveness exemption sees them.
func gateStops(kind string) parkStops {
	switch kind {
	case events.ParkDisk:
		return stopsWorkers | stopsVerifies | stopsGates
	case events.ParkInfrastructure:
		return stopsWorkers
	case events.ParkVerifier:
		return stopsVerifies | stopsGates
	}
	return 0
}

func notBeforeStops(kind string) parkStops {
	switch kind {
	case events.ParkCredential, events.ParkUsageLimit:
		return stopsWorkers
	}
	return 0
}

// parkBackoff is min(base * 2^(k-1), cap) for k >= 1; a cap below base
// counts as base; base 0 gives 0 (no park). The doubling stops at the cap,
// so it never overflows.
func parkBackoff(base, cap time.Duration, k int) time.Duration {
	if base <= 0 {
		return 0
	}
	if cap < base {
		cap = base
	}
	d := base
	for i := 1; i < k; i++ {
		if d >= cap || d > cap/2 {
			return cap
		}
		d *= 2
	}
	return min(d, cap)
}

func (r *Reconciler) parkStderr() io.Writer {
	if r.cfg.Night.Stderr != nil {
		return r.cfg.Night.Stderr
	}
	return os.Stderr
}

// announces reports whether the operator is told when a park of this kind
// begins and ends. The credential park prints its own reason (credpark.go).
func announces(kind string) bool {
	switch kind {
	case events.ParkDisk, events.ParkInfrastructure, events.ParkVerifier:
		return true
	}
	return false
}

// appendParkEvent writes one park event (state "begin" or "end") in tx.
func appendParkEvent(tx *sql.Tx, now time.Time, run string, p park, st, reason string) error {
	d := events.ParkData{Kind: p.Kind, State: st, Reason: reason}
	if st == events.ParkBegin {
		if !p.Until.IsZero() {
			d.Until = p.Until.UTC().Format(time.RFC3339Nano)
		}
		d.RecheckSeconds = p.Recheck.Seconds()
		d.Rule = p.Rule
	}
	return state.AppendEvent(tx, now, run, p.Task, events.Park, d)
}

// beginPark opens p and writes its begin event; nothing happens when a park
// of the same kind and task is already open.
func (r *Reconciler) beginPark(ctx context.Context, p park) error {
	t := r.parks
	t.op.Lock()
	defer t.op.Unlock()
	if t.givenUp {
		return nil
	}
	if _, ok := r.openPark(p.Kind, p.Task); ok {
		return nil
	}
	var at time.Time
	err := r.apply(ctx, func(x *txn) error {
		at = x.now
		if p.Backoff > 0 {
			p.Until = x.now.Add(p.Backoff)
		}
		return appendParkEvent(x.tx, x.now, r.cfg.Run, p, events.ParkBegin, p.Reason)
	})
	if err != nil {
		return err
	}
	p.Since = at
	t.mu.Lock()
	t.open[parkKey{p.Kind, p.Task}] = p
	if p.Kind == events.ParkDisk {
		t.reclaimed = false
	}
	t.mu.Unlock()
	if announces(p.Kind) {
		fmt.Fprintf(r.parkStderr(), "gosplan run: parked (%s): %s\n", p.Kind, p.Reason)
	}
	return r.afterStep(ctx)
}

// endPark closes the open park of kind and task, with why as the end's
// reason; nothing happens when none is open.
func (r *Reconciler) endPark(ctx context.Context, kind, task, why string) error {
	t := r.parks
	t.op.Lock()
	defer t.op.Unlock()
	return r.endParkLocked(ctx, kind, task, why)
}

// giveUpPark is endPark for --max-park: under the same op hold it marks the
// table given up, so no park opens before the halt that follows.
func (r *Reconciler) giveUpPark(ctx context.Context, kind, task, why string) error {
	t := r.parks
	t.op.Lock()
	defer t.op.Unlock()
	t.givenUp = true
	return r.endParkLocked(ctx, kind, task, why)
}

// endParkLocked is endPark with t.op held.
func (r *Reconciler) endParkLocked(ctx context.Context, kind, task, why string) error {
	t := r.parks
	p, ok := r.openPark(kind, task)
	if !ok {
		return nil
	}
	err := r.apply(ctx, func(x *txn) error {
		return appendParkEvent(x.tx, x.now, r.cfg.Run, p, events.ParkEnd, why)
	})
	if err != nil {
		return err
	}
	t.mu.Lock()
	delete(t.open, parkKey{kind, task})
	t.mu.Unlock()
	if announces(kind) {
		fmt.Fprintf(r.parkStderr(), "gosplan run: park ended (%s): %s\n", kind, why)
	}
	return r.afterStep(ctx)
}

func (r *Reconciler) openPark(kind, task string) (park, bool) {
	t := r.parks
	t.mu.Lock()
	defer t.mu.Unlock()
	p, ok := t.open[parkKey{kind, task}]
	return p, ok
}

// openParks is a copy of the open parks.
func (r *Reconciler) openParks() []park {
	t := r.parks
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]park, 0, len(t.open))
	for _, p := range t.open {
		out = append(out, p)
	}
	return out
}

// parkGate reports whether an open run-level park held back by the gate
// stops class, and how long to wait: Until - now for a park with an until,
// else pollInterval. A park whose until has passed holds nothing back.
func (r *Reconciler) parkGate(class parkStops, now time.Time) (wait time.Duration, held bool) {
	for _, p := range r.openParks() {
		if p.Task != "" || gateStops(p.Kind)&class == 0 {
			continue
		}
		w := pollInterval
		if !p.Until.IsZero() {
			if !p.Until.After(now) {
				continue
			}
			w = p.Until.Sub(now)
		}
		if !held || w < wait {
			wait = w
		}
		held = true
	}
	return wait, held
}

// parkExempts reports whether an open run-level park explains why nothing of
// class starts: any kind that stops it, the not_before kinds included.
// liveness uses it.
func (r *Reconciler) parkExempts(class parkStops, now time.Time) bool {
	if _, held := r.parkGate(class, now); held {
		return true
	}
	for _, p := range r.openParks() {
		if p.Task == "" && notBeforeStops(p.Kind)&class != 0 {
			return true
		}
	}
	return false
}

// endExpiredPark ends the open run-level park of kind when its until has
// passed. No lock may be held.
func (r *Reconciler) endExpiredPark(ctx context.Context, kind, why string, now time.Time) error {
	p, ok := r.openPark(kind, "")
	if !ok || p.Until.IsZero() || p.Until.After(now) {
		return nil
	}
	return r.endPark(ctx, kind, "", why)
}

// infraBackoff (after noteInfra returned k, below the budget): ends the
// infrastructure park still open and begins the backoff of failure k.
func (r *Reconciler) infraBackoff(ctx context.Context, k int, what string) error {
	n := r.cfg.Night
	d := parkBackoff(n.InfraBackoffBase, n.InfraBackoffCap, k)
	if d <= 0 {
		return nil
	}
	if err := r.endPark(ctx, events.ParkInfrastructure, "", fmt.Sprintf("failure %d in a row: backing off again", k)); err != nil {
		return err
	}
	return r.beginPark(ctx, park{
		Kind:    events.ParkInfrastructure,
		Reason:  fmt.Sprintf("%d infrastructure failure(s) in a row, no worker launched; last: %s", k, firstLine(what)),
		Backoff: d,
	})
}

// verifierBackoff begins the verifier park of could-not-verify result k and
// returns its until (zero when backoff is off). The caller has already
// decided that the result does not halt.
func (r *Reconciler) verifierBackoff(ctx context.Context, k int, detail string) (time.Time, error) {
	n := r.cfg.Night
	d := parkBackoff(n.InfraBackoffBase, n.InfraBackoffCap, k)
	if d <= 0 {
		return time.Time{}, nil
	}
	if err := r.endPark(ctx, events.ParkVerifier, "", fmt.Sprintf("could-not-verify %d in a row: backing off again", k)); err != nil {
		return time.Time{}, err
	}
	err := r.beginPark(ctx, park{
		Kind:    events.ParkVerifier,
		Reason:  fmt.Sprintf("%d consecutive could-not-verify result(s); last: %s", k, firstLine(detail)),
		Backoff: d,
	})
	if err != nil {
		return time.Time{}, err
	}
	p, _ := r.openPark(events.ParkVerifier, "")
	return p.Until, nil
}

// noteUsagePark opens the usage-limit park after usageLimitPark committed;
// one already open keeps its begin and the later until.
func (r *Reconciler) noteUsagePark(ctx context.Context, until time.Time, reason string) error {
	t := r.parks
	t.mu.Lock()
	k := parkKey{events.ParkUsageLimit, ""}
	if p, ok := t.open[k]; ok {
		if until.After(p.Until) {
			p.Until = until
			t.open[k] = p
		}
		t.mu.Unlock()
		return nil
	}
	t.mu.Unlock()
	return r.beginPark(ctx, park{Kind: events.ParkUsageLimit, Reason: reason, Until: until})
}

// endUsagePark ends the usage-limit park once its reset has passed: called
// by a dispatch about to launch.
func (r *Reconciler) endUsagePark(ctx context.Context, now time.Time) error {
	p, ok := r.openPark(events.ParkUsageLimit, "")
	if !ok || p.Until.After(now) {
		return nil
	}
	return r.endPark(ctx, events.ParkUsageLimit, "", fmt.Sprintf("the reset at %s passed", p.Until.UTC().Format(time.RFC3339)))
}

// parkTick is the run key's park work, after the disk checks: the disk
// park, the end of backoffs whose until passed, and --max-park. It reports
// whether it halted the run.
func (r *Reconciler) parkTick(ctx context.Context) (halted bool, err error) {
	if err := r.diskPark(ctx); err != nil {
		return errors.Is(err, errHalted), err
	}
	now := r.cfg.Now()
	for _, kind := range []string{events.ParkInfrastructure, events.ParkVerifier} {
		if err := r.endExpiredPark(ctx, kind, "backoff over", now); err != nil {
			return errors.Is(err, errHalted), err
		}
	}
	if maxPark := r.cfg.Night.MaxPark; maxPark > 0 {
		for _, p := range r.openParks() {
			switch p.Kind {
			case events.ParkDisk, events.ParkMemory, events.ParkCredential:
			default:
				continue
			}
			open := now.Sub(p.Since)
			if open < maxPark {
				continue
			}
			shown := open.Round(time.Second)
			if err := r.giveUpPark(ctx, p.Kind, p.Task, fmt.Sprintf("given up after %s (--max-park)", shown)); err != nil {
				return errors.Is(err, errHalted), err
			}
			r.halt(ctx, fmt.Sprintf("%s: %s for %s (--max-park): %s", ReasonParkedTooLong, p.Kind, shown, p.Reason))
			return true, nil
		}
	}
	return false, nil
}

// diskPark is the soft floor: free space under DiskSoftFloor (and not under
// MinFreeDisk, whose halt ran first) begins the disk park, free space back at
// the floor ends it. A failed measurement changes nothing.
func (r *Reconciler) diskPark(ctx context.Context) error {
	c := r.cfg
	if c.DiskFree == nil || c.Night.DiskSoftFloor <= 0 {
		return nil
	}
	free, at, err := c.DiskFree()
	if err != nil {
		return nil
	}
	floor := c.Night.DiskSoftFloor
	_, open := r.openPark(events.ParkDisk, "")
	switch {
	case free >= floor:
		if !open {
			return nil
		}
		return r.endPark(ctx, events.ParkDisk, "",
			fmt.Sprintf("%s free on %s, at or over the %s soft floor", clean.HumanBytes(free), at, clean.HumanBytes(floor)))
	case c.MinFreeDisk > 0 && free < c.MinFreeDisk:
		return nil
	case open:
		return nil
	}
	err = r.beginPark(ctx, park{
		Kind: events.ParkDisk, Recheck: pollInterval,
		Reason: fmt.Sprintf("%s free on %s, under the %s soft floor (--disk-soft-floor)", clean.HumanBytes(free), at, clean.HumanBytes(floor)),
	})
	if err != nil {
		return err
	}
	t := r.parks
	t.mu.Lock()
	first := !t.reclaimed
	t.reclaimed = true
	t.mu.Unlock()
	if first && c.ReclaimDisk != nil {
		c.ReclaimDisk(ctx, floor-free) // kills nothing
	}
	return nil
}
