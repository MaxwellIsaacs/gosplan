package notify

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/events"
)

// eventually reports whether cond held within 10 s.
func eventually(cond func() bool) bool {
	for range 1000 {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}

// TestNotifyParkedAfter: a park begin with no end is told once it has been
// open for --notify-after, never before and never twice, however many
// looks follow; with the park's kind, reason and until and the status
// command.
func TestNotifyParkedAfter(t *testing.T) {
	const reason = "MemAvailable 812 MiB is under the 1 GiB reserve: waiting for a verify to end"
	const until = "2026-03-07T02:00:00.5Z"
	for _, c := range []struct {
		name        string
		task, until string
		who, inBody string
	}{
		{"a task's park", "1.a", until, "(memory, 1.a)", ", until " + until},
		{"the run's park", "", "", "(memory)", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFx(t, with(time.Minute))
			f.open()
			begun := f.clock.Now()
			begin := f.park(c.task, "memory", events.ParkBegin, reason, c.until)
			// Just before --notify-after: nothing.
			f.clock.add(time.Minute - time.Nanosecond)
			f.look()
			f.wantNone()
			// At --notify-after: one line.
			f.clock.add(time.Nanosecond)
			f.look()
			r, raw := f.one()
			checkEveryField(t, f, raw, r, 1, KindParked)
			eq(t, "task", r.Task, c.task)
			eq(t, "status", r.Status, "parked")
			eq(t, "reason", r.Reason, reason)
			eq(t, "question", r.Question, "")
			eq(t, "park_kind", r.ParkKind, "memory")
			eq(t, "deadline", r.Deadline, c.until)
			eq(t, "event_seq", r.EventSeq, begin.Seq)
			eqList(t, "next", r.Next, statusArgv(f))
			// The reason is cut at 120 bytes, on a whole character.
			eq(t, "headline", r.Headline, headline("gosplan "+runID+": parked "+c.who+": "+reason))
			eq(t, "body", r.Body, strings.Join([]string{
				"run " + runID + " of /home/o/proj",
				"parked since " + utc(begun) + ": memory" + c.inBody,
				reason,
				"gosplan status --state-dir '/home/o/state dir' --run " + runID,
			}, "\n"))
			// Many more looks, the park still open: still one line.
			for range 8 {
				f.clock.add(time.Minute)
				f.look()
			}
			r2, raw2 := f.one()
			eq(t, "seq", r2.Seq, int64(1))
			eq(t, "line", raw2[0], raw[0])
			f.wantStderr()
		})
	}
}

// TestNotifyParkedFollowed: the follower itself looks at the log and the
// park clock: a park that outlasts --notify-after is told without the test
// looking for it.
func TestNotifyParkedFollowed(t *testing.T) {
	f := newFx(t, func(c *Config) {
		c.LookEvery = 5 * time.Millisecond
		c.NotifyAfter = 0
	})
	f.start()
	begin := f.park("", "disk", events.ParkBegin, "free space under the soft floor", "")
	if !eventually(func() bool { return len(f.kinds()) == 1 }) {
		f.t.Fatalf("the follower did not tell the open park within 10s: notify.jsonl has %q", f.kinds())
	}
	r, _ := f.one()
	eq(t, "event_seq", r.EventSeq, begin.Seq)
	f.finish()
	eq(t, "lines", len(f.kinds()), 1)
}

// TestNotifyParkEndsSooner: a park that ends before --notify-after is
// never told, and only an end of the same kind and task closes it.
func TestNotifyParkEndsSooner(t *testing.T) {
	t.Run("begin then end", func(t *testing.T) {
		f := newFx(t, with(time.Minute))
		f.open()
		f.park("1.a", "memory", events.ParkBegin, "memory", "")
		f.clock.add(30 * time.Second)
		f.park("1.a", "memory", events.ParkEnd, "memory", "")
		for range 3 {
			f.clock.add(time.Hour)
			f.look()
		}
		// A park that does last is told meanwhile, with its own reason: the short one is what is skipped.
		long := f.park("", "usage_limit", events.ParkBegin, "the usage window is exhausted", "")
		f.clock.add(time.Minute)
		f.look()
		r, _ := f.one()
		eq(t, "kind", r.Kind, KindParked)
		eq(t, "reason", r.Reason, "the usage window is exhausted")
		eq(t, "event_seq", r.EventSeq, long.Seq)
		f.finish()
		f.one()
	})
	for _, c := range []struct {
		name, kind, task string
	}{
		{"another kind", "disk", "1.a"},
		{"another task", "memory", "1.b"},
	} {
		t.Run("an end of "+c.name+" does not close it", func(t *testing.T) {
			f := newFx(t, with(time.Minute))
			f.open()
			begin := f.park("1.a", "memory", events.ParkBegin, "memory", "")
			f.park(c.task, c.kind, events.ParkEnd, "another park", "")
			f.clock.add(time.Minute)
			f.look()
			r, _ := f.one()
			eq(t, "kind", r.Kind, KindParked)
			eq(t, "event_seq", r.EventSeq, begin.Seq)
			eq(t, "park_kind", r.ParkKind, "memory")
			eq(t, "task", r.Task, "1.a")
		})
	}
}

