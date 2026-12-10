package notify

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/MaxwellIsaacs/gosplan/internal/events"
	"github.com/MaxwellIsaacs/gosplan/internal/reconcile"
)

// TestNotifyTaskBlocked: a task_state event to blocked is notified once,
// with every field. The question is the blocked reason without a leading
// "GOSPLAN_BLOCKED: "; the deadline is the transition time plus the
// answer wait, which the task's sidecar, the block's kind or the run-wide
// value sets, and "" when the wait is 0.
func TestNotifyTaskBlocked(t *testing.T) {
	rowTime := time.Date(2026, 3, 7, 1, 0, 0, 123456789, time.UTC)
	blocked := func(reason string) events.TaskStateData {
		return events.TaskStateData{From: "running", To: "blocked", Reason: reason}
	}
	const question = "GOSPLAN_BLOCKED: which port?"

	t.Run("every field, no answer wait", func(t *testing.T) {
		f := newFx(t, func(c *Config) {
			c.EventTime = func(context.Context, int64) (time.Time, error) {
				t.Error("the transition time was read although the answer wait is 0: nothing was needed")
				return time.Time{}, nil
			}
		})
		// The line is appended long after the transition happened.
		f.clock.add(90 * time.Second)
		f.state("1.a", blocked(question), 7)
		f.finish()
		r, raw := f.one()
		checkEveryField(t, f, raw, r, 1, KindTaskBlocked)
		eq(t, "task", r.Task, "1.a")
		eq(t, "status", r.Status, "blocked")
		eq(t, "reason", r.Reason, question)
		eq(t, "question", r.Question, "which port?")
		eq(t, "park_kind", r.ParkKind, "")
		eq(t, "deadline", r.Deadline, "")
		eq(t, "event_seq", r.EventSeq, int64(1))
		eqList(t, "next", r.Next, unblock(f, "1.a"))
		eq(t, "headline", r.Headline, "gosplan "+f.cfg.Run+": task 1.a blocked: which port?")
		eq(t, "body", r.Body, strings.Join([]string{
			"run " + f.cfg.Run + " of " + f.cfg.Project,
			"task 1.a is blocked; the run does not wait for an answer",
			question,
			"gosplan unblock --project /home/o/proj --state-dir '/home/o/state dir' --run " + f.cfg.Run + " --task 1.a --answer" + answerPlace,
		}, "\n"))
		fi, err := os.Stat(f.cfg.NotifyPath)
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("notify.jsonl: mode %v (%v), want 0600", fi.Mode().Perm(), err)
		}
		f.wantStderr()
	})

	t.Run("a reason without the marker is the question unchanged", func(t *testing.T) {
		f := newFx(t, rowsOf(map[int64]time.Time{3: rowTime}))
		f.state("2.b", blocked("merge_gate: tests/red at merge"), 3)
		f.finish()
		r, _ := f.one()
		eq(t, "reason", r.Reason, "merge_gate: tests/red at merge")
		eq(t, "question", r.Question, "merge_gate: tests/red at merge")
		eq(t, "headline", r.Headline, "gosplan "+f.cfg.Run+": task 2.b blocked: merge_gate: tests/red at merge")
		// A marker in the middle of the reason is text, not a prefix.
		f2 := newFx(t)
		f2.state("2.b", blocked("see GOSPLAN_BLOCKED: below"), 0)
		f2.finish()
		r2, _ := f2.one()
		eq(t, "question", r2.Question, "see GOSPLAN_BLOCKED: below")
	})

	// The deadline is the events-table row's time (the transition), not the
	// time the line was appended, plus the wait; whichever rule gave it.
	for _, c := range []struct {
		name  string
		night reconcile.NightConfig
		want  time.Duration
	}{
		{"the task's sidecar", reconcile.NightConfig{AnswerWait: time.Hour, AnswerWaitRule: "run", AnswerWaitTask: map[string]time.Duration{"1.a": 90 * time.Second}}, 90 * time.Second},
		{"the block's kind", reconcile.NightConfig{AnswerWait: time.Hour, AnswerWaitRule: "run", AnswerWaitKind: map[string]time.Duration{"question": 7 * time.Second}}, 7 * time.Second},
		{"the run-wide value", reconcile.NightConfig{AnswerWait: 3 * time.Second, AnswerWaitRule: "default"}, 3 * time.Second},
	} {
		t.Run("deadline from "+c.name, func(t *testing.T) {
			f := newFx(t, withNight(c.night), rowsOf(map[int64]time.Time{7: rowTime}))
			f.clock.add(90 * time.Second) // the line's ts is 90 s after the transition
			ev := f.state("1.a", blocked(question), 7)
			f.finish()
			r, raw := f.one()
			checkEveryField(t, f, raw, r, 1, KindTaskBlocked)
			want := rowTime.Add(c.want).UTC().Format(time.RFC3339Nano)
			eq(t, "deadline", r.Deadline, want)
			eq(t, "event_seq", r.EventSeq, ev.Seq)
			eq(t, "body", r.Body, strings.Join([]string{
				"run " + f.cfg.Run + " of " + f.cfg.Project,
				"task 1.a is blocked; the run waits for an answer until " + want,
				question,
				"gosplan unblock --project /home/o/proj --state-dir '/home/o/state dir' --run " + f.cfg.Run + " --task 1.a --answer" + answerPlace,
			}, "\n"))
			f.wantStderr()
		})
	}

	t.Run("the line's time when the row cannot be read", func(t *testing.T) {
		f := newFx(t, withNight(reconcile.NightConfig{AnswerWait: 3 * time.Second}), rowsOf(map[int64]time.Time{}))
		ev := f.state("1.a", blocked(question), 9)
		f.finish()
		r, _ := f.one()
		eq(t, "deadline", r.Deadline, ev.TS.Add(3*time.Second).UTC().Format(time.RFC3339Nano))
		f.wantStderr("gosplan run: notify: event 1: sql: no rows in result set; the deadline counts from the line's time")
	})
	t.Run("a line that names no events row", func(t *testing.T) {
		f := newFx(t, withNight(reconcile.NightConfig{AnswerWait: 3 * time.Second}))
		ev := f.state("1.a", blocked(question), 0)
		f.finish()
		r, _ := f.one()
		eq(t, "deadline", r.Deadline, ev.TS.Add(3*time.Second).UTC().Format(time.RFC3339Nano))
		f.wantStderr("gosplan run: notify: event 1: the line names no events row; the deadline counts from the line's time")
	})
}

