package reconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/events"
	"github.com/MaxwellIsaacs/gosplan/internal/resources"
)

func TestAdmissionFormulaTable(t *testing.T) {
	const reserve = 100
	for _, c := range []struct {
		name                        string
		need, avail, base, inFlight int64
		wantOutstanding             int64
		wantAdmit                   bool
	}{
		{"nothing in flight, equality admits", 50, 150, 150, 0, 0, true},
		{"one byte short refuses", 50, 149, 149, 0, 0, false},
		{"outstanding falls by the drop", 50, 300, 400, 120, 20, true},
		{"drop larger than the reservation: never below 0", 50, 150, 400, 120, 0, true},
		{"base below the current reading is no drop", 50, 300, 100, 80, 80, true},
		{"base below the reading, refused by the reservation", 50, 200, 100, 120, 120, false},
		{"equality with outstanding", 50, 270, 270, 120, 120, true},
		{"one byte short with outstanding", 50, 269, 269, 120, 120, false},
	} {
		out, ok := AdmissionDecide(c.need, c.avail, c.base, c.inFlight, reserve)
		if out != c.wantOutstanding || ok != c.wantAdmit {
			t.Errorf("%s: outstanding %d admit %v, want %d %v", c.name, out, ok, c.wantOutstanding, c.wantAdmit)
		}
	}
}

func TestAdmissionNeedTable(t *testing.T) {
	test, lint := resources.GateKey{Gate: "cmd:test", CmdSHA256: "aa"}, resources.GateKey{Gate: "cmd:lint", CmdSHA256: "bb"}
	recs := []resources.Peak{
		{Gate: "cmd:test", CmdSHA256: "aa", PeakBytes: 100}, {Gate: "cmd:test", CmdSHA256: "aa", PeakBytes: 300},
		{Gate: "cmd:test", CmdSHA256: "other", PeakBytes: 9999},
		{Gate: "cmd:lint", CmdSHA256: "bb", PeakBytes: 200},
	}
	if n, known := AdmissionNeed(recs, []resources.GateKey{test}, 0.9); n != 300 || !known {
		t.Errorf("one gate: need %d known %v, want 300 true (nearest rank 0.9 of 2 values; another cmd_sha256 is not used)", n, known)
	}
	if n, known := AdmissionNeed(recs, []resources.GateKey{test, lint}, 0.9); n != 300 || !known {
		t.Errorf("the largest gate wins: need %d known %v, want 300 true", n, known)
	}
	if n, known := AdmissionNeed(recs, []resources.GateKey{test, {Gate: "cmd:build", CmdSHA256: "cc"}}, 0.9); n != 300 || known {
		t.Errorf("a gate without history: need %d known %v, want 300 false", n, known)
	}
	if n, known := AdmissionNeed(recs, []resources.GateKey{{Gate: "cmd:test", CmdSHA256: "other"}}, 0.9); n != 9999 || !known {
		t.Errorf("the changed command's own records: need %d known %v", n, known)
	}
	if _, known := AdmissionNeed(recs, nil, 0.9); known {
		t.Error("no gate keys: the need is not known")
	}
}

// ---------- the reconciler, with a fake MemAvailable ----------

type memFake struct{ v atomic.Int64 }

func (m *memFake) read() (int64, error) { return m.v.Load(), nil }

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

var admKey = resources.GateKey{Gate: "cmd:test", CmdSHA256: resources.CmdSHA256("go test")}

// admHarness wires memory admission: reserve 1, a state dir, one gate
// command, and a verifier that writes one peak record of peak bytes in the
// seq directory of its LogsDir the way verifyexec does.
func admHarness(t *testing.T, state string, peak int64, mem *memFake, tasks ...string) (*harness, *lockedBuf) {
	t.Helper()
	var ts []taskDef
	for _, id := range tasks {
		ts = append(ts, taskDef{id, 1, nil})
	}
	h := harnessOf(t, ts)
	var errBuf lockedBuf
	h.cfg.MaxParallel = 4
	h.cfg.Night = NightConfig{
		StateDir: state, VerifySlots: 1, MemReserve: 1, MemQuantile: 0.9, Stderr: &errBuf,
		GateKeys:     func(project, base string) ([]resources.GateKey, error) { return []resources.GateKey{admKey}, nil },
		MemAvailable: mem.read,
	}
	var seq atomic.Int64
	h.v.outcomeReq = func(req core.VerifyRequest) core.VerifyOutcome {
		time.Sleep(100 * time.Millisecond)
		if req.LogsDir != "" && peak > 0 {
			dir := filepath.Join(req.LogsDir, string(rune('0'+seq.Add(1))))
			_ = resources.AppendPeaks(filepath.Join(dir, resources.PeaksFile), resources.Peak{
				Schema: resources.PeakSchema, Gate: admKey.Gate, CmdSHA256: admKey.CmdSHA256, PeakBytes: peak})
		}
		return passOutcome
	}
	return h, &errBuf
}

