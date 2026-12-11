// Package notify tells the operator what an unattended run is doing: it
// follows a run's events.jsonl and, from the events alone (plus the clock
// for the park rule), appends one gosplan.notify/v1 line per notification
// to <run dir>/notify.jsonl and, with --notify-cmd, starts a program per
// line. It never reads a secret, never writes the store and never changes
// the run: every failure of its own is one stderr line and the run goes on.
//
// The notifications (OPERATION_STAMINA, night shift):
//
//   - task_blocked: a task_state event to `blocked`, with the question and
//     the command that answers it;
//   - parked: a park of any kind but `answer` open for --notify-after with
//     no end;
//   - run_finished: a run that ended complete or halted.
//
// Each event is notified exactly once per run, across resumes: the lines
// already in notify.jsonl are read before anything else is.
package notify

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/events"
	"github.com/MaxwellIsaacs/gosplan/internal/reconcile"
)

// Schema is the `schema` of every line of notify.jsonl.
const Schema = "gosplan.notify/v1"

// The kinds of notification (`kind`).
const (
	KindTaskBlocked = "task_blocked"
	KindParked      = "parked"
	KindRunFinished = "run_finished"
)

// The run statuses a run_finished line carries (`status`). Complete and
// halted runs are told; an aborted run is not (the operator's own signal
// ended it).
const (
	StatusComplete = "complete"
	StatusHalted   = "halted"
	StatusAborted  = "aborted"
)

// blockedPrefix starts the blocked reason of a worker that ended its final
// message with the blocked marker (reconcile.go writes it; prompt.go tells
// the worker to). What follows it is the question.
const blockedPrefix = "GOSPLAN_BLOCKED: "

// lookEvery is how often the log is read and the park clock compared. It
// restates pollInterval, the reconciler's own poll
// (internal/reconcile/reconcile.go: its requeue of the run key while the run
// is not done). Nothing else is timed by it.
const lookEvery = 2 * time.Second

// Config is everything the notifier needs. The clock (Now), the look
// interval (LookEvery) and the paths are fields, so that no test sleeps for
// a policy default.
type Config struct {
	Run           string
	Project       string // absolute
	StateDir      string // absolute
	SpecDir       string // absolute
	IntegrationBr string // the branch passed heads are merged into
	EventsPath    string // <run dir>/events.jsonl
	NotifyPath    string // <run dir>/notify.jsonl
	Night         reconcile.NightConfig
	NotifyAfter   time.Duration // --notify-after
	NotifyCmd     string        // --notify-cmd; "" starts nothing
	NotifyTimeout time.Duration // --notify-timeout
	LookEvery     time.Duration // zero: lookEvery
	Now           func() time.Time
	Stderr        io.Writer // one Fprintf per line; nil discards

	// EventTime returns the ts column of the events-table row with id eid
	// (the "eid" a flushed line carries in its data): the time of the
	// transition, written in the same transaction as the status change.
	// Nil or failed, a task_blocked deadline counts from the line's ts.
	EventTime func(ctx context.Context, eid int64) (time.Time, error)
	// BaseSHA returns the run's base commit (nil or failed: a complete run
	// gives the status command instead of the git log).
	BaseSHA func(ctx context.Context) (string, error)
	// Flush appends the run's unflushed events to EventsPath. Finish calls
	// it once, before its last read (nil: not called).
	Flush func(ctx context.Context) error
}

// Record is one line of notify.jsonl. The fields are its keys, in the order
// they are written; every key is on every line.
type Record struct {
	Schema   string `json:"schema"`
	Seq      int64  `json:"seq"`
	TS       string `json:"ts"` // RFC 3339Nano, UTC
	Kind     string `json:"kind"`
	Run      string `json:"run"`
	Project  string `json:"project"`
	StateDir string `json:"state_dir"`
	SpecDir  string `json:"spec_dir"`
	Task     string `json:"task"`
	Status   string `json:"status"`
	Reason   string `json:"reason"`
	// Question is a task_blocked's blocked reason without a leading
	// "GOSPLAN_BLOCKED: ".
	Question string `json:"question"`
	ParkKind string `json:"park_kind"`
	// Deadline is when a task_blocked's answer wait ends or a parked park's
	// `until`; else "".
	Deadline string   `json:"deadline"`
	EventSeq int64    `json:"event_seq"`
	Next     []string `json:"next"`
	Headline string   `json:"headline"`
	Body     string   `json:"body"`
}