// TestNotifySilentEvents: nothing is written for a retry, a failed attempt,
// a pass, a task that failed, an abandoned task, a park of kind answer
// (open for longer than --notify-after) or an aborted run.
func TestNotifySilentEvents(t *testing.T) {
	f := newFx(t, with(0))
	f.state("1.a", events.TaskStateData{From: "running", To: "pending", Reason: "retry: exit status 1"}, 11)
	f.state("1.a", events.TaskStateData{From: "running", To: "pending", Reason: "attempt 2: no commit"}, 12)
	f.state("1.a", events.TaskStateData{From: "verifying", To: "passed"}, 13)
	f.state("1.b", events.TaskStateData{From: "verifying", To: "failed", Reason: "3 attempts"}, 14)
	f.state("2.a", events.TaskStateData{From: "pending", To: "abandoned", Reason: "1.b did not pass"}, 15)
	f.park("1.b", "answer", events.ParkBegin, "blocked: needs a decision", "")
	f.finished("aborted", "")
	f.wantNone()

	// The answer park stays open for far longer than --notify-after (0).
	for range 5 {
		f.clock.add(time.Hour)
		f.look()
		f.wantNone()
	}
	// The notifier is live: the one event that is told writes its own reason, and nothing of the silent ones.
	told := f.state("3.a", events.TaskStateData{From: "running", To: "blocked", Reason: "GOSPLAN_BLOCKED: which cache?"}, 16)
	f.finish()
	r, raw := f.one()
	checkEveryField(t, f, raw, r, 1, KindTaskBlocked)
	eq(t, "reason", r.Reason, "GOSPLAN_BLOCKED: which cache?")
	eq(t, "question", r.Question, "which cache?")
	eq(t, "event_seq", r.EventSeq, told.Seq)
	for _, silent := range []string{"retry", "no commit", "3 attempts", "did not pass", "needs a decision", "aborted"} {
		if strings.Contains(raw, silent) {
			t.Errorf("the notification carries the text of a silent event: %q", silent)
		}
	}
}

