package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/events"
)

// ---------- helpers ----------

// liveRun is a Reconciler running in the background.
type liveRun struct {
	r      *Reconciler
	cancel context.CancelFunc
	done   chan struct{}
	status string
	err    error
}

func startLive(t *testing.T, cfg Config) *liveRun {
	t.Helper()
	r, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	l := &liveRun{r: r, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(l.done)
		l.status, l.err = r.Run(ctx)
	}()
	t.Cleanup(func() { cancel(); <-l.done })
	return l
}

func (l *liveRun) stop() {
	l.cancel()
	<-l.done
}

func (l *liveRun) wait(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case <-l.done:
	case <-time.After(d):
		t.Fatalf("run did not end within %s", d)
	}
	if l.err != nil {
		t.Fatalf("Run: %v", l.err)
	}
}

func waitCond(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	end := time.Now().Add(d)
	for !cond() {
		if time.Now().After(end) {
			t.Fatalf("timed out after %s waiting for %s", d, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type parkEv struct {
	idx  int // index in the event log
	ts   time.Time
	task string
	d    events.ParkData
}

func logOf(t *testing.T, h *harness) []events.Event {
	t.Helper()
	evs, err := events.ReadFile(h.cfg.EventLog)
	if errors.Is(err, os.ErrNotExist) {
		return nil // nothing flushed yet
	}
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

// parksIn is the run's park events of kind ("" = every kind).
func parksIn(t *testing.T, h *harness, kind string) []parkEv {
	t.Helper()
	// The log stamps an event when it is flushed; the stored ts (what
	// status shows, and what until is measured from) is the write's time.
	stored, err := h.store.ParkEvents(context.Background(), testRun)
	if err != nil {
		t.Fatal(err)
	}
	var out []parkEv
	n := 0
	for i, ev := range logOf(t, h) {
		if ev.Type != events.Park {
			continue
		}
		var d events.ParkData
		if err := json.Unmarshal(ev.Data, &d); err != nil {
			t.Fatal(err)
		}
		ts, err := time.Parse(time.RFC3339Nano, stored[n].TS)
		if err != nil {
			t.Fatal(err)
		}
		n++
		if kind == "" || d.Kind == kind {
			out = append(out, parkEv{idx: i, ts: ts, task: ev.Task, d: d})
		}
	}
	return out
}

func parksOfState(ps []parkEv, st string) []parkEv {
	var out []parkEv
	for _, p := range ps {
		if p.d.State == st {
			out = append(out, p)
		}
	}
	return out
}

// firstIdx is the log index of the first event of type typ (for task, if
// not "") after index from; -1 if none.
func firstIdx(t *testing.T, h *harness, typ events.Type, task string, from int) int {
	t.Helper()
	for i, ev := range logOf(t, h) {
		if i > from && ev.Type == typ && (task == "" || ev.Task == task) {
			return i
		}
	}
	return -1
}

func lastIdx(t *testing.T, h *harness, typ events.Type, task string) int {
	t.Helper()
	idx := -1
	for i, ev := range logOf(t, h) {
		if ev.Type == typ && (task == "" || ev.Task == task) {
			idx = i
		}
	}
	return idx
}

func parkUntil(t *testing.T, p parkEv) time.Time {
	t.Helper()
	u, err := time.Parse(time.RFC3339Nano, p.d.Until)
	if err != nil {
		t.Fatalf("park until %q: %v", p.d.Until, err)
	}
	return u
}

// ---------- parkBackoff, NightConfig ----------

func TestParkBackoffTable(t *testing.T) {
	s := time.Second
	for _, c := range []struct {
		base, cap time.Duration
		k         int
		want      time.Duration
	}{
		{2 * s, 8 * s, 1, 2 * s},
		{2 * s, 8 * s, 2, 4 * s},
		{2 * s, 8 * s, 3, 8 * s},
		{2 * s, 8 * s, 4, 8 * s}, // the cap
		{2 * s, 5 * s, 2, 4 * s},
		{2 * s, 5 * s, 3, 5 * s}, // 8s capped
		{4 * s, 2 * s, 1, 4 * s}, // a cap below base counts as base
		{4 * s, 2 * s, 5, 4 * s},
		{4 * s, 0, 3, 4 * s}, // cap 0 counts as base
		{0, 5 * s, 3, 0},     // no backoff
		{10 * s, 5 * time.Minute, 1000, 5 * time.Minute},
		{time.Nanosecond, time.Duration(1<<62 - 1), 200, time.Duration(1<<62 - 1)}, // no overflow
	} {
		if got := parkBackoff(c.base, c.cap, c.k); got != c.want {
			t.Errorf("parkBackoff(%s, %s, %d) = %s, want %s", c.base, c.cap, c.k, got, c.want)
		}
	}
}

func TestParkNightKeysReachConfig(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	r, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if r.cfg.ProgressTimeout != 2*time.Minute || r.cfg.MaxInfraFailures != 10 {
		t.Fatalf("zero NightConfig: ProgressTimeout %s, MaxInfraFailures %d, want the defaults 2m and 10", r.cfg.ProgressTimeout, r.cfg.MaxInfraFailures)
	}
	h.cfg.Night.ProgressTimeout, h.cfg.Night.InfraBudget = 7*time.Second, 4
	if r, err = New(h.cfg); err != nil {
		t.Fatal(err)
	}
	if r.cfg.ProgressTimeout != 7*time.Second || r.cfg.MaxInfraFailures != 4 {
		t.Fatalf("ProgressTimeout %s, MaxInfraFailures %d, want 7s and 4 from NightConfig", r.cfg.ProgressTimeout, r.cfg.MaxInfraFailures)
	}
}

// ---------- credential ----------

// credGate is a LaunchReady that refuses with why until released.
type credGate struct {
	mu    sync.Mutex
	ready bool
	asked int
	why   string
	every time.Duration
}

func (g *credGate) fn(now time.Time) (bool, time.Time, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked++
	if g.ready {
		return true, time.Time{}, ""
	}
	return false, now.Add(g.every), g.why
}
func (g *credGate) release() { g.mu.Lock(); g.ready = true; g.mu.Unlock() }
func (g *credGate) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked
}

func TestParkCredentialChainOfThree(t *testing.T) {
	const W = "the access token expires at 2026-12-10T00:00:00Z, less than --sandbox-token-min-life 30m0s away"
	h := newHarness(t, task("1.a", 1))
	g := &credGate{why: W, every: 100 * time.Millisecond}
	h.cfg.LaunchReady = g.fn
	l := startLive(t, h.cfg)
	waitCond(t, 20*time.Second, "several rechecks", func() bool { return g.count() >= 4 })
	if begins := parksOfState(parksIn(t, h, events.ParkCredential), events.ParkBegin); len(begins) != 1 {
		t.Fatalf("%d credential begins after several rechecks, want exactly one", len(begins))
	}
	b := parksIn(t, h, events.ParkCredential)[0]
	if b.task != "" || b.d.Reason != W || b.d.RecheckSeconds < 0.05 || b.d.RecheckSeconds > 0.11 {
		t.Fatalf("begin = %+v, want run-level, reason %q, recheck_seconds ~0.1", b, W)
	}
	if as := h.attempts("1.a"); len(as) != 0 {
		t.Fatalf("%d attempt rows while parked", len(as))
	}
	if tr := h.task("1.a"); tr.Status != core.StatusPending || tr.NotBefore == nil {
		t.Fatalf("1.a = %s not_before %v, want pending with not_before", tr.Status, tr.NotBefore)
	}
	if ls, _ := h.l.snapshot(); len(ls) != 0 {
		t.Fatalf("%d launches while parked", len(ls))
	}

	// The orchestrator goes away (abort) and a second one resumes the run
	// while the credential is still refused.
	l.stop()
	h.cfg.Resume = true
	l2 := startLive(t, h.cfg)
	waitCond(t, 20*time.Second, "a second begin", func() bool {
		return len(parksOfState(parksIn(t, h, events.ParkCredential), events.ParkBegin)) >= 2
	})
	g.release()
	l2.wait(t, 30*time.Second)
	if l2.status != core.RunComplete {
		t.Fatalf("resumed run = %s, want complete", l2.status)
	}
	all := parksIn(t, h, events.ParkCredential)
	bs, es := parksOfState(all, events.ParkBegin), parksOfState(all, events.ParkEnd)
	if len(bs) != 2 || len(es) != 1 || es[0].idx < bs[1].idx {
		t.Fatalf("park events %+v, want two begins and one end after the second", all)
	}
	if li := firstIdx(t, h, events.Launch, "1.a", -1); li < es[0].idx {
		t.Fatalf("launch at log index %d before the end at %d", li, es[0].idx)
	}
	if n := len(h.attempts("1.a")); n != 1 {
		t.Fatalf("%d attempts, want exactly 1", n)
	}
	if u := h.task("1.a").AttemptsUsed; u != 1 {
		t.Fatalf("attempts_used = %d, want 1", u)
	}
}

func TestParkMaxHaltsCredential(t *testing.T) {
	const W = "no credential to launch with (test)"
	h := newHarness(t, task("1.a", 1))
	g := &credGate{why: W, every: 100 * time.Millisecond}
	h.cfg.LaunchReady = g.fn
	h.cfg.Night.MaxPark = 300 * time.Millisecond
	o := h.runOutcome()
	if o.Status != core.RunHalted || !strings.HasPrefix(o.Reason, ReasonParkedTooLong+": credential for ") || !strings.Contains(o.Reason, " (--max-park): "+W) {
		t.Fatalf("run = %s %q, want halted parked_too_long: credential for ... (--max-park): %s", o.Status, o.Reason, W)
	}
	all := parksIn(t, h, events.ParkCredential)
	if len(all) != 2 || all[0].d.State != events.ParkBegin || all[1].d.State != events.ParkEnd ||
		!strings.HasPrefix(all[1].d.Reason, "given up after ") || !strings.HasSuffix(all[1].d.Reason, " (--max-park)") {
		t.Fatalf("park events %+v, want one begin then one end (given up after ... (--max-park))", all)
	}
	if fin := lastIdx(t, h, events.RunFinished, ""); fin < all[1].idx {
		t.Fatalf("run_finished at %d before the park's end at %d", fin, all[1].idx)
	}
	if as := h.attempts("1.a"); len(as) != 0 {
		t.Fatalf("%d attempts spent", len(as))
	}
	if tr := h.task("1.a"); tr.Status != core.StatusPending {
		t.Fatalf("1.a = %s, want pending", tr.Status)
	}
}

func TestParkMaxZeroNeverGivesUp(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	g := &credGate{why: "w", every: 100 * time.Millisecond}
	h.cfg.LaunchReady = g.fn
	l := startLive(t, h.cfg)
	waitCond(t, 20*time.Second, "several rechecks", func() bool { return g.count() >= 5 })
	time.Sleep(2500 * time.Millisecond) // past a run-key poll
	select {
	case <-l.done:
		t.Fatalf("the run ended (%s) with MaxPark 0", l.status)
	default:
	}
	if st := h.store; st != nil {
		run, err := st.GetRun(context.Background(), testRun)
		if err != nil || run.Status != core.RunRunning {
			t.Fatalf("run = %v, %v, want running", run.Status, err)
		}
	}
}

// ---------- usage limit ----------

func TestParkUsageLimitBeginEnd(t *testing.T) {
	h := newHarness(t, task("1.a", 1), task("1.b", 1))
	h.cfg.MaxAttempts = 1
	h.cfg.MaxParallel = 1
	h.cfg.UsageResetSlack = 200 * time.Millisecond
	reset := time.Now().Add(time.Second).Truncate(time.Second).Add(time.Second)
	var mu sync.Mutex
	refused := false
	h.l.script = func(id string, n int) step {
		mu.Lock()
		defer mu.Unlock()
		if !refused {
			refused = true
			return usageLimitStep(reset.Unix())
		}
		return okStep
	}
	if got := h.run(); got != core.RunComplete {
		t.Fatalf("run = %s", got)
	}
	all := parksIn(t, h, events.ParkUsageLimit)
	bs, es := parksOfState(all, events.ParkBegin), parksOfState(all, events.ParkEnd)
	if len(bs) != 1 || len(es) != 1 || bs[0].idx > es[0].idx {
		t.Fatalf("usage_limit park events %+v, want one begin then one end", all)
	}
	until := reset.Add(h.cfg.UsageResetSlack)
	if u := parkUntil(t, bs[0]); !u.Equal(until) || bs[0].task != "" || !strings.HasPrefix(bs[0].d.Reason, "usage limit: waiting for reset at ") {
		t.Fatalf("begin = %+v, until %s, want until %s (reset + slack), run-level, a usage limit reason", bs[0], u, until)
	}
	if es[0].ts.Before(until) {
		t.Fatalf("end at %s before until %s", es[0].ts, until)
	}
	launches, _ := h.l.snapshot()
	if len(launches) != 3 {
		t.Fatalf("launches = %d, want 3", len(launches))
	}
	if li := firstIdx(t, h, events.Launch, "", bs[0].idx); li < es[0].idx {
		t.Fatalf("a launch (log index %d) falls between the begin (%d) and the end (%d)", li, bs[0].idx, es[0].idx)
	}
	if u := h.task(launches[0].task).AttemptsUsed; u != 1 {
		t.Errorf("attempts_used = %d, want 1 (the refusal is refunded)", u)
	}
	for _, l := range launches[1:] {
		if l.at.Before(until) {
			t.Errorf("%s launched at %v, before %v", l.task, l.at, until)
		}
	}
}

// ---------- disk ----------

type diskFake struct {
	mu      sync.Mutex
	free    int64
	reclaim int
}

func (d *diskFake) set(v int64) { d.mu.Lock(); d.free = v; d.mu.Unlock() }
func (d *diskFake) fn() (int64, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.free, "/state", nil
}
func (d *diskFake) rec(ctx context.Context, need int64) (int64, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reclaim++
	return 0, ""
}
func (d *diskFake) reclaims() int { d.mu.Lock(); defer d.mu.Unlock(); return d.reclaim }

func TestParkDiskSoftFloor(t *testing.T) {
	h := newHarness(t, task("1.a", 1), task("2.a", 2, "1.a"))
	d := &diskFake{free: 1 << 20}
	h.cfg.DiskFree, h.cfg.ReclaimDisk = d.fn, d.rec
	h.cfg.MinFreeDisk = 100 << 10
	h.cfg.Night.DiskSoftFloor = 200 << 10
	h.cfg.StallTimeout = time.Minute
	h.l.script = func(id string, n int) step {
		if id == "1.a" {
			// Still running when the park begins; it exits during it.
			return step{lines: []string{resultLine("done")}, lineGap: 3500 * time.Millisecond}
		}
		return okStep
	}
	h.l.onLaunch = func(req core.LaunchRequest) {
		if req.Ref.Task == "1.a" {
			d.set(150 << 10) // between the floors
		}
	}
	l := startLive(t, h.cfg)
	waitCond(t, 20*time.Second, "the disk park", func() bool {
		return len(parksOfState(parksIn(t, h, events.ParkDisk), events.ParkBegin)) > 0
	})
	// 1.a's worker exits during the park; its exit is recorded, its verify
	// and the next worker wait.
	waitCond(t, 20*time.Second, "1.a verifying", func() bool { return h.task("1.a").Status == core.StatusVerifying })
	time.Sleep(4500 * time.Millisecond) // two more polls
	if n := len(h.v.callsFor("1.a")); n != 0 {
		t.Fatalf("%d Verify calls while parked on disk", n)
	}
	if ls, _ := h.l.snapshot(); len(ls) != 1 {
		t.Fatalf("%d launches while parked, want only 1.a's", len(ls))
	}
	all := parksIn(t, h, events.ParkDisk)
	if len(all) != 1 {
		t.Fatalf("disk park events %+v, want exactly the begin over several polls", all)
	}
	b := all[0]
	if b.task != "" || !strings.Contains(b.d.Reason, "--disk-soft-floor") || b.d.RecheckSeconds != 2 {
		t.Fatalf("begin = %+v, want run-level, reason naming --disk-soft-floor, recheck_seconds 2", b)
	}
	if ar := firstIdx(t, h, events.AttemptResult, "1.a", b.idx); ar < 0 {
		t.Fatalf("1.a's exit was not recorded after the begin")
	}
	if n := d.reclaims(); n != 1 {
		t.Fatalf("ReclaimDisk called %d times over several polls, want once per park", n)
	}
	d.set(1 << 20)
	l.wait(t, 40*time.Second)
	if l.status != core.RunComplete {
		t.Fatalf("run = %s, want complete", l.status)
	}
	all = parksIn(t, h, events.ParkDisk)
	es := parksOfState(all, events.ParkEnd)
	if len(all) != 2 || len(es) != 1 || !strings.Contains(es[0].d.Reason, "soft floor") {
		t.Fatalf("disk park events %+v, want one begin and one end", all)
	}
	ar := firstIdx(t, h, events.AttemptResult, "1.a", -1)
	if !(b.idx < ar && ar < es[0].idx) {
		t.Fatalf("log order: begin %d, attempt_result %d, end %d; want begin < attempt_result < end", b.idx, ar, es[0].idx)
	}
	h.v.mu.Lock()
	vt := h.v.times[0]
	h.v.mu.Unlock()
	if vt.Before(es[0].ts) {
		t.Fatalf("1.a's verify started at %s, before the park's end at %s", vt, es[0].ts)
	}
	if li := firstIdx(t, h, events.Launch, "2.a", -1); li < es[0].idx {
		t.Fatalf("2.a launched (index %d) before the end (%d)", li, es[0].idx)
	}
}

func TestParkDiskLowStillHaltsAndNoSoftFloorNoPark(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	d := &diskFake{free: 50 << 10}
	h.cfg.DiskFree = d.fn
	h.cfg.MinFreeDisk = 100 << 10
	h.cfg.Night.DiskSoftFloor = 200 << 10
	h.cfg.StallTimeout = time.Minute
	h.l.script = func(string, int) step { return step{lines: []string{resultLine("x")}, lineGap: 3 * time.Second} }
	o := h.runOutcome()
	if o.Status != core.RunHalted || !strings.HasPrefix(o.Reason, ReasonDiskLow+": ") || !strings.HasSuffix(o.Reason, "(--min-free-disk)") {
		t.Fatalf("run = %s %q, want halted disk_low with today's text", o.Status, o.Reason)
	}
	if ps := parksIn(t, h, events.ParkDisk); len(ps) != 0 {
		t.Fatalf("park events %+v under the hard floor, want none", ps)
	}

	h2 := newHarness(t, task("1.a", 1))
	d2 := &diskFake{free: 150 << 10}
	h2.cfg.DiskFree = d2.fn
	h2.cfg.MinFreeDisk = 100 << 10 // DiskSoftFloor 0
	if got := h2.run(); got != core.RunComplete {
		t.Fatalf("run = %s, want complete", got)
	}
	if ps := parksIn(t, h2, ""); len(ps) != 0 {
		t.Fatalf("park events %+v with no soft floor", ps)
	}
}

// ---------- infrastructure ----------

// failingLauncher fails the first n launches (or all, n < 0), then delegates.
type failingLauncher struct {
	inner *fakeLauncher
	mu    sync.Mutex
	n     int
	fails int
	times []time.Time
}

func (f *failingLauncher) Launch(ctx context.Context, req core.LaunchRequest) (core.Handle, error) {
	f.mu.Lock()
	f.times = append(f.times, time.Now())
	fail := f.n < 0 || f.fails < f.n
	if fail {
		f.fails++
	}
	f.mu.Unlock()
	if fail {
		return nil, errors.New("exec: claude: no such file")
	}
	return f.inner.Launch(ctx, req)
}

func TestParkInfraBackoffEscalatesAndResets(t *testing.T) {
	const B = 300 * time.Millisecond
	h := newHarness(t, task("1.a", 1), task("1.b", 1))
	h.cfg.MaxAttempts = 9
	h.cfg.MaxParallel = 1
	fl := &failingLauncher{inner: h.l, n: 3}
	h.cfg.Launcher = fl
	h.cfg.Night.InfraBackoffBase, h.cfg.Night.InfraBackoffCap = B, 2*B
	if got := h.run(); got != core.RunComplete {
		t.Fatalf("run = %s", got)
	}
	all := parksIn(t, h, events.ParkInfrastructure)
	bs, es := parksOfState(all, events.ParkBegin), parksOfState(all, events.ParkEnd)
	if len(bs) != 3 || len(es) != 3 {
		t.Fatalf("infrastructure events %+v, want three begins and three ends", all)
	}
	for i, want := range []time.Duration{B, 2 * B, 2 * B} {
		if got := parkUntil(t, bs[i]).Sub(bs[i].ts); got < want-100*time.Millisecond || got > want+100*time.Millisecond {
			t.Errorf("begin %d: until - ts = %s, want %s", i+1, got, want)
		}
		if bs[i].task != "" || !strings.Contains(bs[i].d.Reason, fmt.Sprintf("%d infrastructure failure(s) in a row, no worker launched; last: ", i+1)) {
			t.Errorf("begin %d = %+v", i+1, bs[i])
		}
		if es[i].ts.Before(parkUntil(t, bs[i])) {
			t.Errorf("end %d at %s before its until %s", i+1, es[i].ts, parkUntil(t, bs[i]))
		}
		if i > 0 && bs[i].idx < es[i-1].idx {
			t.Errorf("begin %d before the end of park %d", i+1, i)
		}
	}
	fl.mu.Lock()
	times := append([]time.Time(nil), fl.times...)
	fl.mu.Unlock()
	if len(times) < 4 {
		t.Fatalf("%d launch calls, want at least 4", len(times))
	}
	for i := 0; i < 3; i++ {
		if times[i+1].Before(parkUntil(t, bs[i])) {
			t.Errorf("launch %d at %s before the until %s of park %d", i+2, times[i+1], parkUntil(t, bs[i]), i+1)
		}
	}
}

func TestParkInfraBackoffResetsAfterSuccess(t *testing.T) {
	const B = 300 * time.Millisecond
	h := newHarness(t, task("1.a", 1), task("2.a", 2, "1.a"))
	h.cfg.MaxAttempts = 9
	var mu sync.Mutex
	calls := 0
	h.cfg.Launcher = launcherFunc(func(ctx context.Context, req core.LaunchRequest) (core.Handle, error) {
		mu.Lock()
		calls++
		c := calls
		mu.Unlock()
		if c == 1 || c == 2 || c == 4 { // 1.a fails twice, succeeds; 2.a fails once
			return nil, errors.New("start failed")
		}
		return h.l.Launch(ctx, req)
	})
	h.cfg.Night.InfraBackoffBase, h.cfg.Night.InfraBackoffCap = B, 8*B
	if got := h.run(); got != core.RunComplete {
		t.Fatalf("run = %s", got)
	}
	bs := parksOfState(parksIn(t, h, events.ParkInfrastructure), events.ParkBegin)
	if len(bs) != 3 {
		t.Fatalf("%d begins, want 3", len(bs))
	}
	for i, want := range []time.Duration{B, 2 * B, B} { // the success reset k
		if got := parkUntil(t, bs[i]).Sub(bs[i].ts); got < want-100*time.Millisecond || got > want+100*time.Millisecond {
			t.Errorf("begin %d: until - ts = %s, want %s", i+1, got, want)
		}
	}
}

type launcherFunc func(ctx context.Context, req core.LaunchRequest) (core.Handle, error)

func (f launcherFunc) Launch(ctx context.Context, req core.LaunchRequest) (core.Handle, error) {
	return f(ctx, req)
}

func TestParkInfraBudgetHaltsAfterTwoParks(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	h.cfg.MaxAttempts = 9
	h.cfg.Launcher = &failingLauncher{inner: h.l, n: -1}
	h.cfg.Night.InfraBackoffBase, h.cfg.Night.InfraBackoffCap = 100*time.Millisecond, 100*time.Millisecond
	h.cfg.Night.InfraBudget = 3
	o := h.runOutcome()
	if o.Status != core.RunHalted || !strings.HasPrefix(o.Reason, "infrastructure: 3 infrastructure failures in a row, no worker launched; last: ") {
		t.Fatalf("run = %s %q", o.Status, o.Reason)
	}
	all := parksIn(t, h, events.ParkInfrastructure)
	if bs, es := parksOfState(all, events.ParkBegin), parksOfState(all, events.ParkEnd); len(bs) != 2 || len(es) != 2 {
		t.Fatalf("infrastructure events %+v, want two parks, each with its end (the halting failure begins none)", all)
	}
}

func TestParkInfraBackoffZeroKeepsTodaysTiming(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	h.cfg.MaxAttempts = 9
	h.cfg.Launcher = &failingLauncher{inner: h.l, n: 2}
	if got := h.run(); got != core.RunComplete {
		t.Fatalf("run = %s", got)
	}
	if ps := parksIn(t, h, ""); len(ps) != 0 {
		t.Fatalf("park events %+v with InfraBackoffBase 0", ps)
	}
	// And the budget without NightConfig is MaxInfraFailures.
	h2 := newHarness(t, task("1.a", 1))
	h2.cfg.MaxAttempts = 9
	h2.cfg.MaxInfraFailures = 2
	h2.cfg.Launcher = &failingLauncher{inner: h2.l, n: -1}
	if o := h2.runOutcome(); !strings.HasPrefix(o.Reason, "infrastructure: 2 infrastructure failures in a row") {
		t.Fatalf("reason %q, want the MaxInfraFailures budget (InfraBudget 0)", o.Reason)
	}
}

// An infrastructure park stops worker starts only: another task's verify
// starts while it is open.
func TestParkInfraDoesNotStopVerifies(t *testing.T) {
	h := newHarness(t, task("1.a", 1), task("1.z", 1))
	h.cfg.MaxAttempts = 9
	var mu sync.Mutex
	failed := false
	h.cfg.Launcher = launcherFunc(func(ctx context.Context, req core.LaunchRequest) (core.Handle, error) {
		if req.Ref.Task == "1.z" {
			mu.Lock()
			first := !failed
			failed = true
			mu.Unlock()
			if first {
				// Fail only once 1.a's worker is running.
				for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
					if ls, _ := h.l.snapshot(); len(ls) > 0 {
						break
					}
				}
				return nil, errors.New("start failed")
			}
		}
		return h.l.Launch(ctx, req)
	})
	h.l.script = func(id string, n int) step {
		if id == "1.a" {
			return step{lines: []string{resultLine("a")}, lineGap: 1500 * time.Millisecond}
		}
		return okStep
	}
	h.cfg.StallTimeout = time.Minute
	h.cfg.Night.InfraBackoffBase, h.cfg.Night.InfraBackoffCap = 6*time.Second, 6*time.Second
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("run = %s %q", o.Status, o.Reason)
	}
	bs := parksOfState(parksIn(t, h, events.ParkInfrastructure), events.ParkBegin)
	if len(bs) != 1 {
		t.Fatalf("%d infrastructure begins, want 1", len(bs))
	}
	h.v.mu.Lock()
	var first time.Time
	for i, c := range h.v.calls {
		if c.Task == "1.a" {
			first = h.v.times[i]
			break
		}
	}
	h.v.mu.Unlock()
	if first.IsZero() || !first.Before(parkUntil(t, bs[0])) {
		t.Fatalf("1.a first verified at %s, not before the park's until %s: an infrastructure park must not delay a verify", first, bs[0].d.Until)
	}
}

// ---------- verifier ----------

func TestParkVerifierBackoff(t *testing.T) {
	const B = 600 * time.Millisecond
	h := newHarness(t, task("1.a", 1), task("1.b", 1))
	h.cfg.MaxParallel = 2
	h.cfg.VerifyRetryDelay = 30 * time.Second
	h.cfg.Night.InfraBackoffBase, h.cfg.Night.InfraBackoffCap = B, B
	h.v.outcome = func(task string, call int) core.VerifyOutcome {
		if task == "1.a" && call == 1 {
			return core.VerifyOutcome{Exit: 2, Result: "error", Detail: "verifier crashed"}
		}
		return passOutcome
	}
	if got := h.run(); got != core.RunComplete {
		t.Fatalf("run = %s", got)
	}
	all := parksIn(t, h, events.ParkVerifier)
	if len(all) != 2 || all[0].d.State != events.ParkBegin || all[1].d.State != events.ParkEnd {
		t.Fatalf("verifier events %+v, want one begin and one end", all)
	}
	until := parkUntil(t, all[0])
	if d := until.Sub(all[0].ts); d < B-50*time.Millisecond || d > B+50*time.Millisecond || all[0].task != "" ||
		!strings.Contains(all[0].d.Reason, "1 consecutive could-not-verify result(s); last: verifier crashed") {
		t.Fatalf("begin = %+v, until - ts = %s, want %s", all[0], d, B)
	}
	if all[1].ts.Before(until) {
		t.Fatalf("end at %s before until %s", all[1].ts, until)
	}
	calls := h.v.callsFor("1.a")
	if len(calls) != 2 {
		t.Fatalf("%d verifies of 1.a, want 2", len(calls))
	}
	h.v.mu.Lock()
	var second time.Time
	n := 0
	for i, c := range h.v.calls {
		if c.Task == "1.a" {
			if n++; n == 2 {
				second = h.v.times[i]
			}
		}
	}
	h.v.mu.Unlock()
	if second.Before(until) || second.After(until.Add(5*time.Second)) {
		t.Fatalf("1.a verified again at %s, want at or after %s and far before VerifyRetryDelay", second, until)
	}
	if as := h.attempts("1.a"); len(as) != 1 || as[0].VerdictResult != "pass" {
		t.Fatalf("1.a attempts %+v, want one, passed", as)
	}
	if u := h.task("1.a").AttemptsUsed; u != 1 {
		t.Fatalf("attempts_used = %d, want 1", u)
	}
}

func TestParkVerifierDoesNotStopWorkers(t *testing.T) {
	const B = 4 * time.Second
	h := newHarness(t, task("1.a", 1), task("2.b", 2, "1.a"), task("1.c", 1))
	h.cfg.StallTimeout = time.Minute
	h.cfg.Night.InfraBackoffBase, h.cfg.Night.InfraBackoffCap = B, B
	h.cfg.MaxParallel = 3
	// 1.c's worker takes a while, so it starts while 1.a's verify park is open.
	h.l.script = func(id string, n int) step {
		if id == "1.c" {
			return step{lines: []string{resultLine("c")}, lineGap: 1500 * time.Millisecond}
		}
		return okStep
	}
	h.v.outcome = func(task string, call int) core.VerifyOutcome {
		if task == "1.a" && call == 1 {
			return core.VerifyOutcome{Exit: 2, Result: "error", Detail: "boom"}
		}
		return passOutcome
	}
	// 2.b depends on 1.a; its worker must start only after 1.a passed, which
	// is after the park. 1.c (no deps) is the worker that must not wait.
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("run = %s %q", o.Status, o.Reason)
	}
	bs := parksOfState(parksIn(t, h, events.ParkVerifier), events.ParkBegin)
	if len(bs) != 1 {
		t.Fatalf("%d verifier begins, want 1", len(bs))
	}
	ls, _ := h.l.snapshot()
	for _, l := range ls {
		if l.task == "1.c" && l.at.After(parkUntil(t, bs[0])) {
			t.Fatalf("1.c launched at %s after the park's until %s: a verifier park must not stop workers", l.at, parkUntil(t, bs[0]))
		}
	}
}

func TestParkVerifierErrorsHaltWithoutPark(t *testing.T) {
	h := newHarness(t, task("1.a", 1), task("1.b", 1))
	h.cfg.MaxVerifyErrors = 2
	h.cfg.Night.InfraBackoffBase, h.cfg.Night.InfraBackoffCap = 100*time.Millisecond, 100*time.Millisecond
	h.v.outcome = errOutcome
	// 1.a and 1.b verify concurrently, so two interleavings are correct:
	// the first result (count 1) may open its park before the second halts,
	// or the second result's halt may land first and the park never opens;
	// and a retry and the other task's result may both reach the limit, the
	// first halt's count (2 or 3) winning. What must hold in all of them:
	// the run halts on the limit, and no result at or over it begins a park.
	o := h.runOutcome()
	if o.Status != core.RunHalted || !regexp.MustCompile(`^verifier_error: [23] consecutive could-not-verify results; last: verifier crashed on 1\.`).MatchString(o.Reason) {
		t.Fatalf("run = %s %q", o.Status, o.Reason)
	}
	bs := parksOfState(parksIn(t, h, events.ParkVerifier), events.ParkBegin)
	if len(bs) > 1 {
		t.Fatalf("%d verifier begins, want at most 1 (the result that halts begins none)", len(bs))
	}
	for _, b := range bs {
		if !strings.HasPrefix(b.d.Reason, "1 consecutive") {
			t.Fatalf("begin = %+v, want only the result under the limit to begin a park", b)
		}
	}
}

func TestParkVerifierBackoffZeroKeepsRetryDelay(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	h.cfg.VerifyRetryDelay = 600 * time.Millisecond
	h.v.outcome = func(task string, call int) core.VerifyOutcome {
		if call == 1 {
			return core.VerifyOutcome{Exit: 2, Result: "error", Detail: "boom"}
		}
		return passOutcome
	}
	if got := h.run(); got != core.RunComplete {
		t.Fatalf("run = %s", got)
	}
	if ps := parksIn(t, h, ""); len(ps) != 0 {
		t.Fatalf("park events %+v with InfraBackoffBase 0", ps)
	}
	h.v.mu.Lock()
	gap := h.v.times[1].Sub(h.v.times[0])
	h.v.mu.Unlock()
	if gap < 500*time.Millisecond {
		t.Fatalf("second verify %s after the first, want about VerifyRetryDelay (600ms)", gap)
	}
}

// ---------- liveness ----------

func livenessReason(t *testing.T, r *Reconciler, timeout time.Duration) string {
	t.Helper()
	ctx := context.Background()
	if err := r.load(ctx); err != nil {
		t.Fatal(err)
	}
	r.liveness(r.snapshot()) // starts the clocks
	time.Sleep(timeout + 80*time.Millisecond)
	return r.liveness(r.snapshot())
}

func TestParkLivenessExemptsParkedStarts(t *testing.T) {
	const timeout = 120 * time.Millisecond
	mk := func(t *testing.T) (*harness, *Reconciler) {
		h := newHarness(t, task("1.a", 1), task("1.b", 1))
		h.cfg.ProgressTimeout = timeout
		h.exec(`UPDATE tasks SET status = 'verifying' WHERE id = '1.b'`)
		r, err := New(h.cfg)
		if err != nil {
			t.Fatal(err)
		}
		return h, r
	}
	// No park: 1.a is ready but not dispatched.
	_, r := mk(t)
	if got := livenessReason(t, r, timeout); !strings.HasPrefix(got, ReasonNoProgress+": ") || !strings.Contains(got, "ready but not dispatched") {
		t.Fatalf("no park: liveness = %q, want no_progress naming ready but not dispatched", got)
	}
	// Each park of a class that stops starts exempts that class.
	for _, kind := range []string{events.ParkDisk, events.ParkInfrastructure, events.ParkCredential, events.ParkUsageLimit, events.ParkVerifier} {
		_, r := mk(t)
		r.parks.open[parkKey{kind, ""}] = park{Kind: kind, Since: time.Now()}
		got := livenessReason(t, r, timeout)
		switch kind {
		case events.ParkVerifier: // stops verifies and gates, not workers
			if !strings.Contains(got, "1.a (ready but not dispatched") || strings.Contains(got, "1.b") {
				t.Errorf("%s park: liveness = %q, want only 1.a stuck", kind, got)
			}
		case events.ParkDisk:
			if got != "" {
				t.Errorf("disk park: liveness = %q, want nothing stuck", got)
			}
		default: // workers only: the verify is still stuck
			if !strings.Contains(got, "1.b (verifying with no verify running") || strings.Contains(got, "1.a (") {
				t.Errorf("%s park: liveness = %q, want only 1.b stuck", kind, got)
			}
		}
	}
	// A running task with no worker halts even while a park is open.
	h := newHarness(t, task("1.a", 1))
	h.cfg.ProgressTimeout = timeout
	h.exec(`UPDATE tasks SET status = 'running' WHERE id = '1.a'`)
	r, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.parks.open[parkKey{events.ParkDisk, ""}] = park{Kind: events.ParkDisk, Since: time.Now()}
	if got := livenessReason(t, r, timeout); !strings.Contains(got, "running with no worker") {
		t.Fatalf("liveness = %q, want no_progress (running with no worker) despite the park", got)
	}
}

func TestParkNoBeginTwiceAndEndOfNone(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	r, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := r.flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.endPark(ctx, events.ParkDisk, "", "nothing"); err != nil {
		t.Fatal(err)
	}
	p := park{Kind: events.ParkAnswer, Task: "1.a", Reason: "waiting", Rule: "default", Until: time.Now().Add(time.Hour)}
	for i := 0; i < 3; i++ {
		if err := r.beginPark(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	got, ok := r.openPark(events.ParkAnswer, "1.a")
	if !ok || got.Since.IsZero() {
		t.Fatalf("openPark = %+v, %v", got, ok)
	}
	if _, ok := r.openPark(events.ParkAnswer, ""); ok {
		t.Fatal("a task-level park is not the run-level one")
	}
	if _, held := r.parkGate(stopsWorkers|stopsVerifies|stopsGates, time.Now()); held {
		t.Fatal("an answer park stops nothing by class")
	}
	if err := r.endPark(ctx, events.ParkAnswer, "1.a", "answered"); err != nil {
		t.Fatal(err)
	}
	evs := parksIn(t, h, "")
	if len(evs) != 2 || evs[0].task != "1.a" || evs[0].d.Rule != "default" || evs[1].d.State != events.ParkEnd || evs[1].d.Reason != "answered" {
		t.Fatalf("park events %+v, want one begin and one end", evs)
	}
}