type heldKey struct {
	kind string
	seq  int64
}

type parkKey struct {
	kind, task string
}

// openPark is a park whose begin was read and whose end has not been.
type openPark struct {
	seq           int64
	ts            time.Time
	kind, task    string
	reason, until string
	told          bool
}

// delivery is one line to hand to the notify command.
type delivery struct {
	headline, body string
	line           []byte // the bytes in the file, with the newline
}

// Notifier follows one run's event log. Start creates one and returns its
// Finish.
type Notifier struct {
	ctx context.Context
	cfg Config

	// The state below belongs to one goroutine at a time: the follower's,
	// or Finish's once the follower has stopped.
	offset    int64            // bytes of events.jsonl consumed
	lines     int64            // whole lines consumed so far
	deadUntil int64            // park begins before this offset belong to a process that is gone
	held      map[heldKey]bool // (kind, event_seq) already notified
	seq       int64            // the seq of the last line
	pad       bool             // notify.jsonl ends in an unterminated line
	parks     map[parkKey]*openPark

	stop      chan struct{}
	following chan struct{} // closed once the follower has exited
	once      sync.Once

	deliverMu  sync.Mutex
	queue      []delivery
	delivering bool
	deliverWG  sync.WaitGroup // the deliveries still owed or running
}

// Start reads notify.jsonl and events.jsonl synchronously (a notification
// owed from before a crash is written before it returns; a park begin
// already in the log belongs to a process that is gone and is never
// notified), then starts the follower in the background. The returned
// function stops the follower, flushes, reads the log to its end, writes
// every task_blocked and run_finished still owed, waits for the deliveries
// and returns; it is safe to call when nothing was ever read, and again.
//
// ctx is the run's. It may be cancelled before or during Start: neither
// the last read nor a delivery depends on it. Start never panics.
func Start(ctx context.Context, cfg Config) (finish func()) {
	n := newNotifier(ctx, cfg)
	n.firstRead()
	go n.follow()
	return n.Finish
}

// firstRead is the synchronous part of Start: the record and the log. A
// failure of its own is a stderr line; the follower starts regardless, so
// that Finish can always stop it.
func (n *Notifier) firstRead() {
	defer n.recoverTo("first read")
	n.readRecord()
	n.pull(true) // only what is already owed: no park is told
}

func newNotifier(ctx context.Context, cfg Config) *Notifier {
	n := &Notifier{ctx: ctx, cfg: cfg, held: map[heldKey]bool{},
		stop: make(chan struct{}), following: make(chan struct{})}
	if cfg.Now == nil {
		n.cfg.Now = time.Now
	}
	if cfg.Stderr == nil {
		n.cfg.Stderr = io.Discard
	}
	n.readRecord()
	return n
}

// look is one look at the log and the park clock.
func (n *Notifier) look() {
	n.pull(false)
	n.tellParks()
}

func (n *Notifier) lookEvery() time.Duration {
	if n.cfg.LookEvery > 0 {
		return n.cfg.LookEvery
	}
	return lookEvery
}

func (n *Notifier) now() time.Time { return n.cfg.Now() }

// warn prints one stderr line.
func (n *Notifier) warn(format string, a ...any) {
	fmt.Fprintf(n.cfg.Stderr, "gosplan run: notify: "+format+"\n", a...)
}

// recoverTo reports a panic of the notifier's own as a stderr line, so that
// it never reaches the run.
func (n *Notifier) recoverTo(what string) {
	if r := recover(); r != nil {
		n.warn("%s: %v", what, r)
	}
}

