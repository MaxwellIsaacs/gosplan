package reconcile

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/budget"
	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/events"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

func blockStep(q string) step {
	return step{lines: []string{`{"type":"system","subtype":"init"}`, resultLine("GOSPLAN_BLOCKED: " + q)}}
}

type evRow struct {
	ID         int64
	Task, Data string
	TS         time.Time
}

func eventRows(t *testing.T, h *harness, typ, task string) []evRow {
	t.Helper()
	rows, err := h.store.DB().Query(`SELECT id, task_id, data_json, ts FROM events WHERE run_id = ? AND type = ? AND (? = '' OR task_id = ?) ORDER BY id`, testRun, typ, task, task)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []evRow
	for rows.Next() {
		var e evRow
		var ts string
		if err := rows.Scan(&e.ID, &e.Task, &e.Data, &ts); err != nil {
			t.Fatal(err)
		}
		if e.TS, err = time.Parse(time.RFC3339Nano, ts); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func answerParks(t *testing.T, h *harness, task, st string) []events.ParkData {
	t.Helper()
	var out []events.ParkData
	for _, e := range eventRows(t, h, "park", task) {
		var d events.ParkData
		if err := json.Unmarshal([]byte(e.Data), &d); err != nil {
			t.Fatal(err)
		}
		if d.Kind == events.ParkAnswer && d.State == st {
			out = append(out, d)
		}
	}
	return out
}

func blockedEvents(t *testing.T, h *harness, task string) []evRow {
	var out []evRow
	for _, e := range eventRows(t, h, "task_state", task) {
		var d events.TaskStateData
		if json.Unmarshal([]byte(e.Data), &d) == nil && d.To == core.StatusBlocked {
			out = append(out, e)
		}
	}
	return out
}

// putInbox writes an answer file into inbox/new as `gosplan unblock` does.
func putInbox(t *testing.T, h *harness, id string, a map[string]any) []byte {
	t.Helper()
	dir := filepath.Join(h.cfg.RunDir, "inbox", "new")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.MarshalIndent(a, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, id+".json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return b
}

func ansFile(id, task, text string) map[string]any {
	return map[string]any{"id": id, "task": task, "run": testRun, "answer": text, "time": time.Now().UTC(), "forced": false}
}

// answerWhenBlocked delivers the texts in order, each once the task has
// blocked one more time than before. It runs beside h.runOutcome.
func answerWhenBlocked(t *testing.T, h *harness, task string, texts ...string) {
	go func() {
		for i, text := range texts {
			dl := time.Now().Add(30 * time.Second)
			for {
				var n int
				_ = h.store.DB().QueryRow(`SELECT count(*) FROM events WHERE run_id = ? AND task_id = ? AND type = 'task_state' AND data_json LIKE '%"to":"blocked"%'`, testRun, task).Scan(&n)
				var st string
				_ = h.store.DB().QueryRow(`SELECT status FROM tasks WHERE run_id = ? AND id = ?`, testRun, task).Scan(&st)
				if n > i && st == core.StatusBlocked {
					break
				}
				if time.Now().After(dl) {
					t.Errorf("%s never blocked for the %dth time", task, i+1)
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			putInbox(t, h, fmt.Sprintf("20261210T00000%d.000000000Z-%s-0000000%d", i, task, i), ansFile(fmt.Sprintf("20261210T00000%d.000000000Z-%s-0000000%d", i, task, i), task, text))
		}
	}()
}

// withAnswerPrompts makes the harness build prompts the way the runner does:
// from answers/<task>.json when there is one.
func withAnswerPrompts(h *harness) {
	h.cfg.BuildPrompt = func(t state.TaskRow, attempt int, lastFailure string) (string, error) {
		b, err := os.ReadFile(filepath.Join(h.cfg.RunDir, "answers", t.ID+".json"))
		var a inboxAnswer
		if err == nil {
			_ = json.Unmarshal(b, &a)
		}
		return PromptWithAnswer(t, attempt, lastFailure, a.BlockedReason, a.Answer)
	}
}

func launchPrompt(h *harness, task string, attempt int) string {
	ls, _ := h.l.snapshot()
	for _, l := range ls {
		if l.task == task && l.attempt == attempt {
			return l.req.Argv[2]
		}
	}
	return ""
}

func nightWait(d time.Duration) NightConfig {
	return NightConfig{AnswerWait: d, AnswerWaitRule: "run"}
}

// A wait of 0 (and the zero NightConfig) ends the run at once, with no park.
func TestAnswerWaitZeroEndsAtOnce(t *testing.T) {
	for name, n := range map[string]NightConfig{"zero": {}, "flag 0": nightWait(0)} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, task("1.a", 1), task("2.a", 2, "1.a"))
			h.cfg.Night = n
			h.l.script = func(string, int) step { return blockStep("which port?") }
			start := time.Now()
			o := h.runOutcome()
			if o.Status != core.RunHalted || !strings.HasPrefix(o.Reason, "not passed: 1.a (blocked), 2.a (abandoned)") {
				t.Fatalf("outcome %+v", o)
			}
			if time.Since(start) > 4*time.Second {
				t.Errorf("run took %s, want it to end at once", time.Since(start))
			}
			if p := eventRows(t, h, "park", ""); len(p) != 0 {
				t.Errorf("park events with no wait: %+v", p)
			}
		})
	}
}

// The wait holds the run open, once-parked, with the rule and the deadline
// = the block event's time + the wait; then the run ends as before.
func TestAnswerWaitParksThenEnds(t *testing.T) {
	cases := []struct {
		name string
		n    NightConfig
		rule string
	}{
		{"run", nightWait(2500 * time.Millisecond), "run"},
		{"task", NightConfig{AnswerWait: time.Hour, AnswerWaitRule: "run", AnswerWaitTask: map[string]time.Duration{"1.a": 2500 * time.Millisecond}}, "task"},
		{"kind", NightConfig{AnswerWait: time.Hour, AnswerWaitRule: "run", AnswerWaitKind: map[string]time.Duration{"question": 2500 * time.Millisecond}}, "kind:question"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, task("1.a", 1), task("2.a", 2, "1.a"))
			h.cfg.Night = c.n
			h.cfg.ProgressTimeout = 300 * time.Millisecond // the wait is not no_progress
			h.l.script = func(string, int) step { return blockStep("which port?") }
			o := h.runOutcome()
			if o.Status != core.RunHalted || !strings.HasPrefix(o.Reason, "not passed: 1.a (blocked), 2.a (abandoned)") {
				t.Fatalf("outcome %+v", o)
			}
			blk := blockedEvents(t, h, "1.a")
			if len(blk) != 1 {
				t.Fatalf("blocked events %d", len(blk))
			}
			b, e := answerParks(t, h, "1.a", "begin"), answerParks(t, h, "1.a", "end")
			if len(b) != 1 || len(e) != 1 {
				t.Fatalf("park begin/end %d/%d over several polls, want 1/1", len(b), len(e))
			}
			if b[0].Rule != c.rule || b[0].Reason != "GOSPLAN_BLOCKED: which port?" {
				t.Errorf("begin %+v, want rule %q and the first line of the blocked reason", b[0], c.rule)
			}
			until, err := time.Parse(time.RFC3339Nano, b[0].Until)
			if want := blk[0].TS.Add(2500 * time.Millisecond); err != nil || !until.Equal(want) {
				t.Errorf("until %q, want the block event's time + 2.5s = %s", b[0].Until, want.Format(time.RFC3339Nano))
			}
			if e[0].Reason != "deadline passed" {
				t.Errorf("end reason %q", e[0].Reason)
			}
			fin := eventRows(t, h, "run_finished", "")
			if len(fin) != 1 || fin[0].TS.Before(until) {
				t.Errorf("run_finished %+v, want it at or after the deadline %s", fin, until)
			}
			ab := eventRows(t, h, "task_state", "2.a")
			if last := ab[len(ab)-1]; !strings.Contains(last.Data, `"abandoned"`) || last.TS.Before(until) {
				t.Errorf("2.a's last event %s at %s: it stays pending until the deadline", last.Data, last.TS)
			}
		})
	}
}

