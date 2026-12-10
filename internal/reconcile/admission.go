package reconcile

// Admission (OPERATION_STAMINA): how many verifies run at once, and whether
// there is memory for the next start.
//
// Verify slots. NightConfig.VerifySlots bounds the verifies, merge gate runs
// and tip gate runs in flight together (0 = no separate cap). A verifying
// task whose verify has not started because it has no slot or no memory
// holds no --max-parallel slot (slotsUsed).
//
// Memory. Before a worker, a verify or a gate run starts, MemAvailable is
// read and the start is admitted when
//
//	mem_available - outstanding >= need + mem_reserve
//	outstanding = max(0, sum(need of starts in flight) - max(0, base_available - mem_available))
//
// base_available is MemAvailable as read when the oldest start still in
// flight was admitted: the drop since then is taken as memory the starts in
// flight already use. The need of a worker is 0: workers are not measured in
// this operation. The need of a verify or gate run is the largest, over its
// gate commands, of the --mem-quantile quantile of that gate's recorded
// peaks in the project history (<state dir>/resources/peaks.jsonl). A gate
// with no recorded peak makes the start run alone (no other verify or gate
// run in flight), with that gate counted as 0: its run is the observation.
//
// Unverified: the rusage peaks are lower bounds (the largest single
// process); the drop in MemAvailable is attributed to gosplan's starts
// though other processes move it too. The rule is conservative when other
// processes free memory and optimistic by what they take. Two orchestrators
// on one host each see only their own starts.
//
// Locks: admitter.mu is a leaf. It is taken under stateMu (dispatch's slot
// count), r.mu (liveness) and nothing else is taken while it is held; the
// park calls (beginPark, endPark) happen outside it.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/clean"
	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/events"
	"github.com/MaxwellIsaacs/gosplan/internal/resources"
)

// AdmissionSchema is the schema tag of a line of admission.jsonl.
const AdmissionSchema = "gosplan.admission/v1"

// admissionFile is the name of the log of memory decisions in the run dir.
const admissionFile = "admission.jsonl"

// Kinds of start, and the decisions.
const (
	startWorker = "worker"
	startVerify = "verify"
	startGate   = "gate"

	decAdmit = "admit"
	decWait  = "wait"
)

// AdmissionLine is one line of admission.jsonl. Every key is always there.
type AdmissionLine struct {
	Schema        string  `json:"schema"`
	TS            string  `json:"ts"`
	Kind          string  `json:"kind"`
	Task          string  `json:"task"`
	NeedBytes     int64   `json:"need_bytes"`
	NeedKnown     bool    `json:"need_known"`
	MemAvailable  int64   `json:"mem_available"`
	BaseAvailable int64   `json:"base_available"`
	InFlightNeed  int64   `json:"in_flight_need"`
	Outstanding   int64   `json:"outstanding"`
	Reserve       int64   `json:"reserve"`
	Quantile      float64 `json:"quantile"`
	Decision      string  `json:"decision"`
	Why           string  `json:"why"`
}

// AdmissionOutstanding is the part of the starts in flight's reservations
// not yet visible as a drop in MemAvailable. It is never negative.
func AdmissionOutstanding(inFlightNeed, baseAvailable, memAvailable int64) int64 {
	return max(0, inFlightNeed-max(0, baseAvailable-memAvailable))
}

// AdmissionDecide is the formula: the outstanding reservation, and whether
// mem_available - outstanding >= need + reserve.
func AdmissionDecide(need, memAvailable, baseAvailable, inFlightNeed, reserve int64) (outstanding int64, admit bool) {
	outstanding = AdmissionOutstanding(inFlightNeed, baseAvailable, memAvailable)
	return outstanding, memAvailable-outstanding >= need+reserve
}

// AdmissionNeed is the need of a start with the gates keys: the largest, over
// the keys, of the q-quantile of the matching recorded peaks. known is false
// when there is no key or a key has no recorded peak (counted as 0).
func AdmissionNeed(recs []resources.Peak, keys []resources.GateKey, q float64) (need int64, known bool) {
	known = len(keys) > 0
	for _, k := range keys {
		n, ok := resources.NeedFor(recs, k, q)
		if !ok {
			known = false
			continue
		}
		need = max(need, n)
	}
	return need, known
}