// readRecord loads notify.jsonl: which (kind, event_seq) it already holds
// and the seq of its last line.
func (n *Notifier) readRecord() {
	b, err := os.ReadFile(n.cfg.NotifyPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.EISDIR) {
		// A directory at the path needs no line here: the write it makes
		// impossible reports it.
		n.warn("read %s: %v", n.cfg.NotifyPath, err)
		return
	}
	if len(b) > 0 && b[len(b)-1] != '\n' {
		// Torn by a crash: the next line starts on a line of its own.
		n.pad = true
		if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
			b = b[:i+1]
		} else {
			b = nil
		}
	}
	for i, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var r struct {
			Kind     string `json:"kind"`
			Seq      int64  `json:"seq"`
			EventSeq int64  `json:"event_seq"`
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			n.warn("notify.jsonl line %d: %v", i+1, err)
			continue
		}
		n.held[heldKey{r.Kind, r.EventSeq}] = true
		n.seq = max(n.seq, r.Seq)
	}
}

// follow reads the log and compares the park clock on every look until
// Finish stops it.
func (n *Notifier) follow() {
	defer close(n.following)
	defer n.recoverTo("follower")
	t := time.NewTicker(n.lookEvery())
	defer t.Stop()
	for {
		select {
		case <-n.stop:
			return
		case <-t.C:
			n.look()
		}
	}
}

// Finish ends the notifier; see Start.
func (n *Notifier) Finish() {
	n.once.Do(func() {
		defer n.recoverTo("finish")
		close(n.stop)
		<-n.following
		if n.cfg.Flush != nil {
			// After a halt or an error return the last events may still be
			// in the store's outbox.
			_ = n.cfg.Flush(context.WithoutCancel(n.ctx))
		}
		n.pull(false)
		n.deliverWG.Wait()
	})
}

// pull reads the whole lines of events.jsonl past the offset consumed and
// hands each to onLine. A partial last line stays for the next look. A
// missing file is an empty log.
//
// A park begin is live only if it was appended after the first read (first,
// which Start makes before the reconciler starts): one already in the log
// belongs to a process that is gone (parks live in memory, and the new
// process writes a new begin if the condition still holds), and so does one
// in the part of a replaced or truncated file that was read before.
func (n *Notifier) pull(first bool) {
	f, err := os.Open(n.cfg.EventsPath)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			n.warn("read %s: %v", n.cfg.EventsPath, err)
		}
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		n.warn("stat %s: %v", n.cfg.EventsPath, err)
		return
	}
	if st.Size() < n.offset {
		// Replaced or truncated: read it again from the start. A park begin
		// before the offset already consumed belongs to a process that is
		// gone, like one written before Start.
		n.deadUntil, n.offset, n.lines, n.parks = n.offset, 0, 0, nil
	}
	if st.Size() == n.offset {
		return
	}
	if _, err := f.Seek(n.offset, io.SeekStart); err != nil {
		n.warn("read %s: %v", n.cfg.EventsPath, err)
		return
	}
	if first {
		// Every park begin already in the log is a dead process's, below.
		n.deadUntil = st.Size()
	}
	br := bufio.NewReader(f)
	for {
		line, rerr := br.ReadBytes('\n')
		if rerr != nil {
			// io.EOF: the last line is not whole yet.
			if rerr != io.EOF {
				n.warn("read %s: %v", n.cfg.EventsPath, rerr)
			}
			break
		}
		start := n.offset
		n.offset += int64(len(line))
		n.lines++
		n.onLine(line, n.lines, start)
	}
	if first {
		n.deadUntil = n.offset
	}
}

