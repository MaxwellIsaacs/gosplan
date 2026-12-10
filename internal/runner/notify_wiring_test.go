package runner

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// notifyRecord is what the wiring test reads of a gosplan.notify/v1 line.
type notifyRecord struct {
	Schema   string   `json:"schema"`
	Seq      int64    `json:"seq"`
	Kind     string   `json:"kind"`
	Run      string   `json:"run"`
	Project  string   `json:"project"`
	StateDir string   `json:"state_dir"`
	SpecDir  string   `json:"spec_dir"`
	Task     string   `json:"task"`
	Status   string   `json:"status"`
	Reason   string   `json:"reason"`
	Question string   `json:"question"`
	Deadline string   `json:"deadline"`
	EventSeq int64    `json:"event_seq"`
	Next     []string `json:"next"`
}

func notifyRecords(t *testing.T, path string) []notifyRecord {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []notifyRecord
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		var r notifyRecord
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatalf("notify.jsonl line is not one object: %v: %s", err, l)
		}
		out = append(out, r)
	}
	return out
}

// notifyWait reports whether cond holds within d (looked at every 20 ms).
func notifyWait(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return cond()
}

// TestNotifyWiring: startNotifier with the run's real Options and store
// writes <run dir>/notify.jsonl with opt's absolute paths and the answer
// wait of the task's sidecar; finish on a run with no events writes nothing
// and returns; finish after the run's context was cancelled still writes
// the run_finished line that is still in the store.
func TestNotifyWiring(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	sp := budgetTestSpec(t, map[string]string{"1.a": "answer_wait = \"90m\"\n"})
	project := filepath.Join(dir, "my proj")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	opt, err := (Options{SpecDir: sp.Dir, Project: project, StateDir: dir}).withDefaults()
	if err != nil {
		t.Fatal(err)
	}
	var stderr lockedBuf
	opt.Stderr = &stderr
	opt.spec = sp // Run loads the spec before the notifier starts
	store, err := state.Open(filepath.Join(dir, "gosplan.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	const run = "20260307-010203-abcd"
	runDir := filepath.Join(dir, "runs", run)
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	notifyPath := filepath.Join(runDir, "notify.jsonl")
	logPath := filepath.Join(runDir, "events.jsonl")
	if err := store.ImportRun(ctx, run, project, "0123456789abcdef0123456789abcdef01234567", sp); err != nil {
		t.Fatal(err)
	}
	// A run with no events: nothing is written, and finish returns.
	finish := startNotifier(ctx, opt, store, run, runDir)
	finish()
	if rs := notifyRecords(t, notifyPath); len(rs) != 0 {
		t.Fatalf("a run with no events wrote %d notification(s)", len(rs))
	}
	if _, err := os.Stat(notifyPath); err == nil {
		t.Errorf("notify.jsonl was created with no notification to write")
	}

	// 1.a blocks: the line carries opt's absolute paths and the sidecar's
	// answer wait, counted from the transition the store recorded.
	moved := time.Date(2026, 3, 7, 1, 2, 3, 123456789, time.UTC)
	if err := store.Immediate(ctx, func(tx *sql.Tx) error {
		return state.Transition(tx, moved, run, "1.a", core.StatusPending, core.StatusBlocked, "GOSPLAN_BLOCKED: which port?")
	}); err != nil {
		t.Fatal(err)
	}
	// As the reconciler does after a step: the event line is appended to the log.
	if _, err := store.FlushEvents(ctx, run, logPath); err != nil {
		t.Fatal(err)
	}
	finish = startNotifier(ctx, opt, store, run, runDir)
	deadline := moved.Add(90 * time.Minute).UTC().Format(time.RFC3339Nano)
	if !notifyWait(8*time.Second, func() bool { return len(notifyRecords(t, notifyPath)) == 1 }) {
		t.Fatalf("the follower did not tell 1.a's block within 8s (it looks every 2s): %d line(s)", len(notifyRecords(t, notifyPath)))
	}
	finish()
	rs := notifyRecords(t, notifyPath)
	if len(rs) != 1 {
		t.Fatalf("notify.jsonl has %d line(s), want the task_blocked of 1.a", len(rs))
	}
	r := rs[0]
	if r.Kind != "task_blocked" || r.Task != "1.a" || r.Status != "blocked" || r.Question != "which port?" || r.Reason != "GOSPLAN_BLOCKED: which port?" {
		t.Errorf("task_blocked: %s %s %s question %q reason %q", r.Kind, r.Task, r.Status, r.Question, r.Reason)
	}
	for what, got := range map[string]string{"project": r.Project, "state_dir": r.StateDir, "spec_dir": r.SpecDir, "run": r.Run} {
		want := map[string]string{"project": opt.Project, "state_dir": opt.StateDir, "spec_dir": opt.SpecDir, "run": run}[what]
		if got != want {
			t.Errorf("%s = %q, want opt's %q", what, got, want)
		}
	}
	if r.Deadline != deadline {
		t.Errorf("deadline %q, want the transition time plus the sidecar's answer wait: %q", r.Deadline, deadline)
	}
	wantNext := []string{"gosplan", "unblock", "--project", opt.Project, "--state-dir", opt.StateDir, "--run", run, "--task", "1.a", "--answer"}
	if strings.Join(r.Next, " ") != strings.Join(wantNext, " ") {
		t.Errorf("next = %q, want %q", r.Next, wantNext)
	}
	if stderr.String() != "" {
		t.Errorf("stderr %q, want none", stderr.String())
	}

	// The run halts and its orchestrator is cancelled before it can flush the
	// last events (the run_finished line is still in the store's outbox):
	// finish flushes and writes it.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	ended := moved.Add(time.Minute)
	if err := store.Immediate(ctx, func(tx *sql.Tx) error {
		return state.FinishRun(tx, ended, run, core.RunHalted, "not passed: 1.a (blocked)")
	}); err != nil {
		t.Fatal(err)
	}
	finish = startNotifier(cancelled, opt, store, run, runDir)
	finish()
	rs = notifyRecords(t, notifyPath)
	if len(rs) != 2 || rs[1].Kind != "run_finished" || rs[1].Status != "halted" || rs[1].Reason != "not passed: 1.a (blocked)" || rs[1].Seq != 2 {
		t.Fatalf("after a cancelled context notify.jsonl has %+v, want the task_blocked then run_finished (halted, its reason verbatim, seq 2)", rs)
	}
	wantNext = []string{"gosplan", "run", "--spec", opt.SpecDir, "--project", opt.Project, "--state-dir", opt.StateDir, "--continue", run}
	if strings.Join(rs[1].Next, " ") != strings.Join(wantNext, " ") {
		t.Errorf("next = %q, want %q", rs[1].Next, wantNext)
	}
	if stderr.String() != "" {
		t.Errorf("stderr %q, want none", stderr.String())
	}
}
