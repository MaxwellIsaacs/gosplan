package reconcile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/spec"
)

// fakeGates is a scripted GateRunner. A commit's tree is "tree:<commit>"
// unless trees overrides it.
type fakeGates struct {
	red   func(commit string) []string        // failed gates of a run on commit (nil = green)
	err   func(commit string, call int) error // infrastructure error of the call-th run on commit
	trees map[string]string
	// treeErr, when set, is Tree's error for commit (nil = none).
	treeErr func(commit string) error
	delay   time.Duration
	onRun   func(start bool) // called as a run starts and ends

	mu    sync.Mutex
	calls []string
	tags  []string
}

func (g *fakeGates) Tree(ctx context.Context, commit string) (string, error) {
	if g.treeErr != nil {
		if err := g.treeErr(commit); err != nil {
			return "", err
		}
	}
	if t, ok := g.trees[commit]; ok {
		return t, nil
	}
	return "tree:" + commit, nil
}

func (g *fakeGates) Run(ctx context.Context, commit, logTag, logDir string, rerun bool) (GateResult, error) {
	g.mu.Lock()
	n := 1
	for _, c := range g.calls {
		if c == commit {
			n++
		}
	}
	g.calls = append(g.calls, commit)
	g.tags = append(g.tags, logTag)
	g.mu.Unlock()
	if g.onRun != nil {
		g.onRun(true)
		defer g.onRun(false)
	}
	if g.delay > 0 {
		select {
		case <-time.After(g.delay):
		case <-ctx.Done():
			return GateResult{}, ctx.Err()
		}
	}
	if g.err != nil {
		if err := g.err(commit, n); err != nil {
			return GateResult{}, err
		}
	}
	var failed []string
	if g.red != nil {
		failed = g.red(commit)
	}
	return GateResult{Failed: failed, Details: []GateCommand{{Name: "test", ExitCode: len(failed)}}}, nil
}

func (g *fakeGates) runsOn(commit string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, c := range g.calls {
		if c == commit {
			n++
		}
	}
	return n
}

func (g *fakeGates) all() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.calls...)
}

// redWith is red (cmd:test) on every commit that merges all of heads.
func redWith(heads ...string) func(string) []string {
	return func(c string) []string {
		for _, h := range heads {
			if !strings.Contains(c, h) {
				return nil
			}
		}
		return []string{"cmd:test"}
	}
}

const base3a = "merge(runbase+head-2.a+head-2.b)" // 3.a's base when it depends on 2.a and 2.b

type taskDef struct {
	id   string
	tier int
	deps []string
}

func harnessOf(t *testing.T, defs []taskDef) *harness {
	t.Helper()
	var ts []spec.Task
	for _, d := range defs {
		ts = append(ts, task(d.id, d.tier, d.deps...))
	}
	return newHarness(t, ts...)
}

// gateDiamond is 1.a -> (2.a || 2.b) -> 3.a (deps 2.a, 2.b), plus any of 3.b
// (deps 2.a, 2.b) and 3.c (dep 2.a).
func gateDiamond(t *testing.T, extra ...string) *harness {
	t.Helper()
	defs := []taskDef{{"1.a", 1, nil}, {"2.a", 2, []string{"1.a"}}, {"2.b", 2, []string{"1.a"}}, {"3.a", 3, []string{"2.a", "2.b"}}}
	for _, id := range extra {
		switch id {
		case "3.b":
			defs = append(defs, taskDef{"3.b", 3, []string{"2.a", "2.b"}})
		case "3.c":
			defs = append(defs, taskDef{"3.c", 3, []string{"2.a"}})
		}
	}
	return harnessOf(t, defs)
}