type flight struct {
	need  int64
	avail int64 // MemAvailable when it was admitted
	seq   int
	kind  string
}

type waitKey struct{ kind, task string }

type memWait struct {
	task, kind string
	reason     string
}

// admitter is the in-flight table and the waiting sets.
type admitter struct {
	mu      sync.Mutex
	seq     int
	flights map[string]*flight
	waitSet map[waitKey]bool    // starts admission refused: liveness does not call them stuck
	memWait map[string]*memWait // starts refused by memory (a decision `wait` line): the park lasts while any
	waitLn  map[string]bool     // keys whose `wait` line is written and not yet followed by `admit`
	reason  string              // the latest refusal's numbers
	memOff  bool
	noted   map[string]bool

	keysOnce sync.Once
	keys     []resources.GateKey
}

func newAdmitter() *admitter {
	return &admitter{flights: map[string]*flight{}, waitSet: map[waitKey]bool{}, memWait: map[string]*memWait{},
		waitLn: map[string]bool{}, noted: map[string]bool{}}
}

// setWait marks (or clears) a start of kind for task as refused by
// admission. It reports whether the mark is new.
func (a *admitter) setWait(kind, task string, on bool) (changed bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	k := waitKey{kind, task}
	if a.waitSet[k] == on {
		return false
	}
	if on {
		a.waitSet[k] = true
	} else {
		delete(a.waitSet, k)
	}
	return true
}

// waiting reports whether a start of kind for task is refused by admission.
func (a *admitter) waiting(kind, task string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.waitSet[waitKey{kind, task}]
}

// waiters are the tasks whose starts admission refused.
func (a *admitter) waiters() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var ids []string
	for k := range a.waitSet {
		if k.task != "" && !slices.Contains(ids, k.task) {
			ids = append(ids, k.task)
		}
	}
	return ids
}

// note reports whether this is the first time key is noted.
func (a *admitter) noteOnce(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.noted[key] {
		return false
	}
	a.noted[key] = true
	return true
}

func (r *Reconciler) readMem() (int64, error) {
	if f := r.cfg.Night.MemAvailable; f != nil {
		return f()
	}
	return resources.MemAvailable(resources.MeminfoPath)
}

func (r *Reconciler) historyPath() string {
	if r.cfg.Night.StateDir == "" {
		return ""
	}
	return filepath.Join(r.cfg.Night.StateDir, "resources", resources.PeaksFile)
}

// gateKeys is the project's gate commands, asked once per run.
func (r *Reconciler) gateKeys() []resources.GateKey {
	a := r.adm
	a.keysOnce.Do(func() {
		if r.cfg.Night.GateKeys == nil {
			return
		}
		keys, err := r.cfg.Night.GateKeys(r.cfg.Project, r.snapshot().run.BaseSHA)
		if err != nil {
			fmt.Fprintf(r.parkStderr(), "gosplan run: memory admission: the gate commands are unknown (%v): every verify runs alone\n", err)
			return
		}
		a.keys = keys
	})
	return a.keys
}

// startReq names one start asking for admission. key identifies it across
// polls: one `wait` line per key until it is admitted.
type startReq struct{ kind, task, key string }

// admitResult is the answer of admit.
type admitResult struct {
	ok  bool
	why string // "slot", "alone" or "memory" when not ok
}