func readAdmission(t *testing.T, h *harness) []AdmissionLine {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.cfg.RunDir, admissionFile))
	if err != nil {
		t.Fatal(err)
	}
	var out []AdmissionLine
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("admission.jsonl line %q: %v", l, err)
		}
		if len(m) != 14 {
			t.Fatalf("admission.jsonl line has %d keys, want all 14: %s", len(m), l)
		}
		var al AdmissionLine
		_ = json.Unmarshal([]byte(l), &al)
		// The line follows from its own numbers.
		out2, ok := AdmissionDecide(al.NeedBytes, al.MemAvailable, al.BaseAvailable, al.InFlightNeed, al.Reserve)
		if out2 != al.Outstanding || ok != (al.Decision == decAdmit) {
			t.Fatalf("line does not recompute: %s", l)
		}
		out = append(out, al)
	}
	return out
}

func historyOf(t *testing.T, state string) []resources.Peak {
	t.Helper()
	recs, err := resources.ReadPeaks(filepath.Join(state, "resources", resources.PeaksFile))
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

// The chain of three: run one has no history and runs alone; run two reads
// what run one harvested; run three's need uses both observations.
func TestAdmissionChainOfThree(t *testing.T) {
	state := t.TempDir()
	mem := &memFake{}
	mem.v.Store(64 << 30)
	peaks := []int64{100 << 20, 300 << 20, 200 << 20}
	var needs []int64
	for i, p := range peaks {
		h, _ := admHarness(t, state, p, mem, "1.a")
		if o := h.runOutcome(); o.Status != core.RunComplete {
			t.Fatalf("run %d: %+v", i+1, o)
		}
		var v *AdmissionLine
		for _, l := range readAdmission(t, h) {
			if l.Kind == startVerify && l.Task == "1.a" && l.Decision == decAdmit {
				l := l
				v = &l
			}
		}
		if v == nil {
			t.Fatalf("run %d: no admit line for the verify", i+1)
		}
		if wantKnown := i > 0; v.NeedKnown != wantKnown {
			t.Errorf("run %d: need_known %v, want %v", i+1, v.NeedKnown, wantKnown)
		}
		needs = append(needs, v.NeedBytes)
		if got := len(historyOf(t, state)); got != i+1 {
			t.Errorf("after run %d the history has %d records, want %d (each line once)", i+1, got, i+1)
		}
	}
	// 0.9 nearest rank: of one value the value; of {100,300}, the 2nd.
	if needs[0] != 0 || needs[1] != 100<<20 || needs[2] != 300<<20 {
		t.Errorf("needs = %v, want [0 100MiB 300MiB]", needs)
	}
}

// With no history verifies run alone until the first has been harvested;
// with history they run together.
func TestAdmissionRunsAlone(t *testing.T) {
	for _, withHistory := range []bool{false, true} {
		state := t.TempDir()
		mem := &memFake{}
		mem.v.Store(64 << 30)
		if withHistory {
			_ = resources.AppendPeaks(filepath.Join(state, "resources", resources.PeaksFile), resources.Peak{
				Schema: resources.PeakSchema, Gate: admKey.Gate, CmdSHA256: admKey.CmdSHA256, PeakBytes: 1 << 20})
		}
		h, _ := admHarness(t, state, 1<<20, mem, "1.a", "1.b", "1.c")
		h.cfg.Night.VerifySlots = 3
		var cur, peak atomic.Int32
		inner := h.v.outcomeReq
		firstDone := make(chan struct{})
		var once sync.Once
		var overlapBeforeHarvest atomic.Bool
		h.v.outcomeReq = func(req core.VerifyRequest) core.VerifyOutcome {
			n := cur.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			select {
			case <-firstDone:
			default:
				if n > 1 {
					overlapBeforeHarvest.Store(true)
				}
			}
			o := inner(req)
			cur.Add(-1)
			once.Do(func() { close(firstDone) })
			return o
		}
		if o := h.runOutcome(); o.Status != core.RunComplete {
			t.Fatalf("history %v: %+v", withHistory, o)
		}
		if !withHistory && overlapBeforeHarvest.Load() {
			t.Error("no history: a verify overlapped the first one")
		}
		if withHistory && peak.Load() < 2 {
			t.Errorf("history: verifies never overlapped (peak %d) though slots and memory allow", peak.Load())
		}
	}
}

// A refused verify leaves the task verifying, charges nothing, begins one
// memory park over several polls, raises no no_progress, and starts by
// itself when memory comes back; admission.jsonl has wait then admit.
func TestAdmissionMemoryPark(t *testing.T) {
	state := t.TempDir()
	mem := &memFake{}
	mem.v.Store(10 << 20) // under the recorded need
	_ = resources.AppendPeaks(filepath.Join(state, "resources", resources.PeaksFile), resources.Peak{
		Schema: resources.PeakSchema, Gate: admKey.Gate, CmdSHA256: admKey.CmdSHA256, PeakBytes: 64 << 20})
	h, _ := admHarness(t, state, 64<<20, mem, "1.a")
	h.cfg.ProgressTimeout = 500 * time.Millisecond
	go func() {
		time.Sleep(5 * time.Second) // more than two polls, ten timeouts
		mem.v.Store(64 << 30)
	}()
	o := h.runOutcome()
	if o.Status != core.RunComplete {
		t.Fatalf("outcome %+v: a start admission refuses is not stuck (no no_progress)", o)
	}
	if n := len(h.attempts("1.a")); n != 1 {
		t.Errorf("1.a has %d attempts, a park charges none", n)
	}
	begins, ends := 0, 0
	for _, p := range parksIn(t, h, events.ParkMemory) {
		switch p.d.State {
		case events.ParkBegin:
			begins++
			if p.task != "" || !strings.Contains(p.d.Reason, "MemAvailable") || p.d.RecheckSeconds <= 0 {
				t.Errorf("memory park %+v: want run-level, the numbers as reason, a recheck", p)
			}
		case events.ParkEnd:
			ends++
		}
	}
	if begins != 1 || ends != 1 {
		t.Errorf("memory park: %d begin %d end over several polls, want one each", begins, ends)
	}
	var seq []string
	for _, l := range readAdmission(t, h) {
		if l.Kind == startVerify {
			seq = append(seq, l.Decision)
			if l.Decision == decWait && (!l.NeedKnown || l.NeedBytes != 64<<20 || l.MemAvailable != 10<<20) {
				t.Errorf("wait line %+v", l)
			}
		}
	}
	if strings.Join(seq, ",") != "wait,admit" {
		t.Errorf("verify lines %v, want wait then admit, not a line per poll", seq)
	}
	if st := h.task("1.a").Status; st != core.StatusPassed {
		t.Errorf("1.a = %s", st)
	}
}

// A refused worker start (MemAvailable under the reserve) makes no attempt
// row and parks; liveness does not call it, nor a verify that waits for
// admission, stuck, while a task stuck for another reason still is.
func TestAdmissionRefusedWorkerAndOtherStuck(t *testing.T) {
	mem := &memFake{}
	h, _ := admHarness(t, t.TempDir(), 0, mem, "1.a", "1.b", "1.c")
	h.cfg.ProgressTimeout = 300 * time.Millisecond
	h.exec(`UPDATE tasks SET status = 'running' WHERE id = '1.b'`)   // running with no worker
	h.exec(`UPDATE tasks SET status = 'verifying' WHERE id = '1.c'`) // waiting for admission
	r, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.adm.setWait(startWorker, "1.a", true)
	r.adm.setWait(startVerify, "1.c", true)
	got := livenessReason(t, r, h.cfg.ProgressTimeout)
	if !strings.HasPrefix(got, ReasonNoProgress+": ") || !strings.Contains(got, "1.b (running with no worker") {
		t.Fatalf("liveness = %q, want no_progress naming 1.b (running with no worker)", got)
	}
	if strings.Contains(got, "1.a") || strings.Contains(got, "1.c") {
		t.Errorf("liveness = %q: tasks admission refuses are not stuck", got)
	}
	// Without the waits they are.
	r.adm.setWait(startWorker, "1.a", false)
	r.adm.setWait(startVerify, "1.c", false)
	if got := livenessReason(t, r, h.cfg.ProgressTimeout); !strings.Contains(got, "1.a (ready but not dispatched") || !strings.Contains(got, "1.c (verifying with no verify running") {
		t.Errorf("liveness = %q, want 1.a and 1.c stuck once admission is not refusing them", got)
	}
}

// A worker refused by memory (MemAvailable 0, reserve 1) makes no attempt
// row and begins the memory park.
func TestAdmissionRefusedWorkerMakesNoAttempt(t *testing.T) {
	mem := &memFake{}
	h, _ := admHarness(t, t.TempDir(), 0, mem, "1.a")
	h.cfg.ProgressTimeout = 200 * time.Millisecond
	go func() {
		time.Sleep(3 * time.Second)
		mem.v.Store(64 << 30)
	}()
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("%+v", o)
	}
	var ls []AdmissionLine
	for _, l := range readAdmission(t, h) {
		if l.Kind == startWorker {
			ls = append(ls, l)
		}
	}
	if len(ls) != 2 || ls[0].Decision != decWait || ls[1].Decision != decAdmit || ls[0].NeedBytes != 0 {
		t.Errorf("worker lines %+v, want wait then admit with need 0", ls)
	}
	if n := len(parksIn(t, h, events.ParkMemory)); n != 2 {
		t.Errorf("%d memory park events, want one begin and one end", n)
	}
	if n := len(h.attempts("1.a")); n != 1 {
		t.Errorf("%d attempts, want the one made after memory came back", n)
	}
}