// A red merged base blocks the task with the reason, no attempt and no
// worker; reruns 0, 1, 2 give 1, 2, 3 runs on it.
func TestGatesMergeRedBlocks(t *testing.T) {
	for _, reruns := range []int{0, 1, 2} {
		t.Run(fmt.Sprint(reruns), func(t *testing.T) {
			h := gateDiamond(t)
			g := &fakeGates{red: redWith("head-2.a", "head-2.b")}
			h.cfg.Gates, h.cfg.GateReruns = g, reruns
			o := h.runOutcome()
			if o.Status != core.RunHalted {
				t.Fatalf("outcome = %+v", o)
			}
			x := h.task("3.a")
			want := "merge_gate: base of 3.a merging 2.a, 2.b (" + short(base3a) + ") fails cmd:test in " + fmt.Sprint(reruns+1) + " run(s); log: "
			if x.Status != core.StatusBlocked || !strings.HasPrefix(x.BlockedReason, want) {
				t.Fatalf("3.a = %s %q, want blocked %q...", x.Status, x.BlockedReason, want)
			}
			if x.AttemptsUsed != 0 || len(h.attempts("3.a")) != 0 {
				t.Errorf("3.a: attempts_used %d, %d attempt rows; want none", x.AttemptsUsed, len(h.attempts("3.a")))
			}
			launches, _ := h.l.snapshot()
			for _, l := range launches {
				if l.task == "3.a" {
					t.Errorf("3.a was launched on its red base")
				}
			}
			if n := g.runsOn(base3a); n != reruns+1 {
				t.Errorf("runs on the red base = %d, want %d", n, reruns+1)
			}
			tree := "tree:" + base3a
			b, err := os.ReadFile(filepath.Join(h.cfg.RunDir, "merge-gates", tree+".json"))
			if err != nil || !strings.Contains(string(b), `"result": "red"`) || !strings.Contains(string(b), `"task": "3.a"`) {
				t.Errorf("gate record: %v\n%s", err, b)
			}
			if fi, err := os.Stat(filepath.Join(h.cfg.RunDir, "merge-gates", tree+".json")); err == nil && fi.Mode().Perm() != 0o600 {
				t.Errorf("gate record mode %v, want 0600", fi.Mode().Perm())
			}
		})
	}
}

// Two tasks with one base share one gate run; the green result is reused.
func TestGatesSharedBase(t *testing.T) {
	h := gateDiamond(t, "3.b")
	g := &fakeGates{delay: 300 * time.Millisecond}
	h.cfg.Gates, h.cfg.GateReruns = g, 1
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("outcome = %+v", o)
	}
	if n := g.runsOn(base3a); n != 1 {
		t.Errorf("runs on the shared base = %d, want 1 (calls %v)", n, g.all())
	}
	tip := "merge(runbase+head-1.a+head-2.a+head-2.b+head-3.a+head-3.b)"
	if n := g.runsOn(tip); n != 1 {
		t.Errorf("runs on the integration tip = %d, want 1 (calls %v)", n, g.all())
	}
}

// A pass verdict's tree is in the green set: never gated.
func TestGatesPassTreeNotGated(t *testing.T) {
	h := gateDiamond(t)
	tip := "merge(runbase+head-1.a+head-2.a+head-2.b+head-3.a)"
	g := &fakeGates{trees: map[string]string{base3a: "T-2.b", tip: "T-3.a"}}
	h.cfg.Gates = g
	h.v.outcomeReq = func(req core.VerifyRequest) core.VerifyOutcome {
		o := passOutcome
		o.TreeSHA = "T-" + strings.TrimPrefix(req.Head, "head-")
		return o
	}
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("outcome = %+v", o)
	}
	if calls := g.all(); len(calls) != 0 {
		t.Errorf("gated %v; every tree was a pass verdict's", calls)
	}
}

// An infrastructure error is neither red nor green: retried after
// VerifyRetryDelay; MaxVerifyErrors in a row halt verifier_error.
func TestGatesInfraErrorRetries(t *testing.T) {
	h := gateDiamond(t)
	g := &fakeGates{err: func(c string, n int) error {
		if c == base3a && n == 1 {
			return errors.New("export failed")
		}
		return nil
	}}
	h.cfg.Gates = g
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("outcome = %+v", o)
	}
	if n := g.runsOn(base3a); n != 2 {
		t.Errorf("runs on the base = %d, want 2 (one error, one retry)", n)
	}
	if x := h.task("3.a"); x.Status != core.StatusPassed || x.AttemptsUsed != 1 {
		t.Errorf("3.a = %s, %d attempts", x.Status, x.AttemptsUsed)
	}

	h = gateDiamond(t)
	g = &fakeGates{err: func(string, int) error { return errors.New("sandbox did not start") }}
	h.cfg.Gates, h.cfg.MaxVerifyErrors = g, 3
	o := h.runOutcome()
	if o.Status != core.RunHalted || !strings.HasPrefix(o.Reason, "verifier_error: merge gate: sandbox did not start") {
		t.Fatalf("outcome = %+v", o)
	}
	if n := g.runsOn(base3a); n != 3 {
		t.Errorf("runs before the halt = %d, want 3", n)
	}
	if x := h.task("3.a"); x.Status != core.StatusPending || len(h.attempts("3.a")) != 0 {
		t.Errorf("3.a = %s with %d attempts; want pending, none", x.Status, len(h.attempts("3.a")))
	}
}