func (n *Notifier) onLine(line []byte, num, start int64) {
	line = line[:len(line)-1]
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	var ev events.Event
	if err := json.Unmarshal(line, &ev); err != nil {
		n.warn("events.jsonl line %d: %v", num, err)
		return
	}
	if ev.Run != n.cfg.Run {
		return // another run's line, appended to the same file
	}
	data := func(v any) error { return json.Unmarshal(ev.Data, v) }
	switch ev.Type {
	case events.TaskState:
		var d events.TaskStateData
		if err := data(&d); err != nil {
			n.warn("events.jsonl line %d: %v", num, err)
			return
		}
		n.taskBlocked(ev, d)
	case events.Park:
		var p events.ParkData
		if err := data(&p); err != nil {
			n.warn("events.jsonl line %d: %v", num, err)
			return
		}
		n.park(ev, p, start)
	case events.RunFinished:
		var d events.RunFinishedData
		if err := data(&d); err != nil {
			n.warn("events.jsonl line %d: %v", num, err)
			return
		}
		n.runFinished(ev, d)
	}
}

// taskBlocked notifies a task_state event to `blocked`: once, with the
// question and the command that answers it.
func (n *Notifier) taskBlocked(ev events.Event, d events.TaskStateData) {
	if d.To != "blocked" || ev.Task == "" || n.held[heldKey{KindTaskBlocked, ev.Seq}] {
		return
	}
	n.held[heldKey{KindTaskBlocked, ev.Seq}] = true
	wait, _ := reconcile.AnswerWaitFor(n.cfg.Night, ev.Task, d.Reason)
	deadline := ""
	if wait != 0 {
		// The transition time, not the time the line was appended.
		t, err := n.eventTime(ev)
		if err != nil {
			n.warn("event %d: %v; the deadline counts from the line's time", ev.Seq, err)
			t = ev.TS
		}
		deadline = t.Add(wait).UTC().Format(time.RFC3339Nano)
	}
	q := strings.TrimPrefix(d.Reason, blockedPrefix)
	second := "task " + ev.Task + " is blocked; the run does not wait for an answer"
	if deadline != "" {
		second = "task " + ev.Task + " is blocked; the run waits for an answer until " + deadline
	}
	rec := n.newRecord(KindTaskBlocked, ev.Seq)
	rec.Task, rec.Status, rec.Reason, rec.Question, rec.Deadline = ev.Task, "blocked", d.Reason, q, deadline
	rec.Next = []string{"gosplan", "unblock", "--project", n.cfg.Project, "--state-dir", n.cfg.StateDir, "--run", n.cfg.Run, "--task", ev.Task, "--answer"}
	rec.Headline = headline("gosplan " + n.cfg.Run + ": task " + ev.Task + " blocked: " + q)
	rec.Body = n.body(second, d.Reason, rec.Next, true)
	n.emit(rec)
}

// eventTime is the time of the events-table row the line names.
func (n *Notifier) eventTime(ev events.Event) (time.Time, error) {
	var d struct {
		EID *int64 `json:"eid"`
	}
	if err := json.Unmarshal(ev.Data, &d); err != nil || d.EID == nil || n.cfg.EventTime == nil {
		return time.Time{}, errors.New("the line names no events row")
	}
	return n.cfg.EventTime(context.WithoutCancel(n.ctx), *d.EID)
}

// park opens or closes a park. A begin already in the log when the run's
// process started belongs to a process that is gone and is never notified;
// a second begin with no end between replaces the first.
func (n *Notifier) park(ev events.Event, p events.ParkData, start int64) {
	key := parkKey{p.Kind, ev.Task}
	switch p.State {
	case events.ParkBegin:
		if p.Kind == events.ParkAnswer || start < n.deadUntil {
			return
		}
		if n.parks == nil {
			n.parks = map[parkKey]*openPark{}
		}
		n.parks[key] = &openPark{seq: ev.Seq, ts: ev.TS, kind: p.Kind, task: ev.Task, reason: p.Reason, until: p.Until}
	case events.ParkEnd:
		delete(n.parks, key)
	}
}