// An unreadable MemAvailable turns memory admission off with one stderr
// line; the slots still apply.
func TestAdmissionMemInfoUnreadable(t *testing.T) {
	state := t.TempDir()
	mem := &memFake{}
	h, errBuf := admHarness(t, state, 0, mem, "1.a", "1.b", "1.c")
	h.cfg.Night.MemAvailable = func() (int64, error) { return 0, errors.New("/proc/meminfo: no MemAvailable line") }
	var cur, peak atomic.Int32
	h.v.outcomeReq = func(req core.VerifyRequest) core.VerifyOutcome {
		n := cur.Add(1)
		if n > peak.Load() {
			peak.Store(n)
		}
		time.Sleep(100 * time.Millisecond)
		cur.Add(-1)
		return passOutcome
	}
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("%+v", o)
	}
	if got := strings.Count(errBuf.String(), "gosplan run: memory admission is off: "); got != 1 {
		t.Errorf("stderr %q: want one 'memory admission is off' line", errBuf.String())
	}
	if peak.Load() != 1 {
		t.Errorf("peak %d verifies, the slot (1) still applies", peak.Load())
	}
	if _, err := os.Stat(filepath.Join(h.cfg.RunDir, admissionFile)); err == nil {
		t.Error("admission.jsonl written with memory admission off")
	}
}