// liveness does not report a task waiting for its gate run.
func TestGatesLivenessWaits(t *testing.T) {
	h := gateDiamond(t)
	h.cfg.ProgressTimeout = time.Second
	g := &fakeGates{delay: 4 * time.Second}
	h.cfg.Gates = g
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("outcome = %+v (a gate run in flight is progress)", o)
	}
}

// A gate run in flight holds a --max-parallel slot: with one slot, 3.c is
// not launched while 3.a's base is being gated.
func TestGatesHoldSlot(t *testing.T) {
	h := gateDiamond(t, "3.c")
	h.cfg.MaxParallel = 1
	g := &fakeGates{delay: 500 * time.Millisecond}
	h.cfg.Gates = g
	var mu sync.Mutex
	var gating, overlap bool
	g.onRun = func(start bool) {
		mu.Lock()
		gating = start
		mu.Unlock()
	}
	h.l.onLaunch = func(req core.LaunchRequest) {
		mu.Lock()
		overlap = overlap || gating
		mu.Unlock()
	}
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("outcome = %+v", o)
	}
	if n := g.runsOn(base3a); n != 1 {
		t.Fatalf("3.a's base gated %d times", n)
	}
	if overlap {
		t.Errorf("a worker was launched while a gate run held the only slot")
	}
}

// bisectRun runs n independent tasks 1.a.. whose merge p turns the
// integration tip red.
func bisectRun(t *testing.T, n, p int) {
	ids := []string{"1.a", "1.b", "1.c", "1.d", "1.e"}[:n]
	var defs []taskDef
	for _, id := range ids {
		defs = append(defs, taskDef{id, 1, nil})
	}
	h := harnessOf(t, defs)
	culprit := ids[p-1]
	g := &fakeGates{red: redWith("head-" + culprit)}
	h.cfg.Gates, h.cfg.GateReruns = g, 0
	o := h.runOutcome()
	prefix := func(k int) string {
		if k == 0 {
			return "runbase"
		}
		var hs []string
		for _, id := range ids[:k] {
			hs = append(hs, "head-"+id)
		}
		return "merge(runbase+" + strings.Join(hs, "+") + ")"
	}
	notIntegrated := strings.Join(ids[p-1:], ", ")
	wantRun := fmt.Sprintf("tip_gate: task %s (head %s) turns cmd:test red on the integration tip; not integrated: %s", culprit, short("head-"+culprit), notIntegrated)
	if o.Status != core.RunHalted || !strings.HasPrefix(o.Reason, wantRun) {
		t.Fatalf("n=%d p=%d: outcome %+v, want reason %q", n, p, o, wantRun)
	}
	if o.IntegrationSHA != prefix(p-1) {
		t.Errorf("n=%d p=%d: integration sha %q, want %q", n, p, o.IntegrationSHA, prefix(p-1))
	}
	if got := h.w.refs["gosplan/"+testRun+"/integration"]; got != prefix(p-1) {
		t.Errorf("n=%d p=%d: branch at %q, want the last green prefix %q", n, p, got, prefix(p-1))
	}
	wantBlocked := fmt.Sprintf("tip_gate: merging %s (head %s) onto %s turns cmd:test red; not integrated: %s",
		culprit, short("head-"+culprit), short(prefix(p-1)), notIntegrated)
	for _, id := range ids {
		x := h.task(id)
		if id == culprit {
			if x.Status != core.StatusBlocked || x.BlockedReason != wantBlocked {
				t.Errorf("n=%d p=%d: culprit %s = %s %q, want blocked %q", n, p, id, x.Status, x.BlockedReason, wantBlocked)
			}
		} else if x.Status != core.StatusPassed {
			t.Errorf("n=%d p=%d: %s = %s, want passed", n, p, id, x.Status)
		}
	}
	for _, c := range g.all() {
		if g.runsOn(c) != 1 {
			t.Errorf("n=%d p=%d: %s gated %d times (reruns 0, results cached by tree)", n, p, c, g.runsOn(c))
		}
	}
	log, _ := os.ReadFile(h.cfg.EventLog)
	if !strings.Contains(string(log), "integration_sha="+prefix(p-1)) {
		t.Errorf("n=%d p=%d: events.jsonl does not name the integration tip", n, p)
	}
}

// The bisection names the right culprit for every position of the first
// red merge in a 1..5 merge sequence, moves the branch to the last green
// prefix, and halts tip_gate.
func TestGatesTipBisect(t *testing.T) {
	for n := 1; n <= 5; n++ {
		for p := 1; p <= n; p++ {
			t.Run(fmt.Sprintf("n%d_p%d", n, p), func(t *testing.T) { bisectRun(t, n, p) })
		}
	}
}