// TestNotifyParkRestart: a park begin already in the log when the run's
// process started is never told (it belongs to a process that is gone); a
// second begin of the same kind and task, with no end between, restarts
// the clock and is the park that is told; a run_finished closes every open
// park and finish never writes a parked line.
func TestNotifyParkRestart(t *testing.T) {
	t.Run("a begin present at start is never told", func(t *testing.T) {
		f := newFx(t, with(time.Minute))
		// The orchestrator that wrote this park crashed: its begin is in the log.
		f.park("", "credential", events.ParkBegin, "no worker credential", "")
		f.clock.add(48 * time.Hour)
		f.open() // the new orchestrator process
		for range 3 {
			f.clock.add(time.Hour)
			f.look()
		}
		f.finish()
		f.wantNone()
	})
	t.Run("a new begin is told, as any park the process opens later", func(t *testing.T) {
		f := newFx(t, with(time.Minute))
		f.park("", "credential", events.ParkBegin, "no worker credential", "")
		f.open()
		f.clock.add(time.Hour)
		fresh := f.park("", "credential", events.ParkBegin, "no worker credential", "")
		f.clock.add(time.Minute)
		f.look()
		r, _ := f.one()
		eq(t, "event_seq", r.EventSeq, fresh.Seq)
	})
	t.Run("a second begin restarts the clock", func(t *testing.T) {
		f := newFx(t, with(time.Minute))
		f.open()
		first := f.park("1.a", "disk", events.ParkBegin, "first", "")
		f.clock.add(50 * time.Second)
		f.look()
		f.wantNone()
		f.clock.add(5 * time.Second)
		second := f.park("1.a", "disk", events.ParkBegin, "second", "")
		// Five seconds after the second begin: not yet.
		f.look()
		f.wantNone()
		// The first begin would be 110 s old here; the second is 55 s old:
		// the clock restarted at the second, so still nothing.
		f.clock.add(55 * time.Second)
		f.look()
		f.wantNone()
		f.clock.add(5 * time.Second)
		f.look()
		r, raw := f.one()
		checkEveryField(t, f, raw, r, 1, KindParked)
		eq(t, "event_seq", r.EventSeq, second.Seq)
		eq(t, "reason", r.Reason, "second")
		eq(t, "event_seq of the first begin, never told", first.Seq, second.Seq-1)
	})
	t.Run("run_finished closes an open park", func(t *testing.T) {
		f := newFx(t, with(time.Minute))
		f.open()
		f.park("", "verifier", events.ParkBegin, "could not verify", "")
		f.clock.add(time.Minute)
		finished := f.finished("halted", "max_park: parked too long")
		f.look()
		eqList(t, "kinds", f.kinds(), []string{KindRunFinished})
		rs, _ := f.notes()
		eq(t, "event_seq", rs[0].EventSeq, finished.Seq)
		for range 3 {
			f.clock.add(time.Hour)
			f.look()
			f.finish()
		}
		eqList(t, "kinds", f.kinds(), []string{KindRunFinished})
	})
	t.Run("finish never writes a parked line", func(t *testing.T) {
		f := newFx(t, with(0))
		f.open()
		f.park("", "usage_limit", events.ParkBegin, "usage limit", "")
		f.clock.add(time.Hour)
		f.n.Finish() // the park was open for an hour, and the run has no end event
		f.wantNone()
	})
}

// TestNotifyExactlyOnce: a chain of three notifiers on the same files. The
// second starts with events logged after the first stopped, some of them
// already notified and one still owed; the third with nothing new. No
// (kind, event_seq) is told twice and seq runs 1..n with no gap.
type noted struct {
	kind string
	seq  int64
}

func told(f *fx) []noted {
	rs, _ := f.notes()
	var out []noted
	for _, r := range rs {
		out = append(out, noted{r.Kind, r.EventSeq})
	}
	return out
}