// A failed task never waits.
func TestAnswerWaitFailedDoesNotWait(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	h.cfg.MaxAttempts = 1
	h.cfg.Night = nightWait(time.Hour)
	h.l.script = func(string, int) step { return step{lines: []string{`{"type":"system","subtype":"init"}`}, code: 3} }
	start := time.Now()
	o := h.runOutcome()
	if o.Status != core.RunHalted || !strings.HasPrefix(o.Reason, "not passed: 1.a (failed)") || time.Since(start) > 5*time.Second {
		t.Fatalf("outcome %+v after %s", o, time.Since(start))
	}
	if p := eventRows(t, h, "park", ""); len(p) != 0 {
		t.Errorf("park events for a failed task: %+v", p)
	}
}

// Two blocked tasks end the run at the later deadline, and the one whose
// deadline passed can still be answered meanwhile.
func TestAnswerWaitTwoBlockedLaterDeadlineAnswerable(t *testing.T) {
	h := newHarness(t, task("1.a", 1), task("1.b", 1))
	h.cfg.Night = NightConfig{AnswerWait: time.Hour, AnswerWaitRule: "run",
		AnswerWaitTask: map[string]time.Duration{"1.a": 700 * time.Millisecond, "1.b": 6 * time.Second}}
	h.l.script = func(id string, n int) step {
		if id == "1.a" && n >= 2 {
			return okStep
		}
		return blockStep("q " + id)
	}
	// 1.a's park ends at its deadline (the poll after 0.7s); answer it then.
	go func() {
		for i := 0; i < 600; i++ {
			if len(answerParks(t, h, "1.a", "end")) == 1 {
				putInbox(t, h, "20261210T000000.000000000Z-1.a-00000001", ansFile("20261210T000000.000000000Z-1.a-00000001", "1.a", "use 8080"))
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	o := h.runOutcome()
	if o.Status != core.RunHalted || o.Reason != "not passed: 1.b (blocked)" {
		t.Fatalf("outcome %+v", o)
	}
	if h.task("1.a").Status != core.StatusPassed {
		t.Errorf("1.a = %s, want passed: answered after its own deadline passed", h.task("1.a").Status)
	}
	blk := blockedEvents(t, h, "1.b")
	fin := eventRows(t, h, "run_finished", "")
	if len(fin) != 1 || fin[0].TS.Before(blk[0].TS.Add(6*time.Second)) {
		t.Errorf("run_finished at %v, want at or after 1.b's deadline", fin)
	}
}

// A budget halt is not delayed by the wait.
func TestAnswerWaitBudgetHaltNotDelayed(t *testing.T) {
	h := newHarness(t, task("1.a", 1), task("2.a", 2, "1.a"))
	h.cfg.Night = nightWait(time.Hour)
	h.l.script = func(string, int) step { return blockStep("which port?") }
	fb := &fakeBudget{}
	fb.tick = func(time.Time) budget.Halt {
		if len(fb.reservesCopy()) > 0 {
			return budget.Halt{Kind: "drain", Reason: "cap:usd_estimate"}
		}
		return budget.Halt{}
	}
	h.cfg.Budget = fb
	start := time.Now()
	o := h.runOutcome()
	if o.Status != core.RunHalted || !strings.HasPrefix(o.Reason, "cap:usd_estimate: parked") || time.Since(start) > 8*time.Second {
		t.Fatalf("outcome %+v after %s", o, time.Since(start))
	}
}

// An answer is applied once and in full: the transition's reason, the
// resets, the event's id and sha256, the park's end, the prompt, the files.
func TestAnswerApply(t *testing.T) {
	h := newHarness(t, task("1.a", 1), task("2.a", 2, "1.a"))
	h.cfg.Night = nightWait(time.Hour)
	withAnswerPrompts(h)
	h.l.script = func(id string, n int) step {
		if id == "1.a" && n == 1 {
			return blockStep("which port?")
		}
		return okStep
	}
	const id = "20261210T000000.000000000Z-1.a-0000abcd"
	var raw []byte
	go func() {
		for i := 0; i < 600; i++ {
			if len(answerParks(t, h, "1.a", "begin")) == 1 {
				a := ansFile(id, "1.a", "use 8080")
				a["forced"] = true
				raw = putInbox(t, h, id, a)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("outcome %+v", o)
	}
	var back []evRow
	for _, e := range eventRows(t, h, "task_state", "1.a") {
		if strings.Contains(e.Data, `"from":"blocked"`) {
			back = append(back, e)
		}
	}
	if len(back) != 1 || !strings.Contains(back[0].Data, `"to":"pending"`) || !strings.Contains(back[0].Data, `"reason":"answered: `+id+`"`) {
		t.Fatalf("blocked -> pending events %+v", back)
	}
	ans := eventRows(t, h, "answer", "1.a")
	sum := sha256.Sum256(raw)
	var d events.AnswerData
	if len(ans) != 1 || json.Unmarshal([]byte(ans[0].Data), &d) != nil || d.ID != id || d.SHA256 != hex.EncodeToString(sum[:]) || !d.Forced {
		t.Fatalf("answer events %+v, want id %s, sha256 %x, forced", ans, id, sum)
	}
	if e := answerParks(t, h, "1.a", "end"); len(e) != 1 || e[0].Reason != "answered: "+id {
		t.Errorf("park end %+v, want one with reason answered: %s", e, id)
	}
	if p := launchPrompt(h, "1.a", 2); !strings.Contains(p, "use 8080") || !strings.Contains(p, "GOSPLAN_BLOCKED: which port?") {
		t.Errorf("attempt 2's prompt lacks the answer and the blocked reason:\n%s", p)
	}
	if _, err := os.Stat(filepath.Join(h.cfg.RunDir, "inbox", "cur", id+".json")); err != nil {
		t.Errorf("file not in cur: %v", err)
	}
	if ents, _ := os.ReadDir(filepath.Join(h.cfg.RunDir, "inbox", "new")); len(ents) != 0 {
		t.Errorf("inbox/new holds %v", ents)
	}
	b, err := os.ReadFile(filepath.Join(h.cfg.RunDir, "answers", "1.a.json"))
	var af inboxAnswer
	if err != nil || json.Unmarshal(b, &af) != nil || af.ID != id || af.BlockedReason != "GOSPLAN_BLOCKED: which port?" || af.Answer != "use 8080" {
		t.Errorf("answers/1.a.json %s (%v)", b, err)
	}
	if tr := h.task("1.a"); tr.Status != core.StatusPassed || tr.BlockedReason != "" {
		t.Errorf("1.a = %s %q", tr.Status, tr.BlockedReason)
	}
}

// block, answer, block, answer, pass with MaxAttempts 2: each answer resets
// the attempts, and the last prompt has the second answer.
func TestAnswerChain(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	h.cfg.MaxAttempts = 2
	h.cfg.Night = nightWait(time.Hour)
	withAnswerPrompts(h)
	h.l.script = func(id string, n int) step {
		if n <= 2 {
			return blockStep(fmt.Sprintf("q%d", n))
		}
		return okStep
	}
	answerWhenBlocked(t, h, "1.a", "first answer", "second answer")
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("outcome %+v", o)
	}
	if n := len(eventRows(t, h, "answer", "1.a")); n != 2 {
		t.Errorf("%d answer events, want 2", n)
	}
	if p := launchPrompt(h, "1.a", 3); !strings.Contains(p, "second answer") || strings.Contains(p, "first answer") {
		t.Errorf("attempt 3's prompt:\n%s", p)
	}
	if n := len(h.attempts("1.a")); n != 3 {
		t.Errorf("%d attempts, want 3", n)
	}
}

// Every rejection lands in rejected/ with its reason and moves no task;
// files are taken in name order.
func TestAnswerRejections(t *testing.T) {
	h := newHarness(t, task("1.a", 1), task("2.a", 2, "1.a"))
	h.cfg.Night = nightWait(time.Hour)
	h.l.script = func(string, int) step { return okStep }
	good := func(id, task string) map[string]any { return ansFile(id, task, "x") }
	bad := map[string]map[string]any{"wrongrun": good("wrongrun", "1.a"), "unknowntask": good("unknowntask", "9.z"),
		"idmismatch": good("other", "1.a"), "empty": ansFile("empty", "1.a", "  "), "pending": good("pending", "2.a")}
	bad["wrongrun"]["run"] = "other-run"
	for id, a := range bad {
		putInbox(t, h, id, a)
	}
	dir := filepath.Join(h.cfg.RunDir, "inbox", "new")
	if err := os.WriteFile(filepath.Join(dir, "notjson.json"), []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("outcome %+v", o)
	}
	want := map[string]string{"wrongrun": "is not this run", "unknowntask": "not a task of this run", "idmismatch": "is not the file name",
		"empty": "empty", "pending": "not blocked", "notjson": "not a JSON answer"}
	for id, frag := range want {
		r, err := os.ReadFile(filepath.Join(h.cfg.RunDir, "inbox", "rejected", id+".reason"))
		if err != nil || !strings.Contains(string(r), frag) {
			t.Errorf("%s.reason = %q (%v), want it to say %q", id, r, err, frag)
		}
		if _, err := os.Stat(filepath.Join(h.cfg.RunDir, "inbox", "rejected", id+".json")); err != nil {
			t.Errorf("%s.json not in rejected/: %v", id, err)
		}
	}
	if n := len(eventRows(t, h, "answer", "")); n != 0 {
		t.Errorf("%d answer events for rejected files", n)
	}
	for _, e := range eventRows(t, h, "task_state", "") {
		if strings.Contains(e.Data, "answered:") {
			t.Errorf("a rejected answer moved a task: %s", e.Data)
		}
	}
}

// Name order: of two answers for one blocked task the first applies, the
// second finds the task no longer blocked and is rejected.
func TestAnswerNameOrder(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	h.cfg.Night = nightWait(time.Hour)
	h.l.script = func(id string, n int) step {
		if n == 1 {
			return blockStep("q")
		}
		return step{lines: []string{`{"type":"system","subtype":"init"}`}, hang: true, heartbeat: 20 * time.Millisecond}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	go func() {
		for len(blockedEvents(t, h, "1.a")) == 0 {
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(300 * time.Millisecond)
		// Both land before one poll: write them back to back.
		putInbox(t, h, "20261210T000001.000000000Z-1.a-bbbbbbbb", ansFile("20261210T000001.000000000Z-1.a-bbbbbbbb", "1.a", "second"))
		putInbox(t, h, "20261210T000000.000000000Z-1.a-aaaaaaaa", ansFile("20261210T000000.000000000Z-1.a-aaaaaaaa", "1.a", "first"))
		for len(eventRows(t, h, "answer", "1.a")) == 0 {
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(2500 * time.Millisecond)
		cancel()
	}()
	r, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = r.Run(ctx)
	ans := eventRows(t, h, "answer", "1.a")
	if len(ans) != 1 || !strings.Contains(ans[0].Data, "aaaaaaaa") {
		t.Fatalf("answer events %+v, want only the first by name", ans)
	}
	if _, err := os.Stat(filepath.Join(h.cfg.RunDir, "inbox", "rejected", "20261210T000001.000000000Z-1.a-bbbbbbbb.reason")); err != nil {
		t.Errorf("the second answer was not rejected: %v", err)
	}
}

// Exactly once: a file whose answer event exists (a crash between the
// transaction and the rename) only moves to cur/.
func TestAnswerReplayMovesOnly(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	h.cfg.Night = nightWait(time.Hour)
	h.l.script = func(string, int) step { return okStep }
	const id = "20261210T000000.000000000Z-1.a-0000abcd"
	err := h.store.Immediate(context.Background(), func(tx *sql.Tx) error {
		return state.AppendEvent(tx, time.Now(), testRun, "1.a", events.Answer, events.AnswerData{ID: id, SHA256: "x"})
	})
	if err != nil {
		t.Fatal(err)
	}
	putInbox(t, h, id, ansFile(id, "1.a", "again"))
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("outcome %+v", o)
	}
	if n := len(eventRows(t, h, "answer", "")); n != 1 {
		t.Errorf("%d answer events, want the one that was there", n)
	}
	for _, e := range eventRows(t, h, "task_state", "") {
		if strings.Contains(e.Data, "answered:") {
			t.Errorf("a replayed answer moved a task: %s", e.Data)
		}
	}
	if _, err := os.Stat(filepath.Join(h.cfg.RunDir, "inbox", "cur", id+".json")); err != nil {
		t.Errorf("not moved to cur: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.cfg.RunDir, "answers", "1.a.json")); err == nil {
		t.Error("a replayed answer wrote answers/")
	}
}

// Resume: a file in inbox/new is applied by the resumed run; a deadline
// that passed while the orchestrator was down ends the run not passed.
func TestAnswerResume(t *testing.T) {
	first := func(t *testing.T, wait time.Duration) *harness {
		h := newHarness(t, task("1.a", 1), task("2.a", 2, "1.a"))
		h.cfg.Night = nightWait(wait)
		h.l.script = func(id string, n int) step {
			if id == "1.a" && n == 1 {
				return blockStep("which port?")
			}
			return okStep
		}
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			for len(answerParks(t, h, "1.a", "begin")) == 0 {
				time.Sleep(20 * time.Millisecond)
			}
			cancel()
		}()
		r, err := New(h.cfg)
		if err != nil {
			t.Fatal(err)
		}
		if st, err := r.Run(ctx); err != nil || st != core.RunAborted {
			t.Fatalf("first run %s %v", st, err)
		}
		return h
	}
	t.Run("applies", func(t *testing.T) {
		h := first(t, time.Hour)
		const id = "20261210T000000.000000000Z-1.a-0000abcd"
		putInbox(t, h, id, ansFile(id, "1.a", "use 8080"))
		h.cfg.Resume = true
		if o := h.runOutcome(); o.Status != core.RunComplete {
			t.Fatalf("resume %+v", o)
		}
		if n := len(eventRows(t, h, "answer", "1.a")); n != 1 {
			t.Errorf("%d answer events", n)
		}
		if b := answerParks(t, h, "1.a", "begin"); len(b) != 1 {
			t.Logf("begins %d (the resumed run may write a new one)", len(b))
		}
	})
	t.Run("deadline passed while down", func(t *testing.T) {
		h := first(t, time.Second)
		time.Sleep(1200 * time.Millisecond)
		h.cfg.Resume = true
		start := time.Now()
		o := h.runOutcome()
		if o.Status != core.RunHalted || !strings.HasPrefix(o.Reason, "not passed: 1.a (blocked), 2.a (abandoned)") || time.Since(start) > 5*time.Second {
			t.Fatalf("resume %+v after %s", o, time.Since(start))
		}
	})
}