// TestNotifyRunFinished: a complete run is told with the git log of its
// work; a halted run with the command that goes on and its reason verbatim;
// an aborted run is not told.
func TestNotifyRunFinished(t *testing.T) {
	t.Run("complete", func(t *testing.T) {
		f := newFx(t, func(c *Config) {
			c.BaseSHA = func(context.Context) (string, error) { return "0123456789abcdef0123456789abcdef01234567", nil }
		})
		f.clock.add(time.Hour)
		f.finished("complete", "")
		f.finish()
		r, raw := f.one()
		checkEveryField(t, f, raw, r, 1, KindRunFinished)
		eq(t, "task", r.Task, "")
		eq(t, "status", r.Status, "complete")
		eq(t, "reason", r.Reason, "")
		eq(t, "deadline", r.Deadline, "")
		eq(t, "event_seq", r.EventSeq, int64(1))
		eqList(t, "next", r.Next, []string{"git", "-C", "/home/o/proj", "log", "--stat", "0123456789abcdef0123456789abcdef01234567..gosplan/20260307-010203-abcd/integration"})
		eq(t, "headline", r.Headline, "gosplan "+f.cfg.Run+": complete")
		eq(t, "body", r.Body, "run "+f.cfg.Run+" of /home/o/proj\nthe run is complete\ngit -C /home/o/proj log --stat 0123456789abcdef0123456789abcdef01234567..gosplan/20260307-010203-abcd/integration")
		f.wantStderr()
	})
	t.Run("complete with a reason", func(t *testing.T) {
		f := newFx(t)
		f.finished("complete", "3 of 3 tasks passed")
		f.finish()
		r, _ := f.one()
		eq(t, "reason", r.Reason, "3 of 3 tasks passed")
		eq(t, "headline", r.Headline, "gosplan "+f.cfg.Run+": complete: 3 of 3 tasks passed")
		eq(t, "body", r.Body, "run "+f.cfg.Run+" of /home/o/proj\nthe run is complete\n3 of 3 tasks passed\n"+shellArgv(statusArgv(f)))
	})
	t.Run("halted", func(t *testing.T) {
		const reason = "not passed: 1.a (blocked), 1.b (failed)\n\ttip gate red: tests/x\n"
		f := newFx(t)
		f.finished("halted", reason)
		f.finish()
		r, raw := f.one()
		checkEveryField(t, f, raw, r, 1, KindRunFinished)
		eq(t, "status", r.Status, "halted")
		eq(t, "reason", r.Reason, reason)
		eq(t, "question", r.Question, "")
		eqList(t, "next", r.Next, []string{"gosplan", "run", "--spec", "/home/o/spec's", "--project", "/home/o/proj", "--state-dir", "/home/o/state dir", "--continue", f.cfg.Run})
		eq(t, "headline", r.Headline, "gosplan "+f.cfg.Run+": halted: not passed: 1.a (blocked), 1.b (failed)")
		// The reason's every line, trailing newlines trimmed.
		eq(t, "body", r.Body, strings.Join([]string{
			"run " + f.cfg.Run + " of /home/o/proj", "the run is halted", strings.TrimRight(reason, "\n"),
			"gosplan run --spec '/home/o/spec'\\''s' --project /home/o/proj --state-dir '/home/o/state dir' --continue " + f.cfg.Run,
		}, "\n"))
	})
	t.Run("aborted", func(t *testing.T) {
		f := newFx(t)
		f.finished("aborted", "SIGINT")
		f.wantNone()
		f.clock.add(time.Hour)
		f.look()
		f.finish()
		f.wantNone()
	})
	t.Run("a complete run whose base cannot be read", func(t *testing.T) {
		f := newFx(t, func(c *Config) {
			c.BaseSHA = func(context.Context) (string, error) {
				return "", errors.New("state: run 20260307-010203-abcd: sql: no rows in result set")
			}
		})
		f.finished("complete", "")
		f.finish()
		r, _ := f.one()
		eqList(t, "next", r.Next, statusArgv(f))
		f.wantStderr("gosplan run: notify: state: run 20260307-010203-abcd: sql: no rows in result set")
	})
}