// tellParks notifies every live park open for --notify-after, once each.
func (n *Notifier) tellParks() {
	now := n.now()
	for _, p := range slices.SortedFunc(maps.Values(n.parks), func(a, b *openPark) int { return cmp.Compare(a.seq, b.seq) }) {
		if p.told || now.Sub(p.ts) < n.cfg.NotifyAfter {
			continue
		}
		p.told = true
		who := "(" + p.kind + ")"
		if p.task != "" {
			who = "(" + p.kind + ", " + p.task + ")"
		}
		rec := n.newRecord(KindParked, p.seq)
		rec.Task, rec.Status, rec.Reason, rec.ParkKind, rec.Deadline = p.task, "parked", p.reason, p.kind, p.until
		rec.Next = []string{"gosplan", "status", "--state-dir", n.cfg.StateDir, "--run", n.cfg.Run}
		rec.Headline = headline("gosplan " + n.cfg.Run + ": parked " + who + ": " + p.reason)
		second := "parked since " + utc(p.ts) + ": " + p.kind
		if p.until != "" {
			second += ", until " + p.until
		}
		rec.Body = n.body(second, p.reason, rec.Next, false)
		n.emit(rec)
	}
}

// runFinished closes every park and notifies a run that ended complete or
// halted, once. An aborted run is not notified.
func (n *Notifier) runFinished(ev events.Event, d events.RunFinishedData) {
	n.parks = nil
	if d.Status != StatusComplete && d.Status != StatusHalted {
		return
	}
	if n.held[heldKey{KindRunFinished, ev.Seq}] {
		return
	}
	n.held[heldKey{KindRunFinished, ev.Seq}] = true
	rec := n.newRecord(KindRunFinished, ev.Seq)
	rec.Status, rec.Reason = d.Status, d.Reason
	if d.Status == StatusHalted {
		rec.Next = []string{"gosplan", "run", "--spec", n.cfg.SpecDir, "--project", n.cfg.Project, "--state-dir", n.cfg.StateDir, "--continue", n.cfg.Run}
	} else {
		rec.Next = []string{"gosplan", "status", "--state-dir", n.cfg.StateDir, "--run", n.cfg.Run}
		if n.cfg.BaseSHA != nil {
			base, err := n.cfg.BaseSHA(context.WithoutCancel(n.ctx))
			if err != nil {
				n.warn("%v", err)
			} else {
				rec.Next = []string{"git", "-C", n.cfg.Project, "log", "--stat", base + ".." + n.cfg.IntegrationBr}
			}
		}
	}
	// Just the status when the reason is empty.
	text := "gosplan " + n.cfg.Run + ": " + d.Status
	if d.Reason != "" {
		text += ": " + d.Reason
	}
	rec.Headline = headline(text)
	rec.Body = n.body("the run is "+d.Status, d.Reason, rec.Next, false)
	n.emit(rec)
}

// emit writes rec as the next line of notify.jsonl and queues it for the
// notify command. A line it cannot write is reported, not retried.
func (n *Notifier) emit(rec *Record) {
	rec.Schema, rec.Seq, rec.TS = Schema, n.seq+1, utc(n.now())
	line, err := json.Marshal(rec)
	if err != nil {
		n.warn("line %d: %v", rec.Seq, err)
		return
	}
	line = append(line, '\n')
	// After a torn tail the line starts on a line of its own in the file;
	// the notify command gets the line alone, never the padding.
	out := line
	if n.pad {
		out = append([]byte{'\n'}, line...)
	}
	f, err := os.OpenFile(n.cfg.NotifyPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err == nil {
		_, err = f.Write(out)
		if err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		n.warn("write %s: %v", n.cfg.NotifyPath, err)
		return
	}
	n.pad, n.seq = false, rec.Seq
	if n.cfg.NotifyCmd == "" {
		return
	}
	n.deliverMu.Lock()
	defer n.deliverMu.Unlock()
	n.queue = append(n.queue, delivery{rec.Headline, rec.Body, line})
	// One drain at a time, so deliveries are serial and in order; Finish
	// waits for the drain that is running, which empties the queue.
	if !n.delivering {
		n.delivering = true
		n.deliverWG.Add(1)
		go n.deliverQueue()
	}
}

func (n *Notifier) newRecord(kind string, eventSeq int64) *Record {
	return &Record{Kind: kind, Run: n.cfg.Run, Project: n.cfg.Project, StateDir: n.cfg.StateDir, SpecDir: n.cfg.SpecDir, EventSeq: eventSeq}
}
