package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/events"
	"github.com/MaxwellIsaacs/gosplan/internal/reconcile"
)

// ---------- the fixture ----------

// clock is a clock the test sets: no test sleeps for a policy default.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// syncBuf is a goroutine-safe stderr.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// lines returns the complete lines of s, without their newline.
func lines(s *syncBuf) []string {
	var out []string
	for _, l := range strings.Split(s.String(), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// fx is one run's directory with an event log and (once notified) a
// notification record. The notifier's look interval is an hour: unless a
// test starts the follower itself, a look happens only when the test calls
// look.
type fx struct {
	t     *testing.T
	dir   string
	cfg   Config
	clock *clock
	seq   int64 // the seq of the last event line written
	std   *syncBuf
	n     *Notifier
	// rows maps an event row id to the transition time the store reports.
	rows map[int64]time.Time
}

var keys = []string{"schema", "seq", "ts", "kind", "run", "project", "state_dir", "spec_dir", "task", "status", "reason",
	"question", "park_kind", "deadline", "event_seq", "next", "headline", "body"}

func newFx(t *testing.T, edit ...func(*Config)) *fx {
	t.Helper()
	dir := t.TempDir()
	c := &clock{t: time.Date(2026, 3, 7, 1, 2, 3, 500000000, time.UTC)}
	std := &syncBuf{}
	cfg := Config{
		Run: "20260307-010203-abcd", Project: "/home/o/proj", StateDir: "/home/o/state dir", SpecDir: "/home/o/spec's",
		IntegrationBr: "gosplan/20260307-010203-abcd/integration",
		EventsPath:    filepath.Join(dir, "events.jsonl"),
		NotifyPath:    filepath.Join(dir, "notify.jsonl"),
		Night:         reconcile.NightConfig{AnswerWaitRule: "run"},
		NotifyAfter:   10 * time.Minute,
		NotifyTimeout: time.Minute,
		LookEvery:     time.Hour,
		Now:           c.Now,
		Stderr:        std,
	}
	for _, e := range edit {
		e(&cfg)
	}
	return &fx{t: t, dir: dir, cfg: cfg, clock: c, std: std}
}

// start starts the follower on the fixture (notifier n and finish).
func (f *fx) start() {
	f.t.Helper()
	f.n = newNotifier(context.Background(), f.cfg)
	f.n.firstRead()
	go f.n.follow()
}

// open starts the notifier as Start does, before any later event is
// written (so that a park already in the log is a dead process's). Its
// follower looks only after an hour: the test looks itself, with look.
func (f *fx) open() {
	f.t.Helper()
	f.n = newNotifier(context.Background(), f.cfg)
	f.n.firstRead()
	go f.n.follow()
}

// look is one look by the fixture's own notifier.
func (f *fx) look() {
	f.t.Helper()
	if f.n == nil {
		f.open()
	}
	f.n.look()
}

// finish ends the fixture's notifier; it is called once, like Run does.
func (f *fx) finish() {
	f.t.Helper()
	if f.n == nil {
		f.open()
	}
	f.n.Finish()
}

func (f *fx) event(typ events.Type, task string, data any) events.Event {
	f.t.Helper()
	f.seq++
	raw, err := json.Marshal(data)
	if err != nil {
		f.t.Fatal(err)
	}
	return events.Event{V: 1, Seq: f.seq, TS: f.clock.Now(), Run: f.cfg.Run, Task: task, Type: typ, Data: raw}
}

// write appends events as lines of events.jsonl, as the store flushes them.
func (f *fx) write(evs ...events.Event) {
	f.t.Helper()
	var b bytes.Buffer
	for _, ev := range evs {
		line, err := json.Marshal(ev)
		if err != nil {
			f.t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		f.t.Fatal(err)
	}
	fh, err := os.OpenFile(f.cfg.EventsPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := fh.Write(b.Bytes()); err != nil {
		f.t.Fatal(err)
	}
	fh.Close()
}

// state appends a task_state event; eid is the store row the line names
// (0: none). f.rows says when that row says the transition happened.
func (f *fx) state(task string, d events.TaskStateData, eid int64) events.Event {
	f.t.Helper()
	ev := f.event(events.TaskState, task, d)
	if eid != 0 {
		ev.Data = append(ev.Data[:len(ev.Data)-1], []byte(`,"eid":`+jsonInt(eid)+`}`)...)
	}
	f.write(ev)
	return ev
}

func jsonInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func (f *fx) park(task, kind, state, reason, until string) events.Event {
	f.t.Helper()
	ev := f.event(events.Park, task, events.ParkData{Kind: kind, State: state, Reason: reason, Until: until})
	f.write(ev)
	return ev
}

func (f *fx) finished(status, reason string) events.Event {
	f.t.Helper()
	ev := f.event(events.RunFinished, "", events.RunFinishedData{Status: status, Reason: reason})
	f.write(ev)
	return ev
}

// raw appends bytes to events.jsonl exactly as given (a torn tail).
func (f *fx) raw(b string) {
	f.t.Helper()
	fh, err := os.OpenFile(f.cfg.EventsPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := fh.WriteString(b); err != nil {
		f.t.Fatal(err)
	}
	fh.Close()
}

// rawLines returns the complete lines of notify.jsonl.
func (f *fx) rawLines() []string {
	f.t.Helper()
	b, err := os.ReadFile(f.cfg.NotifyPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		f.t.Fatal(err)
	}
	s := string(b)
	if !strings.HasSuffix(s, "\n") {
		f.t.Fatalf("notify.jsonl does not end in a newline: %q", s)
	}
	var out []string
	for _, l := range strings.Split(strings.TrimSuffix(s, "\n"), "\n") {
		out = append(out, l)
	}
	return out
}

// notes returns notify.jsonl as records and as raw lines.
func (f *fx) notes() ([]Record, []string) {
	f.t.Helper()
	raw := f.rawLines()
	var out []Record
	for _, l := range raw {
		var r Record
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			f.t.Fatalf("notify.jsonl line is not a record: %v: %s", err, l)
		}
		out = append(out, r)
	}
	return out, raw
}

// kinds lists the kinds of notify.jsonl.
func (f *fx) kinds() []string {
	f.t.Helper()
	rs, _ := f.notes()
	var out []string
	for _, r := range rs {
		out = append(out, r.Kind)
	}
	return out
}

// one wants exactly one notification and returns it and its line.
func (f *fx) one() (Record, string) {
	f.t.Helper()
	rs, raw := f.notes()
	if len(rs) != 1 {
		f.t.Fatalf("notify.jsonl has %d notification(s) %q, want exactly 1", len(rs), f.kinds())
	}
	return rs[0], raw[0]
}

// wantNone wants no notification and the stderr lines given (none by
// default).
func (f *fx) wantNone(stderr ...string) {
	f.t.Helper()
	if k := f.kinds(); len(k) != 0 {
		f.t.Fatalf("notify.jsonl has %q, want no notification", k)
	}
	f.wantStderr(stderr...)
}

func (f *fx) wantStderr(want ...string) {
	f.t.Helper()
	got := lines(f.std)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		f.t.Fatalf("stderr:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func eq(t *testing.T, what string, got, want any) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

func eqList(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// checkEveryField checks what every notification holds: the schema, the
// keys in their order and on the line, and the run's identity.
func checkEveryField(t *testing.T, f *fx, raw string, r Record, seq int64, kind string) {
	t.Helper()
	if !strings.HasSuffix(raw, "}") || strings.Contains(raw, "\n") {
		t.Fatalf("a notification must be one line: %q", raw)
	}
	prev := -1
	for _, k := range keys {
		i := strings.Index(raw, `"`+k+`":`)
		if i <= prev {
			t.Fatalf("key %q is missing or out of order in %s", k, raw)
		}
		prev = i
	}
	eq(t, "schema", r.Schema, Schema)
	eq(t, "seq", r.Seq, seq)
	eq(t, "kind", r.Kind, kind)
	eq(t, "run", r.Run, f.cfg.Run)
	eq(t, "project", r.Project, f.cfg.Project)
	eq(t, "state_dir", r.StateDir, f.cfg.StateDir)
	eq(t, "spec_dir", r.SpecDir, f.cfg.SpecDir)
	ts, err := time.Parse(time.RFC3339Nano, r.TS)
	if err != nil || ts.Location() != time.UTC || !ts.Equal(f.clock.Now()) {
		t.Errorf("ts = %q (parsed %v), want the time the line was written (%s) in UTC", r.TS, ts, f.clock.Now())
	}
	if h := r.Headline; h == "" || strings.Contains(h, "\n") || len(h) > headlineMax {
		t.Errorf("headline %q must be one non-empty line of at most %d bytes", h, headlineMax)
	}
}

func unblock(f *fx, task string) []string {
	return []string{"gosplan", "unblock", "--project", f.cfg.Project, "--state-dir", f.cfg.StateDir, "--run", f.cfg.Run, "--task", task, "--answer"}
}

func statusArgv(f *fx) []string {
	return []string{"gosplan", "status", "--state-dir", f.cfg.StateDir, "--run", f.cfg.Run}
}

// rowsOf gives the notifier the store's answers for the events-table rows
// the lines name.
func rowsOf(times map[int64]time.Time) func(*Config) {
	return func(c *Config) {
		c.EventTime = func(ctx context.Context, eid int64) (time.Time, error) {
			if t, ok := times[eid]; ok {
				return t, nil
			}
			return time.Time{}, errors.New("sql: no rows in result set")
		}
	}
}

func withNight(n reconcile.NightConfig) func(*Config) {
	return func(c *Config) { c.Night = n }
}

func noEdit(*Config) {}

func with(after time.Duration) func(*Config) {
	return func(c *Config) { c.NotifyAfter = after }
}
