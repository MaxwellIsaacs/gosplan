package events

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixedClock(t *testing.T) func() time.Time {
	base := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	n := 0
	return func() time.Time { n++; return base.Add(time.Duration(n) * time.Second) }
}

func openTemp(t *testing.T) (*Log, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "events.jsonl")
	l, err := Open(path, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	l.now = fixedClock(t)
	t.Cleanup(func() { l.Close() })
	return l, path
}

func state(t *testing.T, l *Log, task, from, to string) {
	t.Helper()
	if _, err := l.Append(task, TaskState, TaskStateData{From: from, To: to}); err != nil {
		t.Fatal(err)
	}
}

func TestAppendReadRoundTrip(t *testing.T) {
	l, path := openTemp(t)
	state(t, l, "1.a", "", "running")
	state(t, l, "1.a", "running", "passed")
	if _, err := l.Append("1.a", Gate, GateData{Name: "committed_work", Status: GatePass}); err != nil {
		t.Fatal(err)
	}
	evs, err := ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 3 {
		t.Fatalf("want 3 events, got %d", len(evs))
	}
	for i, ev := range evs {
		if ev.Seq != int64(i+1) || ev.V != SchemaVersion || ev.Run != "run-1" {
			t.Errorf("event %d envelope wrong: %+v", i, ev)
		}
	}
}

func TestReopenContinuesSeq(t *testing.T) {
	l, path := openTemp(t)
	state(t, l, "1.a", "", "running")
	l.Close()
	l2, err := Open(path, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	ev, err := l2.Append("1.a", TaskState, TaskStateData{From: "running", To: "passed"})
	if err != nil {
		t.Fatal(err)
	}
	if ev.Seq != 2 {
		t.Fatalf("seq after reopen = %d, want 2", ev.Seq)
	}
}

func TestOpenRefusesBrokenSeq(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	bad := `{"v":1,"seq":1,"ts":"2026-10-26T12:00:00Z","run":"r","type":"run_started","data":{}}
{"v":1,"seq":3,"ts":"2026-10-26T12:00:01Z","run":"r","type":"run_started","data":{}}
`
	if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, "r"); !errors.Is(err, ErrSeqGap) {
		t.Fatalf("want ErrSeqGap, got %v", err)
	}
}

func TestRejectsUnknownType(t *testing.T) {
	l, _ := openTemp(t)
	if _, err := l.Append("", Type("bogus"), struct{}{}); err == nil {
		t.Fatal("expected error for unknown type")
	}
}

func TestValidateRejectsBrokenChain(t *testing.T) {
	l, path := openTemp(t)
	state(t, l, "1.a", "", "running")
	state(t, l, "1.a", "pending", "passed") // from does not match prior "running"
	_, err := ReadFile(path)
	if err == nil || !strings.Contains(err.Error(), "prior state was") {
		t.Fatalf("want chain error, got %v", err)
	}
}

func TestValidateRejectsFirstStateWithFrom(t *testing.T) {
	l, path := openTemp(t)
	state(t, l, "1.a", "running", "passed")
	if _, err := ReadFile(path); err == nil {
		t.Fatal("expected error: first state must have empty from")
	}
}

func TestReplayMatchesAndDiffs(t *testing.T) {
	l, path := openTemp(t)
	state(t, l, "1.a", "", "running")
	state(t, l, "1.a", "running", "passed")
	state(t, l, "1.b", "", "failed")
	evs, err := ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := TaskStatuses(evs)
	if err != nil {
		t.Fatal(err)
	}
	recorded := map[string]string{"1.a": "passed", "1.b": "failed"}
	if d := Diff(got, recorded); d != "" {
		t.Fatalf("unexpected diff: %s", d)
	}
	recorded["1.b"] = "passed"
	if d := Diff(got, recorded); !strings.Contains(d, "1.b") {
		t.Fatalf("want diff naming 1.b, got %q", d)
	}
	recorded["1.b"] = "failed"
	recorded["9.z"] = "passed"
	if d := Diff(got, recorded); !strings.Contains(d, "9.z") {
		t.Fatalf("want diff naming 9.z, got %q", d)
	}
}

func TestValidateRejectsPassWithFailedGates(t *testing.T) {
	l, path := openTemp(t)
	if _, err := l.Append("1.a", Verdict, VerdictData{Result: "pass", FailedGates: []string{"scope"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(path); err == nil || !strings.Contains(err.Error(), "failed gates") {
		t.Fatalf("want pass-with-failed-gates error, got %v", err)
	}
}