// admit decides one start and, when admitted, registers it in flight. The
// slot check, the alone rule and the registration are one critical section.
func (r *Reconciler) admit(q startReq) admitResult {
	n := r.cfg.Night
	a := r.adm
	isGate := q.kind != startWorker
	memOn := n.MemReserve > 0
	var keys []resources.GateKey
	var hist []resources.Peak
	if memOn && isGate {
		keys = r.gateKeys() // outside a.mu: it takes stateMu
		if p := r.historyPath(); p != "" {
			hist, _ = resources.ReadPeaks(p)
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	gates := 0
	for _, f := range a.flights {
		if f.kind != startWorker {
			gates++
		}
	}
	if isGate && n.VerifySlots > 0 && gates >= min(n.VerifySlots, r.cfg.MaxParallel) {
		return admitResult{why: "slot"}
	}
	register := func(need, avail int64) {
		a.seq++
		a.flights[q.key] = &flight{need: need, avail: avail, seq: a.seq, kind: q.kind}
	}
	if !memOn || a.memOff {
		register(0, 0)
		return admitResult{ok: true}
	}
	need, known := int64(0), true
	if isGate {
		need, known = AdmissionNeed(hist, keys, n.MemQuantile)
		if !known && gates > 0 {
			return admitResult{why: "alone"} // its run is the observation
		}
	}
	avail, err := r.readMem()
	if err != nil {
		a.memOff = true
		fmt.Fprintf(r.parkStderr(), "gosplan run: memory admission is off: %v\n", err)
		register(0, 0)
		return admitResult{ok: true}
	}
	var oldest *flight
	inFlight := int64(0)
	for _, f := range a.flights {
		inFlight += f.need
		if oldest == nil || f.seq < oldest.seq {
			oldest = f
		}
	}
	base := avail
	if oldest != nil {
		base = oldest.avail
	}
	out, admit := AdmissionDecide(need, avail, base, inFlight, n.MemReserve)
	line := AdmissionLine{
		Schema: AdmissionSchema, TS: r.cfg.Now().UTC().Format(time.RFC3339Nano), Kind: q.kind, Task: q.task,
		NeedBytes: need, NeedKnown: known, MemAvailable: avail, BaseAvailable: base, InFlightNeed: inFlight,
		Outstanding: out, Reserve: n.MemReserve, Quantile: n.MemQuantile, Decision: decWait,
	}
	line.Why = fmt.Sprintf("mem_available %d - outstanding %d = %d, under need %d + reserve %d", avail, out, avail-out, need, n.MemReserve)
	if admit {
		line.Decision = decAdmit
		line.Why = fmt.Sprintf("mem_available %d - outstanding %d = %d, at least need %d + reserve %d", avail, out, avail-out, need, n.MemReserve)
		register(need, avail)
		delete(a.memWait, q.key)
		delete(a.waitLn, q.key)
		r.writeAdmissionLocked(line)
		return admitResult{ok: true}
	}
	a.reason = fmt.Sprintf("MemAvailable is %s, %s of it is still reserved by starts in flight, the next %s start needs %s and %s is kept free (--mem-reserve)",
		clean.HumanBytes(avail), clean.HumanBytes(out), q.kind, clean.HumanBytes(need), clean.HumanBytes(n.MemReserve))
	a.memWait[q.key] = &memWait{task: q.task, kind: q.kind, reason: a.reason}
	if !a.waitLn[q.key] {
		a.waitLn[q.key] = true
		r.writeAdmissionLocked(line)
	}
	return admitResult{why: "memory"}
}

// writeAdmissionLocked appends one line to <RunDir>/admission.jsonl (0600,
// O_APPEND, one Write). A failure is one stderr note: the decision stands.
func (r *Reconciler) writeAdmissionLocked(l AdmissionLine) {
	fail := func(err error) {
		if r.adm.noted["admission.jsonl"] {
			return
		}
		r.adm.noted["admission.jsonl"] = true
		fmt.Fprintf(r.parkStderr(), "gosplan run: cannot write %s: %v\n", admissionFile, err)
	}
	b, err := json.Marshal(l)
	if err != nil {
		fail(err)
		return
	}
	f, err := os.OpenFile(filepath.Join(r.cfg.RunDir, admissionFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		fail(err)
		return
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		fail(err)
	}
	if err := f.Close(); err != nil {
		fail(err)
	}
}

// release takes key out of flight. It does not wake anyone (admissionWake).
func (r *Reconciler) release(key string) {
	a := r.adm
	a.mu.Lock()
	delete(a.flights, key)
	a.mu.Unlock()
}

// forget drops the memory wait of key (a start that gave up).
func (r *Reconciler) forget(key string) {
	a := r.adm
	a.mu.Lock()
	delete(a.memWait, key)
	delete(a.waitLn, key)
	a.mu.Unlock()
}

// admissionWake requeues the tasks whose starts admission refused: a slot,
// a "runs alone" hold or memory may have been freed.
func (r *Reconciler) admissionWake() {
	for _, id := range r.adm.waiters() {
		r.queue.Add(taskKey(id))
	}
}

// memParkSync begins the run-level `memory` park while a start waits for
// memory, and ends it when none does. No lock may be held.
func (r *Reconciler) memParkSync(ctx context.Context) error {
	a := r.adm
	a.mu.Lock()
	waiting, reason := len(a.memWait) > 0, a.reason
	a.mu.Unlock()
	_, open := r.openPark(events.ParkMemory, "")
	switch {
	case waiting && !open:
		return r.beginPark(ctx, park{Kind: events.ParkMemory, Reason: reason, Recheck: pollInterval})
	case !waiting && open:
		return r.endPark(ctx, events.ParkMemory, "", "no start is waiting for memory")
	}
	return nil
}

// admissionTick (the run key): forgets the waits of tasks that left the
// state they waited in, then syncs the park.
func (r *Reconciler) admissionTick(ctx context.Context, snap *memState) error {
	a := r.adm
	a.mu.Lock()
	for k := range a.waitSet {
		t := snap.tasks[k.task]
		if t == nil || (k.kind == startVerify) != (t.Status == core.StatusVerifying) || (k.kind != startVerify && t.Status != core.StatusPending) {
			delete(a.waitSet, k)
		}
	}
	for key, w := range a.memWait {
		if w.task == "" {
			continue // the tip gate's bisection forgets its own
		}
		t := snap.tasks[w.task]
		if t == nil || (w.kind == startVerify) != (t.Status == core.StatusVerifying) || (w.kind != startVerify && t.Status != core.StatusPending) {
			delete(a.memWait, key)
			delete(a.waitLn, key)
		}
	}
	a.mu.Unlock()
	return r.memParkSync(ctx)
}

// slotsUsed is what holds --max-parallel slots among tasks: running tasks
// and verifying ones, except (with a verify-slot cap) those whose verify
// waits for admission. Gate runs in flight are added by the caller.
func (r *Reconciler) slotsUsed(m *memState) int {
	if r.cfg.Night.VerifySlots <= 0 {
		return countActive(m)
	}
	n := 0
	for _, t := range m.tasks {
		switch t.Status {
		case core.StatusRunning:
			n++
		case core.StatusVerifying:
			if !r.adm.waiting(startVerify, t.ID) {
				n++
			}
		}
	}
	return n
}

// admitWorker asks to start a worker for task id. false: it waits.
func (r *Reconciler) admitWorker(ctx context.Context, id string) (bool, error) {
	res := r.admit(startReq{kind: startWorker, task: id, key: "worker/" + id})
	r.adm.setWait(startWorker, id, !res.ok)
	err := r.memParkSync(ctx)
	if res.ok && err != nil {
		r.release("worker/" + id)
	}
	return res.ok && err == nil, err
}

// workerSettled releases the worker reservation of id when dispatch ended
// without a launch; a launched worker is released by its exit (handleExit).
func (r *Reconciler) workerSettled(id string) {
	r.mu.Lock()
	launched := r.live[id] != nil
	r.mu.Unlock()
	if !launched {
		r.release("worker/" + id)
	}
}

// workerExited releases the reservation of a worker whose exit is recorded.
func (r *Reconciler) workerExited(id string) {
	r.release("worker/" + id)
	r.admissionWake()
}

// harvest appends the records of the peaks files to the project history,
// each line once (the caller names only what appeared during its call).
func (r *Reconciler) harvest(files ...string) {
	hp := r.historyPath()
	if hp == "" {
		return
	}
	for _, f := range files {
		recs, err := resources.ReadPeaks(f)
		if err != nil || len(recs) == 0 {
			continue // a missing file (a cache hit writes none) is no error
		}
		if err := resources.AppendPeaks(hp, recs...); err != nil && r.adm.noteOnce("history") {
			fmt.Fprintf(r.parkStderr(), "gosplan run: cannot append to the peak history %s: %v\n", hp, err)
		}
	}
}

// subdirs are the names of the directories in dir.
func subdirs(dir string) map[string]bool {
	out := map[string]bool{}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if e.IsDir() {
			out[e.Name()] = true
		}
	}
	return out
}

// newPeakFiles are the peaks.jsonl files of the directories of dir that were
// not there before.
func newPeakFiles(dir string, before map[string]bool) []string {
	var names []string
	for n := range subdirs(dir) {
		if !before[n] {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	var out []string
	for _, n := range names {
		out = append(out, filepath.Join(dir, n, resources.PeaksFile))
	}
	return out
}