func TestNotifyExactlyOnce(t *testing.T) {
	const blocked = "GOSPLAN_BLOCKED: which database?"
	state := func(task string) events.TaskStateData {
		return events.TaskStateData{From: "running", To: "blocked", Reason: blocked}
	}
	f := newFx(t, with(0), func(c *Config) { c.LookEvery = 5 * time.Millisecond })
	blk := func(task string) int64 { return f.state(task, state(task), 0).Seq }

	// 1. Follow the log, then stop.
	f.start()
	a, b := blk("1.a"), blk("1.b")
	if !eventually(func() bool { return len(told(f)) == 2 }) {
		t.Fatalf("the follower did not tell the two blocks within 10s: %v", told(f))
	}
	f.finish()
	eqList(t, "kinds", f.kinds(), []string{KindTaskBlocked, KindTaskBlocked})

	// 2. Start again on the same files: events logged after the first
	// notifier stopped. 1.c's block was logged before this start and is
	// still owed: the first notifier never read it. 2.a's was logged and
	// told during the second notifier's life.
	f.state("1.c", state("1.c"), 0)
	f.start()
	if !eventually(func() bool { return len(told(f)) == 3 }) {
		t.Fatalf("the second notifier did not tell the block owed from before: %v", told(f))
	}
	d := blk("2.a")
	if !eventually(func() bool { return len(told(f)) == 4 }) {
		t.Fatalf("the second notifier's follower did not tell the new block: %v", told(f))
	}
	// An event appended after the last look and before finish: still owed
	// to the same notifier.
	halted := f.finished("halted", "not passed: 1.a (blocked)")
	f.finish()
	want := []noted{{KindTaskBlocked, a}, {KindTaskBlocked, b}, {KindTaskBlocked, a + 2}, {KindTaskBlocked, d}, {KindRunFinished, halted.Seq}}
	eqList(t, "kinds", f.kinds(), []string{KindTaskBlocked, KindTaskBlocked, KindTaskBlocked, KindTaskBlocked, KindRunFinished})
	if got := told(f); !sameNoted(got, want) {
		t.Fatalf("notified %v, want %v", got, want)
	}

	// 3. Start a third time with nothing new: no line is added.
	before := f.rawLines()
	f.start()
	f.clock.add(time.Hour)
	f.finish()
	rs, raw := f.notes()
	if len(raw) != len(before) || len(rs) != len(want) {
		t.Fatalf("the third notifier changed notify.jsonl: %d lines, want %d", len(raw), len(before))
	}
	for i, r := range rs {
		eq(t, "seq", r.Seq, int64(i+1))
		eq(t, "line", raw[i], before[i])
	}
	f.wantStderr()
}

func sameNoted(a, b []noted) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestNotifyTornTail: a last line without its newline is not consumed;
// once completed it is read once.
func TestNotifyTornTail(t *testing.T) {
	f := newFx(t, with(0))
	f.open()
	// A whole line, then one the writer has only half appended.
	first := f.state("1.a", events.TaskStateData{To: "blocked", Reason: "GOSPLAN_BLOCKED: one"}, 0)
	second := f.event(events.TaskState, "1.b", events.TaskStateData{To: "blocked", Reason: "GOSPLAN_BLOCKED: two"})
	line, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	// The writer has appended all but the last few bytes; no newline yet.
	cut := len(line) - 8
	f.raw(string(line[:cut]))
	f.look()
	f.clock.add(time.Hour)
	f.look()
	eqList(t, "kinds", f.kinds(), []string{KindTaskBlocked})
	rs, _ := f.notes()
	eq(t, "event_seq", rs[0].EventSeq, first.Seq)

	// The writer finishes the line.
	f.raw(string(line[cut:]) + "\n")
	f.look()
	eqList(t, "kinds", f.kinds(), []string{KindTaskBlocked, KindTaskBlocked})
	rs, raw := f.notes()
	eq(t, "event_seq", rs[1].EventSeq, second.Seq)
	// Read once, not twice.
	for range 5 {
		f.clock.add(time.Minute)
		f.look()
	}
	f.finish()
	rs, raw2 := f.notes()
	eqList(t, "lines", raw2, raw)
	f.wantStderr()
}