const runID = "20260307-010203-abcd"

// longestPrefix is text's longest prefix of at most 120 bytes that ends on
// a UTF-8 boundary, built rune by rune.
func longestPrefix(text string) string {
	var b strings.Builder
	for _, r := range text {
		if b.Len()+len(string(r)) > headlineMax {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// TestNotifyHeadline: the headline is one line of at most 120 bytes, valid
// UTF-8, cut without splitting a multi-byte character, for long multi-line
// reasons of every kind of notification.
func TestNotifyHeadline(t *testing.T) {
	long := strings.Repeat("é€漢字x", 40) // multi-byte characters, and cut in the middle of one
	for _, c := range []struct {
		name         string
		edit         func(*Config)
		write        func(f *fx, reason string)
		prefix, task string
	}{
		{"task_blocked", noEdit, func(f *fx, reason string) {
			f.state("1.a", events.TaskStateData{To: "blocked", Reason: "GOSPLAN_BLOCKED: " + reason}, 0)
		}, "gosplan " + runID + ": task 1.a blocked: ", "1.a"},
		{"parked, a task's", noEdit, func(f *fx, reason string) { f.park("1.a", "memory", events.ParkBegin, reason, "") }, "gosplan " + runID + ": parked (memory, 1.a): ", "1.a"},
		{"parked, the run's", noEdit, func(f *fx, reason string) { f.park("", "disk", events.ParkBegin, reason, "") }, "gosplan " + runID + ": parked (disk): ", ""},
		{"halted", noEdit, func(f *fx, reason string) { f.finished("halted", reason) }, "gosplan " + runID + ": halted: ", ""},
	} {
		t.Run(c.name+" with a long multi-line reason", func(t *testing.T) {
			f := newFx(t, with(0), c.edit)
			f.open() // a park is told only by the process that began it
			c.write(f, long+"\nand a second line "+long)
			f.look()
			f.finish()
			r, raw := f.one()
			checkEveryField(t, f, raw, r, 1, r.Kind)
			want := longestPrefix(c.prefix + long)
			eq(t, "headline", r.Headline, want)
			// want is the longest prefix within the bound that ends on a rune.
			if len(r.Headline) > headlineMax || !utf8.ValidString(r.Headline) {
				t.Errorf("headline is %d bytes (valid UTF-8 %v): want the longest prefix within %d bytes that ends on a rune", len(r.Headline), utf8.ValidString(r.Headline), headlineMax)
			}
			if !strings.HasPrefix(r.Body, "run ") || !strings.Contains(r.Body, "\nand a second line ") {
				t.Errorf("the reason in the body is not verbatim and whole: %q", r.Body)
			}
		})
	}
	// The cut lands wherever the bound falls: slide a multi-byte character
	// across it and compare with a rune-by-rune reference.
	text := "gosplan " + runID + ": complete: "
	for _, pad := range []string{"", "é", "é€", "é€漢"} {
		long := pad + strings.Repeat("漢", 200)
		whole := text + long
		if got, want := headline(whole+"\nmore"), longestPrefix(whole); got != want || !utf8.ValidString(got) || len(got) > headlineMax {
			t.Errorf("headline(%q...) = %q (%d bytes), want %q", whole, got, len(got), want)
		}
	}
	eq(t, "cut at the first newline", headline("one\ntwo\nthree"), "one")
	eq(t, "short text unchanged", headline("gosplan r: complete"), "gosplan r: complete")
}
