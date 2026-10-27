// Package events is the append-only audit log for a nightrunner run.
//
// The on-disk format is specified in
// ~/specs/nightrunner-go/m1/00-event-schema.md. Each line is one JSON
// Event. The log is the source of truth; state.json is derived from it.
package events

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// SchemaVersion is the only version this package reads or writes.
const SchemaVersion = 1

// Type names an event kind. Payload shapes are in data.go.
type Type string

const (
	RunStarted    Type = "run_started"
	TaskState     Type = "task_state"
	Launch        Type = "launch"
	AttemptResult Type = "attempt_result"
	Gate          Type = "gate"
	Verdict       Type = "verdict"
	Blocker       Type = "blocker"
	RunFinished   Type = "run_finished"
)

var knownTypes = map[Type]bool{
	RunStarted: true, TaskState: true, Launch: true, AttemptResult: true,
	Gate: true, Verdict: true, Blocker: true, RunFinished: true,
}

// Event is one line of events.jsonl.
type Event struct {
	V    int             `json:"v"`
	Seq  int64           `json:"seq"`
	TS   time.Time       `json:"ts"`
	Run  string          `json:"run"`
	Task string          `json:"task,omitempty"`
	Type Type            `json:"type"`
	Data json.RawMessage `json:"data"`
}

// ErrSeqGap is returned when a file's seq numbers are not 1..n in order.
var ErrSeqGap = errors.New("events: non-monotonic seq")

// Log appends events to one file. It is not safe for concurrent writers;
// the orchestrator owns the single Log for a run.
type Log struct {
	f   *os.File
	seq int64
	run string
	now func() time.Time
}

// Open opens (or creates) the log at path for appending. It scans the
// existing file to recover the next seq, and refuses a file whose seq
// numbers are already broken.
func Open(path, run string) (*Log, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	evs, err := readAll(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	if err := validateSeq(evs); err != nil {
		f.Close()
		return nil, err
	}
	var last int64
	if n := len(evs); n > 0 {
		last = evs[n-1].Seq
	}
	return &Log{f: f, seq: last, run: run, now: time.Now}, nil
}

// Close closes the underlying file.
func (l *Log) Close() error { return l.f.Close() }

// Append writes one event and fsyncs it before returning, so a crash
// after Append returns cannot lose the event.
func (l *Log) Append(task string, t Type, data any) (Event, error) {
	if !knownTypes[t] {
		return Event{}, fmt.Errorf("events: unknown type %q", t)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return Event{}, err
	}
	ev := Event{
		V: SchemaVersion, Seq: l.seq + 1, TS: l.now().UTC(),
		Run: l.run, Task: task, Type: t, Data: raw,
	}
	line, err := json.Marshal(ev)
	if err != nil {
		return Event{}, err
	}
	line = append(line, '\n')
	if _, err := l.f.Write(line); err != nil {
		return Event{}, err
	}
	if err := l.f.Sync(); err != nil {
		return Event{}, err
	}
	l.seq = ev.Seq
	return ev, nil
}

// ReadFile returns every event in path, validated.
func ReadFile(path string) ([]Event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	evs, err := readAll(f)
	if err != nil {
		return nil, err
	}
	if err := Validate(evs); err != nil {
		return nil, err
	}
	return evs, nil
}

func readAll(r io.Reader) ([]Event, error) {
	var out []Event
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	line := 0
	for sc.Scan() {
		line++
		if len(sc.Bytes()) == 0 {
			continue
		}
		var ev Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			return nil, fmt.Errorf("events: line %d: %w", line, err)
		}
		out = append(out, ev)
	}
	return out, sc.Err()
}

// Validate checks the envelope and the rules in the schema's Validation
// section: known version and types, monotonic seq, that each task's
// task_state chain is continuous, and that a passing verdict lists no
// failed gates.
func Validate(evs []Event) error {
	if err := validateSeq(evs); err != nil {
		return err
	}
	last := map[string]string{}
	for _, ev := range evs {
		if ev.V != SchemaVersion {
			return fmt.Errorf("events: seq %d: unsupported version %d", ev.Seq, ev.V)
		}
		if !knownTypes[ev.Type] {
			return fmt.Errorf("events: seq %d: unknown type %q", ev.Seq, ev.Type)
		}
		if ev.Type == Verdict {
			var d VerdictData
			if err := json.Unmarshal(ev.Data, &d); err != nil {
				return fmt.Errorf("events: seq %d: verdict data: %w", ev.Seq, err)
			}
			if d.Result == "pass" && len(d.FailedGates) > 0 {
				return fmt.Errorf("events: seq %d: verdict pass with failed gates %v", ev.Seq, d.FailedGates)
			}
			continue
		}
		if ev.Type != TaskState {
			continue
		}
		var d TaskStateData
		if err := json.Unmarshal(ev.Data, &d); err != nil {
			return fmt.Errorf("events: seq %d: task_state data: %w", ev.Seq, err)
		}
		prev, seen := last[ev.Task]
		if !seen && d.From != "" {
			return fmt.Errorf("events: seq %d: task %s first state must have empty from", ev.Seq, ev.Task)
		}
		if seen && d.From != prev {
			return fmt.Errorf("events: seq %d: task %s from=%q but prior state was %q", ev.Seq, ev.Task, d.From, prev)
		}
		last[ev.Task] = d.To
	}
	return nil
}

func validateSeq(evs []Event) error {
	for i, ev := range evs {
		if ev.Seq != int64(i+1) {
			return fmt.Errorf("%w: position %d has seq %d", ErrSeqGap, i+1, ev.Seq)
		}
	}
	return nil
}