// TestNotifyLogLines: a line that does not decode is skipped with one stderr
// line naming it; a line of another run is skipped silently; the events
// around them are told. The log is followed past what was consumed: a
// missing file is an empty log.
func TestNotifyLogLines(t *testing.T) {
	f := newFx(t, with(0))
	// No events.jsonl yet: an empty log.
	f.look()
	f.wantNone()
	f.clock.add(time.Hour)

	good := f.state("1.a", events.TaskStateData{To: "blocked", Reason: "GOSPLAN_BLOCKED: good"}, 0)
	f.raw("{\"v\":1,\"broken\n") // line 2: not JSON
	f.raw("\n   \n")             // line 3: blank
	other := f.event(events.TaskState, "1.z", events.TaskStateData{To: "blocked", Reason: "GOSPLAN_BLOCKED: other run"})
	other.Run = "20260101-000000-0000"
	if b, err := json.Marshal(other); err == nil {
		f.raw(string(b) + "\n") // line 4: another run's
	} else {
		t.Fatal(err)
	}
	f.raw(`{"v":1,"seq":9,"ts":"2026-03-07T01:02:03.5Z","run":"` + runID + `","task":"1.y","type":"task_state","data":"not an object"}` + "\n") // line 5
	f.raw(`{"v":1,"seq":10,"ts":"2026-03-07T01:02:03.5Z","run":"` + runID + `","type":"weather","data":{}}` + "\n")                             // line 6: a type that is nobody's
	last := f.state("1.c", events.TaskStateData{To: "blocked", Reason: "GOSPLAN_BLOCKED: last"}, 0)
	f.finish()
	rs, _ := f.notes()
	if len(rs) != 2 || rs[0].EventSeq != good.Seq || rs[1].EventSeq != last.Seq || rs[1].Reason != "GOSPLAN_BLOCKED: last" {
		t.Fatalf("notifications %v, want the blocks of 1.a and 1.c", told(f))
	}
	got := lines(f.std)
	// Lines: 1 the good block, 2 not JSON, 3 blank, 4 blank, 5 another run's, 6 a task_state whose data is not an object, 7 a type that is nobody's.
	if len(got) != 2 || !strings.HasPrefix(got[0], "gosplan run: notify: events.jsonl line 2: unexpected end of JSON input") ||
		!strings.HasPrefix(got[1], "gosplan run: notify: events.jsonl line 6: json: cannot unmarshal string into Go value of type events.TaskStateData") {
		t.Fatalf("stderr %q, want one line for line 2 and one for line 6", got)
	}
}

// TestNotifyRecordResumed: a notifier that starts on a run whose
// notify.jsonl already holds lines continues their seq and repeats none.
func TestNotifyRecordResumed(t *testing.T) {
	f := newFx(t, with(0), func(c *Config) { c.LookEvery = 5 * time.Millisecond })
	first := f.state("1.a", events.TaskStateData{To: "blocked", Reason: "GOSPLAN_BLOCKED: one"}, 0)
	f.finish()
	f.one()
	// A second run of the same files: the seq continues, the told event is not repeated.
	second := f.state("1.b", events.TaskStateData{To: "blocked", Reason: "GOSPLAN_BLOCKED: two"}, 0)
	f.start()
	if !eventually(func() bool { return len(f.kinds()) == 2 }) {
		t.Fatalf("the block logged after the first notifier was not told: %v", told(f))
	}
	f.finish()
	rs, _ := f.notes()
	eq(t, "seq", rs[1].Seq, int64(2))
	eq(t, "event_seq", rs[0].EventSeq, first.Seq)
	eq(t, "event_seq of the second", rs[1].EventSeq, second.Seq)
}

// TestNotifyStartFinish: Start on a run that has no events yet starts
// nothing it does not stop; finish is safe to call when no event was ever
// read, and again.
func TestNotifyStartFinish(t *testing.T) {
	f := newFx(t, with(0), func(c *Config) { c.LookEvery = 5 * time.Millisecond })
	finish := Start(context.Background(), f.cfg)
	// An event logged and told while the notifier runs.
	blk := f.state("1.a", events.TaskStateData{To: "blocked", Reason: "GOSPLAN_BLOCKED: which port?"}, 0)
	if !eventually(func() bool { return len(f.kinds()) == 1 }) {
		t.Fatalf("the notifier did not tell the block within 10s: %v", told(f))
	}
	finish()
	finish()
	rs, _ := f.notes()
	if len(rs) != 1 || rs[0].EventSeq != blk.Seq {
		t.Fatalf("notifications %v, want the one block", told(f))
	}
	f.wantStderr()

	// No event was ever read: nothing is written, and the file is not created.
	g := newFx(t, with(0))
	done := make(chan struct{})
	go func() {
		fin := Start(context.Background(), g.cfg)
		fin()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("finish did not return within 20s on a run with no events")
	}
	g.wantNone()
}