// A red run base halts tip_gate with nothing blocked.
func TestGatesTipRedRunBase(t *testing.T) {
	h := harnessOf(t, []taskDef{{"1.a", 1, nil}, {"1.b", 1, nil}})
	g := &fakeGates{red: func(string) []string { return []string{"cmd:lint"} }}
	h.cfg.Gates, h.cfg.GateReruns = g, 0
	o := h.runOutcome()
	if o.Status != core.RunHalted || !strings.HasPrefix(o.Reason, "tip_gate: the run base fails cmd:lint; no merge to blame") {
		t.Fatalf("outcome = %+v", o)
	}
	for _, id := range []string{"1.a", "1.b"} {
		if x := h.task(id); x.Status != core.StatusPassed {
			t.Errorf("%s = %s %q, want passed (nothing to blame)", id, x.Status, x.BlockedReason)
		}
	}
}

// A bisection step that fails outside any gate run (here the run base's
// tree cannot be read) counts toward --max-verify-errors like a failed gate
// run, so a persistent git error halts verifier_error instead of retrying
// the tip gate forever.
func TestGatesTipBisectErrorHalts(t *testing.T) {
	h := harnessOf(t, []taskDef{{"1.a", 1, nil}, {"1.b", 1, nil}})
	g := &fakeGates{red: redWith("head-1.a", "head-1.b"), treeErr: func(c string) error {
		if c == "runbase" {
			return errors.New("git: bad object")
		}
		return nil
	}}
	h.cfg.Gates, h.cfg.GateReruns, h.cfg.MaxVerifyErrors = g, 0, 3
	o := h.runOutcome()
	if o.Status != core.RunHalted || !strings.HasPrefix(o.Reason, "verifier_error: tip gate: git: bad object") {
		t.Fatalf("outcome = %+v", o)
	}
}

// RunBaseGreen: the run base is in the green set, never gated.
func TestGatesRunBaseGreen(t *testing.T) {
	h := harnessOf(t, []taskDef{{"1.a", 1, nil}, {"1.b", 1, nil}})
	g := &fakeGates{red: redWith("head-1.b")}
	h.cfg.Gates, h.cfg.GateReruns, h.cfg.RunBaseGreen = g, 0, true
	o := h.runOutcome()
	if o.Status != core.RunHalted || !strings.HasPrefix(o.Reason, "tip_gate: task 1.b") {
		t.Fatalf("outcome = %+v", o)
	}
	if n := g.runsOn("runbase"); n != 0 {
		t.Errorf("the run base was gated %d times with RunBaseGreen", n)
	}
}

// Gates off (nil): nothing is gated and a red combination is not caught.
func TestGatesOff(t *testing.T) {
	h := gateDiamond(t)
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("outcome = %+v", o)
	}
}

// Normal verifies use CachedVerifier; a resume's re-verification of a
// passed task uses Verifier.
func TestGatesCachedVerifierNotOnResume(t *testing.T) {
	h := harnessOf(t, []taskDef{{"1.a", 1, nil}, {"2.a", 2, []string{"1.a"}}})
	cached := &fakeVerifier{}
	h.cfg.CachedVerifier = cached
	h.l.script = func(task string, attempt int) step {
		if task == "2.a" {
			return step{lines: []string{`{"type":"system","subtype":"init"}`}, hang: true, heartbeat: 20 * time.Millisecond}
		}
		return okStep
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h.l.onLaunch = func(req core.LaunchRequest) {
		if req.Ref.Task == "2.a" {
			go func() { time.Sleep(100 * time.Millisecond); cancel() }()
		}
	}
	r, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := r.Run(ctx); err != nil || st != core.RunAborted {
		t.Fatalf("first run: %s %v, want aborted", st, err)
	}
	if n := len(cached.callsFor("1.a")); n != 1 {
		t.Errorf("1.a verified %d times through CachedVerifier, want 1", n)
	}
	if n := len(h.v.calls); n != 0 {
		t.Errorf("the uncached Verifier ran %d times in a normal run", n)
	}
	h.l.script, h.l.onLaunch = nil, nil
	h.cfg.Resume = true
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("resume = %+v", o)
	}
	if n := len(h.v.callsFor("1.a")); n != 1 {
		t.Errorf("the resume re-verified passed 1.a %d times through Verifier, want 1", n)
	}
	if n := len(cached.callsFor("1.a")); n != 1 {
		t.Errorf("the resume used CachedVerifier for 1.a (%d calls)", n)
	}
	if n := len(cached.callsFor("2.a")); n != 1 {
		t.Errorf("2.a verified %d times through CachedVerifier after the resume, want 1", n)
	}
}