// The harvest appends each line once: two verifies of one task (the first
// could not verify) give two lines, and a verify that wrote no file is no
// error.
func TestAdmissionHarvestOnce(t *testing.T) {
	state := t.TempDir()
	mem := &memFake{}
	mem.v.Store(64 << 30)
	h, _ := admHarness(t, state, 5<<20, mem, "1.a", "1.b")
	inner := h.v.outcomeReq
	h.v.outcomeReq = func(req core.VerifyRequest) core.VerifyOutcome {
		if req.Task == "1.b" {
			return passOutcome // no peaks.jsonl: a cache hit
		}
		o := inner(req)
		if len(h.v.callsFor("1.a")) == 1 {
			return core.VerifyOutcome{Exit: 2, Detail: "could not verify"}
		}
		return o
	}
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("%+v", o)
	}
	if n := len(h.v.callsFor("1.a")); n != 2 {
		t.Fatalf("1.a verified %d times, want 2", n)
	}
	if got := len(historyOf(t, state)); got != 2 {
		t.Errorf("history has %d lines, want 2 (one per verify of 1.a that wrote one, none for 1.b)", got)
	}
}

// A dispatch that ends without a launch releases its worker reservation.
func TestAdmissionDispatchWithoutLaunchReleases(t *testing.T) {
	mem := &memFake{}
	mem.v.Store(64 << 30)
	h, _ := admHarness(t, t.TempDir(), 0, mem, "1.a")
	h.w.prepareErr = map[string]error{"1.a": core.ErrMergeConflict}
	if o := h.runOutcome(); o.Status != core.RunHalted {
		t.Fatalf("%+v", o)
	}
	r, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.admit(startReq{kind: startWorker, task: "x", key: "worker/x"})
	if len(r.adm.flights) != 1 {
		t.Fatalf("flights %v", r.adm.flights)
	}
	r.workerSettled("x") // no live worker: dispatch ended without a launch
	if len(r.adm.flights) != 0 {
		t.Errorf("reservation leaked: %v", r.adm.flights)
	}
	_ = context.Background()
}
