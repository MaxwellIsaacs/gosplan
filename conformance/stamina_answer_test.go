// PROTECTED (OPERATION_CONFORMANCE). Max reviews every change to this file
// by hand. Later operations must not edit, weaken, skip or delete any test
// in conformance/ to make it pass: the red tests are the target.
//
// stamina_answer_test.go: RED BY DESIGN. Night shift, OPERATION_STAMINA/spec.md
// §3.4, §3.9, §3.10 and §3.11: the notification log and --notify-cmd, an
// answer delivered to a live run (the wait, its rules, a chain of answers,
// a crash between delivery and applying, the path gate), the result file
// the orchestrator reads, and three seams: parks x notifier, notifier x
// answer, answers x metrics. The shared helpers (nsFail, nsParks, nsJSONL,
// nsStr) are in stamina_test.go; everything added here is named nsA*.
//
// The three seam tests fail on one text each (a fixed prefix, then the
// detail), whichever of the two features of the seam is missing: the tasks
// that build the two sides land on different branches, and the RED.md text
// has to hold on each of them.
package conformance

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// ---------- helpers ----------

// nsABlock is a worker that ends its final message with the blocked marker.
func nsABlock(question string) []map[string]any {
	return []map[string]any{{"op": "result", "text": "I stopped.\nGOSPLAN_BLOCKED: " + question}}
}

// nsALines returns the complete (newline-terminated) non-empty lines of a
// file that another process may be appending to. No file: none.
func nsALines(t *testing.T, path string) [][]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("infra: %v", err)
	}
	if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
		b = b[:i]
	} else {
		b = nil
	}
	var out [][]byte
	for _, l := range bytes.Split(b, []byte("\n")) {
		if len(bytes.TrimSpace(l)) > 0 {
			out = append(out, l)
		}
	}
	return out
}

// nsAEvents is the run's event log, read while the run may still be
// writing it (a last line without its newline is not read yet).
func nsAEvents(t *testing.T, state, run string) []event {
	t.Helper()
	var out []event
	for n, l := range nsALines(t, nsEventsPath(state, run)) {
		var ev event
		if err := json.Unmarshal(l, &ev); err != nil {
			t.Fatalf("infra: events.jsonl line %d is not an event: %v: %s", n+1, err, l)
		}
		out = append(out, ev)
	}
	return out
}

// nsAState is one task_state event.
type nsAState struct {
	Seq    int64
	TS     string
	From   string `json:"from"`
	To     string `json:"to"`
	Reason string `json:"reason"`
}

// nsAStates returns task's task_state events whose `to` is to, in order.
func nsAStates(t *testing.T, state, run, task, to string) []nsAState {
	t.Helper()
	var out []nsAState
	for _, ev := range nsAEvents(t, state, run) {
		if ev.Type != "task_state" || ev.Task != task {
			continue
		}
		s := nsAState{Seq: ev.Seq, TS: ev.TS}
		if err := json.Unmarshal(ev.Data, &s); err != nil {
			t.Fatalf("infra: task_state event seq %d: %v", ev.Seq, err)
		}
		if s.To == to {
			out = append(out, s)
		}
	}
	return out
}

// nsAAnswerParks returns task's park events of kind `answer` in state
// ("begin" or "end"), read from a log that may still be written.
func nsAAnswerParks(t *testing.T, state, run, task, st string) []nsPark {
	t.Helper()
	var out []nsPark
	for _, ev := range nsAEvents(t, state, run) {
		if ev.Type != "park" || ev.Task != task {
			continue
		}
		p := nsPark{Seq: ev.Seq, TS: ev.TS, Task: ev.Task}
		if err := json.Unmarshal(ev.Data, &p); err != nil {
			t.Fatalf("infra: park event seq %d: %v", ev.Seq, err)
		}
		if p.Kind == "answer" && p.State == st {
			out = append(out, p)
		}
	}
	return out
}

// nsAAnswer is one `answer` event (spec §3.0 AnswerData).
type nsAAnswer struct {
	Seq    int64
	Task   string
	ID     string `json:"id"`
	SHA256 string `json:"sha256"`
	Forced bool   `json:"forced"`
}

func nsAAnswers(t *testing.T, state, run string) []nsAAnswer {
	t.Helper()
	var out []nsAAnswer
	for _, ev := range nsAEvents(t, state, run) {
		if ev.Type != "answer" {
			continue
		}
		a := nsAAnswer{Seq: ev.Seq, Task: ev.Task}
		if err := json.Unmarshal(ev.Data, &a); err != nil {
			t.Fatalf("infra: answer event seq %d: %v", ev.Seq, err)
		}
		out = append(out, a)
	}
	return out
}

// nsAFinished returns the run's run_finished event.
func nsAFinished(t *testing.T, state, run string) (ev event, status, reason string, ok bool) {
	t.Helper()
	for _, e := range nsAEvents(t, state, run) {
		if e.Type == "run_finished" {
			var d struct {
				Status string `json:"status"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(e.Data, &d); err != nil {
				t.Fatalf("infra: run_finished event: %v", err)
			}
			return e, d.Status, d.Reason, true
		}
	}
	return event{}, "", "", false
}

func nsANotifyPath(state, run string) string {
	return filepath.Join(state, "runs", run, "notify.jsonl")
}

// nsANotify returns the complete lines of the run's notify.jsonl as
// objects. A complete line that is not a JSON object fails clause.
func nsANotify(t *testing.T, clause, state, run string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for n, l := range nsALines(t, nsANotifyPath(state, run)) {
		var m map[string]any
		if err := json.Unmarshal(l, &m); err != nil {
			nsFail(t, clause, "notify.jsonl line %d is not one JSON object: %v: %s", n+1, err, l)
		}
		out = append(out, m)
	}
	return out
}

// nsAOfKind returns the notifications of kind.
func nsAOfKind(lines []map[string]any, kind string) []map[string]any {
	var out []map[string]any
	for _, m := range lines {
		if nsStr(m, "kind") == kind {
			out = append(out, m)
		}
	}
	return out
}

func nsAKinds(lines []map[string]any) []string {
	out := []string{}
	for _, m := range lines {
		out = append(out, nsStr(m, "kind"))
	}
	return out
}

// nsAArgv is a JSON array of strings (nil when v is anything else).
func nsAArgv(v any) []string {
	a, ok := v.([]any)
	if !ok {
		return nil
	}
	out := []string{}
	for _, x := range a {
		s, ok := x.(string)
		if !ok {
			return nil
		}
		out = append(out, s)
	}
	return out
}

func nsANum(m map[string]any, key string) (float64, bool) {
	v, ok := m[key].(float64)
	return v, ok
}

func nsATime(s string) (time.Time, bool) {
	tm, err := time.Parse(time.RFC3339Nano, s)
	return tm, err == nil
}

// nsANear reports whether a and b are less than one second apart ("to the
// second").
func nsANear(a, b time.Time) bool {
	d := a.Sub(b)
	return d > -time.Second && d < time.Second
}

// nsAMustTime parses an event's timestamp.
func nsAMustTime(t *testing.T, s string) time.Time {
	t.Helper()
	tm, ok := nsATime(s)
	if !ok {
		t.Fatalf("infra: event timestamp %q is not RFC 3339", s)
	}
	return tm
}

// nsARun waits (90 s, a generous bound) for the fixture's first run dir.
func nsARun(t *testing.T, f *runFix) string {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		if ids := f.runIDs(); len(ids) > 0 {
			return ids[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("infra: no run dir under %s/runs within 90s", f.state)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// nsAWaitBlocked waits (90 s, a generous bound) for task's n-th task_state
// event to `blocked` in run. ok is false when exited() said the
// orchestrator was gone and the event is still not there.
func nsAWaitBlocked(t *testing.T, f *runFix, exited func() bool, run, task string, n int) (nsAState, bool) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		gone := exited()
		if bl := nsAStates(t, f.state, run, task, "blocked"); len(bl) >= n {
			return bl[n-1], true
		}
		if gone {
			return nsAState{}, false
		}
		if time.Now().After(deadline) {
			t.Fatalf("infra: %s did not block for the %d. time within 90s", task, n)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// nsAMustBlock is nsAWaitBlocked for a block the fixture itself guarantees.
func nsAMustBlock(t *testing.T, f *runFix, b *bg, run, task string, n int) nsAState {
	t.Helper()
	s, ok := nsAWaitBlocked(t, f, b.exited, run, task, n)
	if !ok {
		t.Fatalf("infra: gosplan run exited (code %d) before %s blocked for the %d. time", b.cmd.ProcessState.ExitCode(), task, n)
	}
	return s
}

// nsAHeld reports whether the run is held open by task's block: it returns
// true as soon as the log has the task's answer park `begin` event, or
// after 20 s with the orchestrator still running, and false (with the exit
// code) when the orchestrator ended first. A run that does not wait ends
// within a second of the block; 20 s is a bound on that, not a behaviour.
func nsAHeld(t *testing.T, f *runFix, b *bg, run, task string, n int) (bool, int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if b.exited() {
			return false, b.cmd.ProcessState.ExitCode()
		}
		if len(nsAAnswerParks(t, f.state, run, task, "begin")) >= n || time.Now().After(deadline) {
			return true, 0
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// nsAWaitExit waits for the background run (d is a generous bound).
func nsAWaitExit(b *bg, d time.Duration) (int, bool) {
	select {
	case <-b.done:
		return b.cmd.ProcessState.ExitCode(), true
	case <-time.After(d):
		return 0, false
	}
}

// nsAUnblock runs `gosplan unblock` with every flag a notification's
// `next` names.
func nsAUnblock(f *runFix, run, task, answer string, extra ...string) result {
	f.t.Helper()
	a := []string{"unblock", "--project", f.project, "--state-dir", f.state, "--run", run, "--task", task, "--answer", answer}
	return gosplan(f.t, f.project, f.env(), append(a, extra...)...)
}

// nsAInbox lists the *.json names of <run dir>/inbox/<sub>, sorted.
func nsAInbox(f *runFix, run, sub string) []string {
	ents, _ := os.ReadDir(filepath.Join(f.state, "runs", run, "inbox", sub))
	out := []string{}
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".json") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func nsATaskStatus(t *testing.T, f *runFix, run, task string) string {
	t.Helper()
	return sql(t, f.db(), fmt.Sprintf("SELECT status FROM tasks WHERE run_id = '%s' AND id = '%s'", run, task))
}

// nsAPrompt is the prompt the fake recorded for task's attempt.
func nsAPrompt(f *runFix, task, attempt string) (string, bool) {
	r, ok := f.find("start", task, attempt)
	return r.Prompt, ok
}

// nsAAppendSidecar adds a line to a task's sidecar.
func nsAAppendSidecar(t *testing.T, f *runFix, task, line string) {
	t.Helper()
	p := filepath.Join(f.spec, "prompts", task+".task.toml")
	writeFile(t, f.spec, "prompts/"+task+".task.toml", readFile(t, p)+line+"\n")
}

// nsAScript writes an executable shell script.
func nsAScript(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// nsANotifyErrLines returns the stderr lines `gosplan run: notify: ...`.
func nsANotifyErrLines(stderr string) []string {
	var out []string
	for _, l := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(l, "gosplan run: notify: ") {
			out = append(out, l)
		}
	}
	return out
}

var nsAInboxID = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}\.[0-9]{9}Z-(.+)-[0-9a-f]{8}$`)

// nsACheckDelivered checks one applied answer of task: the inbox file
// inbox/cur/<id>.json (the Answer JSON plus id and forced), and the
// `answer` event that names it by id and SHA-256.
func nsACheckDelivered(t *testing.T, clause string, f *runFix, run, task string, ans nsAAnswer, text string, forced bool) {
	t.Helper()
	m := nsAInboxID.FindStringSubmatch(ans.ID)
	if m == nil || m[1] != task {
		nsFail(t, clause, "answer event id %q, want <UTC time as 20060102T150405.000000000Z>-%s-<8 hex>", ans.ID, task)
	}
	if ans.Task != task {
		nsFail(t, clause, "answer event %s has task %q in its envelope, want %s", ans.ID, ans.Task, task)
	}
	p := filepath.Join(f.state, "runs", run, "inbox", "cur", ans.ID+".json")
	b, err := os.ReadFile(p)
	if err != nil {
		nsFail(t, clause, "the applied answer %s is not at inbox/cur/%s.json: %v", ans.ID, ans.ID, err)
	}
	sum := sha256.Sum256(b)
	if ans.SHA256 != hex.EncodeToString(sum[:]) {
		nsFail(t, clause, "answer event %s has sha256 %q, the file inbox/cur/%s.json has %s", ans.ID, ans.SHA256, ans.ID, hex.EncodeToString(sum[:]))
	}
	var file map[string]any
	if err := json.Unmarshal(b, &file); err != nil {
		nsFail(t, clause, "inbox/cur/%s.json is not a JSON object: %v", ans.ID, err)
	}
	if nsStr(file, "id") != ans.ID || nsStr(file, "task") != task || nsStr(file, "run") != run || nsStr(file, "answer") != text {
		nsFail(t, clause, "inbox/cur/%s.json: want id %q, task %q, run %q, answer %q; got %s", ans.ID, ans.ID, task, run, text, b)
	}
	if got, ok := file["forced"].(bool); !ok || got != forced {
		nsFail(t, clause, "inbox/cur/%s.json: \"forced\" = %v, want %v", ans.ID, file["forced"], forced)
	}
	if ans.Forced != forced {
		nsFail(t, clause, "answer event %s has \"forced\": %v, want %v", ans.ID, ans.Forced, forced)
	}
}

// ---------- NS-NOTIFY-LOG ----------

// nsACheckNote checks the fields every notification has (spec §3.4 table).
func nsACheckNote(t *testing.T, clause string, f *runFix, run string, m map[string]any, seq int, kind string) {
	t.Helper()
	if nsStr(m, "schema") != "gosplan.notify/v1" {
		nsFail(t, clause, "notification %d: schema %q, want gosplan.notify/v1", seq, nsStr(m, "schema"))
	}
	if n, ok := nsANum(m, "seq"); !ok || n != float64(seq) {
		nsFail(t, clause, "line %d of notify.jsonl has seq %v, want %d (1, 2, ... per run)", seq, m["seq"], seq)
	}
	if nsStr(m, "kind") != kind {
		nsFail(t, clause, "notification %d: kind %q, want %s", seq, nsStr(m, "kind"), kind)
	}
	if _, ok := nsATime(nsStr(m, "ts")); !ok {
		nsFail(t, clause, "notification %d: ts %q is not RFC 3339", seq, nsStr(m, "ts"))
	}
	for k, want := range map[string]string{"run": run, "project": f.project, "state_dir": f.state, "spec_dir": f.spec} {
		if nsStr(m, k) != want {
			nsFail(t, clause, "notification %d: %s = %q, want %q", seq, k, nsStr(m, k), want)
		}
	}
	h := nsStr(m, "headline")
	if h == "" || len(h) > 120 || strings.Contains(h, "\n") {
		nsFail(t, clause, "notification %d: headline must be one non-empty line of at most 120 bytes, got %d bytes: %q", seq, len(h), h)
	}
	if strings.TrimSpace(nsStr(m, "body")) == "" {
		nsFail(t, clause, "notification %d: no body", seq)
	}
}

func nsALastLine(s string) string {
	l := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return l[len(l)-1]
}

// TestStaminaNotifyLog: every run writes <run dir>/notify.jsonl, one
// gosplan.notify/v1 object per line: one task_blocked for each task that
// blocks (with the question, the deadline of its answer wait and the
// unblock command as an argv) and one run_finished when the run ends
// complete or halted (with the command that goes on). A retry, a failed
// attempt, a pass and an abandoned task notify nothing, and reading the
// ended run again repeats nothing.
// Clause: OPERATION_STAMINA/spec.md#NS-NOTIFY-LOG
func TestStaminaNotifyLog(t *testing.T) {
	const c = "NS-NOTIFY-LOG"
	f := newRunFix(t, "(1.a || 1.b) -> 2.a", map[string][]string{"2.a": {"1.a"}})
	f.scenario(map[string][]map[string]any{
		"1.a":   nsABlock("which port?"),
		"1.b.1": {{"op": "commit", "content": "BAD\n"}},
		"1.b.2": {commitStep},
	})
	if res := f.runNR(); res.timedOut || res.code != 1 {
		t.Fatalf("control: gosplan run (1.a blocks, 1.b passes on its second attempt): want exit 1, got %s", res)
	}
	run := f.onlyRun()
	if _, err := os.Stat(nsANotifyPath(f.state, run)); err != nil {
		nsFail(t, c, "runs/%s/notify.jsonl does not exist after a run in which 1.a blocked and that ended halted: want one task_blocked and one run_finished line", run)
	}
	lines := nsANotify(t, c, f.state, run)
	if len(lines) != 2 {
		nsFail(t, c, "notify.jsonl has %d line(s) %v, want exactly 2 (task_blocked for 1.a, run_finished): nothing for 1.b's failed attempt, retry or pass, nothing for 2.a's abandonment", len(lines), nsAKinds(lines))
	}
	bl := nsAStates(t, f.state, run, "1.a", "blocked")
	fin, _, finReason, ok := nsAFinished(t, f.state, run)
	if len(bl) != 1 || !ok {
		t.Fatalf("infra: want one task_state event of 1.a to blocked and a run_finished event, got %d and %v", len(bl), ok)
	}

	tb := lines[0]
	nsACheckNote(t, c, f, run, tb, 1, "task_blocked")
	if nsStr(tb, "task") != "1.a" || nsStr(tb, "status") != "blocked" {
		nsFail(t, c, "task_blocked: task %q status %q, want 1.a blocked", nsStr(tb, "task"), nsStr(tb, "status"))
	}
	if nsStr(tb, "question") != "which port?" {
		nsFail(t, c, "task_blocked: question %q, want %q (the blocked reason without a leading \"GOSPLAN_BLOCKED: \")", nsStr(tb, "question"), "which port?")
	}
	if !strings.Contains(nsStr(tb, "reason"), "which port?") {
		nsFail(t, c, "task_blocked: reason %q does not hold the blocked reason %q", nsStr(tb, "reason"), bl[0].Reason)
	}
	if d, present := tb["deadline"]; !present || d != "" {
		nsFail(t, c, "task_blocked: deadline %v, want \"\" (the answer wait is 0: GOSPLAN_ANSWER_WAIT=0)", d)
	}
	if n, ok := nsANum(tb, "event_seq"); !ok || n != float64(bl[0].Seq) {
		nsFail(t, c, "task_blocked: event_seq %v, want %d (the task_state event of 1.a to blocked)", tb["event_seq"], bl[0].Seq)
	}
	wantNext := []string{"gosplan", "unblock", "--project", f.project, "--state-dir", f.state, "--run", run, "--task", "1.a", "--answer"}
	if got := nsAArgv(tb["next"]); !slices.Equal(got, wantNext) {
		nsFail(t, c, "task_blocked: next = %q, want %q (the consumer appends the answer)", got, wantNext)
	}
	if last := nsALastLine(nsStr(tb, "body")); !strings.Contains(last, "gosplan unblock") || !strings.Contains(last, "--task 1.a") {
		nsFail(t, c, "task_blocked: the body's last line must be the unblock command for a shell (gosplan unblock ... --task 1.a ...), got %q", last)
	}

	rf := lines[1]
	nsACheckNote(t, c, f, run, rf, 2, "run_finished")
	if nsStr(rf, "status") != "halted" || nsStr(rf, "task") != "" {
		nsFail(t, c, "run_finished: status %q task %q, want halted and no task", nsStr(rf, "status"), nsStr(rf, "task"))
	}
	if r := nsStr(rf, "reason"); !strings.HasPrefix(r, "not passed: 1.a (blocked)") || r != finReason {
		nsFail(t, c, "run_finished: reason %q, want the run_finished event's reason %q", r, finReason)
	}
	if n, ok := nsANum(rf, "event_seq"); !ok || n != float64(fin.Seq) {
		nsFail(t, c, "run_finished: event_seq %v, want %d (the run_finished event)", rf["event_seq"], fin.Seq)
	}
	wantNext = []string{"gosplan", "run", "--spec", f.spec, "--project", f.project, "--state-dir", f.state, "--continue", run}
	if got := nsAArgv(rf["next"]); !slices.Equal(got, wantNext) {
		nsFail(t, c, "run_finished (halted): next = %q, want %q", got, wantNext)
	}
	if last := nsALastLine(nsStr(rf, "body")); !strings.Contains(last, "--continue "+run) {
		nsFail(t, c, "run_finished (halted): the body's last line must be the continue command for a shell, got %q", last)
	}

	// Exactly once: reading the ended run again (--run) adds no line.
	before := readFile(t, nsANotifyPath(f.state, run))
	if res := f.runNR("--run", run); res.timedOut {
		t.Fatalf("infra: gosplan run --run %s on the halted run: %s", run, res)
	}
	if after := readFile(t, nsANotifyPath(f.state, run)); after != before {
		nsFail(t, c, "gosplan run --run %s on the ended run changed notify.jsonl; an event is notified exactly once:\n%s", run, clip(after))
	}

	// A run that completes: one line, and its next is the git log of the work.
	g := newRunFix(t, "1.a", nil)
	mustExit(t, "control: gosplan run (1.a passes)", g.runNR(), 0)
	grun := g.onlyRun()
	lines = nsANotify(t, c, g.state, grun)
	if len(lines) != 1 {
		nsFail(t, c, "a run that completed has %d notification(s) %v, want exactly 1 (run_finished)", len(lines), nsAKinds(lines))
	}
	nsACheckNote(t, c, g, grun, lines[0], 1, "run_finished")
	if nsStr(lines[0], "status") != "complete" {
		nsFail(t, c, "run_finished of a complete run: status %q, want complete", nsStr(lines[0], "status"))
	}
	rep, _ := g.status()
	// Spec: ["git","-C",P,"log","--stat","<base sha>..<integration branch>"].
	// The base sha is accepted in full or abbreviated to 7 or more digits.
	next := nsAArgv(lines[0]["next"])
	okNext := len(next) == 6 && slices.Equal(next[:5], []string{"git", "-C", g.project, "log", "--stat"})
	if okNext {
		base, branch, cut := strings.Cut(next[5], "..")
		okNext = cut && branch == rep.IntegrationBranch && len(base) >= 7 && strings.HasPrefix(rep.BaseSHA, base)
	}
	if !okNext {
		nsFail(t, c, "run_finished (complete): next = %q, want [git -C %s log --stat %s..%s]", next, g.project, rep.BaseSHA, rep.IntegrationBranch)
	}

	// --answer-wait wins over GOSPLAN_ANSWER_WAIT=0: the deadline is the
	// block event's time plus the wait, whether or not the run waits yet.
	h := newRunFix(t, "1.a", nil)
	h.scenario(map[string][]map[string]any{"1.a": nsABlock("which port?")})
	if res := h.runNR("--answer-wait", "3s"); res.timedOut || res.code != 1 {
		t.Fatalf("control: gosplan run --answer-wait 3s (1.a blocks): want exit 1, got %s", res)
	}
	hrun := h.onlyRun()
	tbs := nsAOfKind(nsANotify(t, c, h.state, hrun), "task_blocked")
	hbl := nsAStates(t, h.state, hrun, "1.a", "blocked")
	if len(tbs) != 1 || len(hbl) != 1 {
		nsFail(t, c, "--answer-wait 3s: want one task_blocked notification for the one block of 1.a, got %d for %d", len(tbs), len(hbl))
	}
	want := nsAMustTime(t, hbl[0].TS).Add(3 * time.Second)
	if got, ok := nsATime(nsStr(tbs[0], "deadline")); !ok || !nsANear(got, want) {
		nsFail(t, c, "--answer-wait 3s: task_blocked deadline %q, want the blocked event's time plus 3s (%s)", nsStr(tbs[0], "deadline"), want.Format(time.RFC3339))
	}
}

// ---------- NS-NOTIFY-CMD ----------

// TestStaminaNotifyCmd: --notify-cmd PROG is started once per notification,
// in order, with argv [PROG, headline, body] and the JSON line on stdin,
// without a shell. A PROG that fails or hangs prints one stderr line
// `gosplan run: notify: ...` and changes nothing else: not the exit code,
// not the status, not notify.jsonl; a hanging one is stopped after
// --notify-timeout.
// Clause: OPERATION_STAMINA/spec.md#NS-NOTIFY-CMD
func TestStaminaNotifyCmd(t *testing.T) {
	const c = "NS-NOTIFY-CMD"
	tools := filepath.Join(t.TempDir(), "notify tools") // a space: PROG is one argv element, never a shell word
	rec := filepath.Join(t.TempDir(), "rec")
	marker := filepath.Join(t.TempDir(), "marker")
	if err := os.MkdirAll(rec, 0o755); err != nil {
		t.Fatal(err)
	}
	prog := filepath.Join(tools, "record.sh")
	nsAScript(t, prog, "d='"+rec+"'\nn=1\nwhile ! mkdir \"$d/$n\" 2>/dev/null; do n=$((n+1)); done\n"+
		"printf '%s' \"$#\" > \"$d/$n/argc\"\nif [ $# -ge 1 ]; then printf '%s' \"$1\" > \"$d/$n/a1\"; fi\n"+
		"if [ $# -ge 2 ]; then printf '%s' \"$2\" > \"$d/$n/a2\"; fi\ncat > \"$d/$n/stdin\"\n")
	question := `which "port"; $(touch ` + marker + `)?`

	f := newRunFix(t, "1.a", nil)
	f.scenario(map[string][]map[string]any{"1.a": nsABlock(question)})
	base := f.runNR("--notify-cmd", prog)
	if base.timedOut || base.code != 1 {
		t.Fatalf("control: gosplan run --notify-cmd (1.a blocks): want exit 1, got %s", base)
	}
	run := f.onlyRun()
	if _, err := os.Stat(filepath.Join(rec, "1")); err != nil {
		nsFail(t, c, "--notify-cmd PROG never ran in a run in which 1.a blocked and that ended halted: it left no record")
	}
	lines := nsANotify(t, c, f.state, run)
	if !slices.Equal(nsAKinds(lines), []string{"task_blocked", "run_finished"}) {
		nsFail(t, c, "notify.jsonl has %v, want [task_blocked run_finished]", nsAKinds(lines))
	}
	ents, _ := os.ReadDir(rec)
	if len(ents) != len(lines) {
		nsFail(t, c, "PROG ran %d time(s) for %d notification(s), want once per line", len(ents), len(lines))
	}
	for i, m := range lines {
		d := filepath.Join(rec, strconv.Itoa(i+1))
		if argc := readFile(t, filepath.Join(d, "argc")); argc != "2" {
			nsFail(t, c, "delivery %d: PROG got %s argument(s), want exactly 2 (headline, body)", i+1, argc)
		}
		if a1 := readFile(t, filepath.Join(d, "a1")); a1 != nsStr(m, "headline") {
			nsFail(t, c, "delivery %d: argv[1] = %q, want line %d's headline %q (deliveries are serial and in seq order)", i+1, a1, i+1, nsStr(m, "headline"))
		}
		if a2 := readFile(t, filepath.Join(d, "a2")); a2 != nsStr(m, "body") {
			nsFail(t, c, "delivery %d: argv[2] = %q, want the body %q", i+1, a2, nsStr(m, "body"))
		}
		var in map[string]any
		if err := json.Unmarshal([]byte(readFile(t, filepath.Join(d, "stdin"))), &in); err != nil || !reflect.DeepEqual(in, m) {
			nsFail(t, c, "delivery %d: stdin is not the JSON line %d of notify.jsonl (%v): %s", i+1, i+1, err, clip(readFile(t, filepath.Join(d, "stdin"))))
		}
	}
	if nsStr(lines[0], "question") != question || !strings.Contains(nsStr(lines[0], "reason"), question) {
		nsFail(t, c, "the blocked reason did not arrive verbatim: question %q, reason %q, want %q", nsStr(lines[0], "question"), nsStr(lines[0], "reason"), question)
	}
	if _, err := os.Stat(marker); err == nil {
		nsFail(t, c, "%s exists: the $(touch ...) in the blocked reason was run by a shell; PROG must be started without one", marker)
	}
	if n := nsANotifyErrLines(base.stderr); len(n) != 0 {
		nsFail(t, c, "a PROG that exits 0 must print no `gosplan run: notify:` line, got %q", n)
	}

	// A PROG that exits 3 changes nothing but stderr.
	bad := filepath.Join(tools, "exit3.sh")
	nsAScript(t, bad, "cat >/dev/null\nexit 3\n")
	g := newRunFix(t, "1.a", nil)
	g.scenario(map[string][]map[string]any{"1.a": nsABlock(question)})
	res := g.runNR("--notify-cmd", bad)
	grun := g.onlyRun()
	if res.timedOut || res.code != base.code {
		nsFail(t, c, "a PROG that exits 3 changed the run's exit code: want %d, got %s", base.code, res)
	}
	if st := sql(t, g.db(), "SELECT status FROM runs WHERE id = '"+grun+"'"); st != "halted" {
		nsFail(t, c, "a PROG that exits 3 changed the run's status: %s, want halted", st)
	}
	if k := nsAKinds(nsANotify(t, c, g.state, grun)); !slices.Equal(k, []string{"task_blocked", "run_finished"}) {
		nsFail(t, c, "with a PROG that exits 3 notify.jsonl has %v, want [task_blocked run_finished]", k)
	}
	errs := nsANotifyErrLines(res.stderr)
	if len(errs) != 2 || !strings.HasPrefix(errs[0], "gosplan run: notify: "+bad+": ") {
		nsFail(t, c, "a PROG that exits 3: want one stderr line `gosplan run: notify: %s: <what>` per delivery (2), got %q", bad, errs)
	}

	// A PROG that hangs is stopped after --notify-timeout and delays nothing past it.
	pids := filepath.Join(t.TempDir(), "pids")
	hang := filepath.Join(tools, "hang.sh")
	nsAScript(t, hang, "echo $$ >> '"+pids+"'\nexec sleep 600\n")
	killHung := func() {
		for _, p := range strings.Fields(string(func() []byte { b, _ := os.ReadFile(pids); return b }())) {
			if pid, err := strconv.Atoi(p); err == nil && pid > 1 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	}
	t.Cleanup(killHung)
	h := newRunFix(t, "1.a", nil)
	h.scenario(map[string][]map[string]any{"1.a": nsABlock(question)})
	// 90 s bounds a run of about 2 s plus two deliveries of at most 2 s each.
	res = run90(t, h, "--notify-cmd", hang, "--notify-timeout", "2s")
	if res.timedOut {
		nsFail(t, c, "with a PROG that hangs and --notify-timeout 2s the run did not end within 90s")
	}
	if res.code != base.code {
		nsFail(t, c, "a PROG that hangs changed the run's exit code: want %d, got %s", base.code, res)
	}
	if k := nsAKinds(nsANotify(t, c, h.state, h.onlyRun())); !slices.Equal(k, []string{"task_blocked", "run_finished"}) {
		nsFail(t, c, "with a PROG that hangs notify.jsonl has %v, want [task_blocked run_finished]", k)
	}
	if errs := nsANotifyErrLines(res.stderr); len(errs) != 2 || !strings.HasPrefix(errs[0], "gosplan run: notify: "+hang+": ") {
		nsFail(t, c, "a PROG stopped after --notify-timeout: want one stderr line `gosplan run: notify: %s: <what>` per delivery (2), got %q", hang, errs)
	}
	hung := strings.Fields(readFile(t, pids))
	if len(hung) != 2 {
		nsFail(t, c, "the hanging PROG started %d time(s), want 2 (the second delivery follows the first one's timeout)", len(hung))
	}
	for _, p := range hung {
		pid, _ := strconv.Atoi(p)
		if !eventually(10*time.Second, func() bool { return !pidAlive(pid) }) {
			nsFail(t, c, "the hanging PROG (pid %d) is still running after the run ended: it must be stopped after --notify-timeout", pid)
		}
	}
}

// run90 is runNR with a 90 s bound.
func run90(t *testing.T, f *runFix, extra ...string) result {
	t.Helper()
	return run(t, 90*time.Second, f.project, f.env(), append([]string{nrBin}, f.args(extra...)...)...)
}

// ---------- NS-ANSWER-LIVE ----------

// TestStaminaAnswerLive: with an answer wait, a run whose only open work is
// a blocked task stays running and its descendants stay pending; `gosplan
// unblock` delivers the answer to the live run's inbox; the run applies it
// (an `answer` event, blocked -> pending "answered: <id>", the file moved
// to inbox/cur), the next attempt's prompt carries it, and the run
// completes.
// Clause: OPERATION_STAMINA/spec.md#NS-ANSWER-LIVE
func TestStaminaAnswerLive(t *testing.T) {
	const c = "NS-ANSWER-LIVE"
	f := newRunFix(t, "1.a -> 2.a", nil)
	f.scenario(map[string][]map[string]any{"1.a.1": nsABlock("which port?"), "1.a.2": {commitStep}})
	b := f.startBG("--answer-wait", "60s")
	run := nsARun(t, f)
	nsAMustBlock(t, f, b, run, "1.a", 1)
	if held, code := nsAHeld(t, f, b, run, "1.a", 1); !held {
		nsFail(t, c, "the run ended (exit %d) when 1.a blocked, with --answer-wait 60s and no answer yet: it must stay running until the answer or the deadline", code)
	}
	if s := nsATaskStatus(t, f, run, "2.a"); s != "pending" {
		nsFail(t, c, "2.a is %s while its dependency 1.a waits for an answer, want pending", s)
	}
	res := nsAUnblock(f, run, "1.a", "use 8080")
	if res.code != 0 || !strings.Contains(res.stdout, "gosplan unblock: delivered to run "+run+" for 1.a (") {
		nsFail(t, c, "gosplan unblock on the live run: want exit 0 and `gosplan unblock: delivered to run %s for 1.a (<id>)`, got %s", run, res)
	}
	code, ok := nsAWaitExit(b, 2*time.Minute)
	if !ok || code != 0 {
		nsFail(t, c, "after the answer the run must complete (exit 0) within 2m, got exited=%v code=%d", ok, code)
	}
	p, ok := nsAPrompt(f, "1.a", "2")
	if !ok || !strings.Contains(p, "use 8080") {
		nsFail(t, c, "1.a's attempt 2 must run with the answer in its prompt (ran=%v):\n%s", ok, clip(p))
	}
	if in := nsAInbox(f, run, "new"); len(in) != 0 {
		nsFail(t, c, "inbox/new still holds %v after the answer was applied", in)
	}
	cur := nsAInbox(f, run, "cur")
	ans := nsAAnswers(t, f.state, run)
	if len(cur) != 1 || len(ans) != 1 {
		nsFail(t, c, "want one file in inbox/cur and one answer event, got %v and %d", cur, len(ans))
	}
	if cur[0] != ans[0].ID+".json" {
		nsFail(t, c, "the answer event's id %q is not the inbox file's name %q without .json", ans[0].ID, cur[0])
	}
	nsACheckDelivered(t, c, f, run, "1.a", ans[0], "use 8080", false)
	if !strings.Contains(res.stdout, "("+ans[0].ID+")") {
		nsFail(t, c, "gosplan unblock printed %q, want the delivered id (%s)", strings.TrimSpace(res.stdout), ans[0].ID)
	}
	back := nsAStates(t, f.state, run, "1.a", "pending")
	if len(back) != 2 || back[1].From != "blocked" || back[1].Reason != "answered: "+ans[0].ID {
		nsFail(t, c, "want a task_state event of 1.a blocked -> pending with reason %q, got %+v", "answered: "+ans[0].ID, back)
	}
	if e := nsAAnswerParks(t, f.state, run, "1.a", "end"); len(nsAAnswerParks(t, f.state, run, "1.a", "begin")) != 1 || len(e) != 1 {
		nsFail(t, c, "want one answer park of 1.a, begun at the block and ended by the answer, got %d begin and %d end", len(nsAAnswerParks(t, f.state, run, "1.a", "begin")), len(e))
	}
	r, _ := f.status()
	if r.Status != "complete" || r.task(t, "1.a").Status != "passed" || r.task(t, "2.a").Status != "passed" {
		nsFail(t, c, "want the run complete with 1.a and 2.a passed, got %s, 1.a %s, 2.a %s", r.Status, r.task(t, "1.a").Status, r.task(t, "2.a").Status)
	}
	if n := len(f.starts("1.a")); n != 2 {
		nsFail(t, c, "1.a ran %d attempt(s), want 2 (the block and the answered one)", n)
	}
}

// ---------- NS-ANSWER-WAIT ----------

// nsAWaitCase runs one fixture whose task 1.a blocks (2.a depends on it)
// to its end with nobody answering and returns what the wait looked like.
type nsAWaitCase struct {
	f        *runFix
	run      string
	code     int
	waited   time.Duration // run_finished ts - blocked ts
	blocked  time.Time
	reason   string
	finSeq   int64
	sawState bool // `gosplan status` showed the park line while the run waited
}

func nsARunWait(t *testing.T, sidecar string, flags ...string) nsAWaitCase {
	t.Helper()
	f := newRunFix(t, "1.a -> 2.a", nil)
	if sidecar != "" {
		nsAAppendSidecar(t, f, "1.a", sidecar)
	}
	f.scenario(map[string][]map[string]any{"1.a": nsABlock("which port?")})
	b := f.startBG(flags...)
	run := nsARun(t, f)
	bl := nsAMustBlock(t, f, b, run, "1.a", 1)
	w := nsAWaitCase{f: f, run: run, blocked: nsAMustTime(t, bl.TS)}
	for !b.exited() {
		if !w.sawState {
			res := gosplan(t, f.project, f.env(), "status", "--state-dir", f.state, "--run", run)
			w.sawState = strings.Contains(res.stdout, "parked: answer (1.a): ")
		}
		time.Sleep(200 * time.Millisecond)
	}
	code, ok := nsAWaitExit(b, 3*time.Minute)
	if !ok {
		t.Fatalf("infra: gosplan run %v did not end within 3m", flags)
	}
	w.code = code
	fin, _, reason, ok := nsAFinished(t, f.state, run)
	if !ok {
		t.Fatalf("infra: gosplan run %v exited %d with no run_finished event", flags, code)
	}
	w.waited, w.reason, w.finSeq = nsAMustTime(t, fin.TS).Sub(w.blocked), reason, fin.Seq
	return w
}

// nsACheckWait checks a wait of `wait` under `rule`: the run ended not
// passed no sooner than the deadline and sooner than `under` (the next
// longer rule in play), and the answer park recorded the rule and deadline.
func nsACheckWait(t *testing.T, what string, w nsAWaitCase, wait, under time.Duration, rule string) {
	t.Helper()
	const c = "NS-ANSWER-WAIT"
	if w.waited < wait {
		nsFail(t, c, "%s: the run finished %.1fs after 1.a blocked, want at least %s (the answer wait)", what, w.waited.Seconds(), wait)
	}
	if w.waited >= under {
		nsFail(t, c, "%s: the run finished %.1fs after 1.a blocked, want the %s rule's %s (under %s)", what, w.waited.Seconds(), rule, wait, under)
	}
	if w.code != 1 || !strings.HasPrefix(w.reason, "not passed: 1.a (blocked), 2.a (abandoned)") {
		nsFail(t, c, "%s: after the deadline the run must end as before (exit 1, `not passed: 1.a (blocked), 2.a (abandoned)`), got exit %d, %q", what, w.code, w.reason)
	}
	begin := nsAAnswerParks(t, w.f.state, w.run, "1.a", "begin")
	end := nsAAnswerParks(t, w.f.state, w.run, "1.a", "end")
	if len(begin) != 1 {
		nsFail(t, c, "%s: want exactly one park begin event of kind answer for task 1.a, got %d", what, len(begin))
	}
	if begin[0].Rule != rule {
		nsFail(t, c, "%s: the answer park's rule is %q, want %q", what, begin[0].Rule, rule)
	}
	if until, ok := nsATime(begin[0].Until); !ok || !nsANear(until, w.blocked.Add(wait)) {
		nsFail(t, c, "%s: the answer park's until is %q, want the blocked event's time plus %s (%s)", what, begin[0].Until, wait, w.blocked.Add(wait).Format(time.RFC3339))
	}
	if begin[0].Reason != "GOSPLAN_BLOCKED: which port?" {
		nsFail(t, c, "%s: the answer park's reason is %q, want the first line of the blocked reason", what, begin[0].Reason)
	}
	if len(end) != 1 || end[0].Seq <= begin[0].Seq || end[0].Seq >= w.finSeq {
		nsFail(t, c, "%s: want one park end event of the answer park, after its begin and before run_finished (seq %d), got %+v", what, w.finSeq, end)
	}
}

// TestStaminaAnswerWait: a blocked task holds the run open until its
// deadline (the block event's time plus the wait of the most specific rule:
// the sidecar's answer_wait, then --answer-wait-kind for the block's kind,
// then --answer-wait), recorded as a park of kind `answer`; then the run
// ends as before. A wait of 0 ends at once, and a failed task never waits.
// Clause: OPERATION_STAMINA/spec.md#NS-ANSWER-WAIT
func TestStaminaAnswerWait(t *testing.T) {
	const c = "NS-ANSWER-WAIT"
	// (a) the run rule.
	a := nsARunWait(t, "", "--answer-wait", "5s")
	nsACheckWait(t, "--answer-wait 5s", a, 5*time.Second, 45*time.Second, "run")
	if !a.sawState {
		nsFail(t, c, "--answer-wait 5s: `gosplan status` never showed a line `parked: answer (1.a): ...` while the run waited")
	}
	if s := nsATaskStatus(t, a.f, a.run, "2.a"); s != "abandoned" {
		nsFail(t, c, "--answer-wait 5s: after the deadline 2.a is %s, want abandoned", s)
	}
	// (b) the task rule beats the kind rule and the run rule.
	b := nsARunWait(t, `answer_wait = "2s"`, "--answer-wait", "60s", "--answer-wait-kind", "question=30s")
	nsACheckWait(t, "sidecar answer_wait 2s, kind question=30s, --answer-wait 60s", b, 2*time.Second, 25*time.Second, "task")
	// (c) the kind rule beats the run rule.
	k := nsARunWait(t, "", "--answer-wait", "60s", "--answer-wait-kind", "question=3s")
	nsACheckWait(t, "kind question=3s, --answer-wait 60s", k, 3*time.Second, 40*time.Second, "kind:question")
	// (d) a wait of 0 is the behaviour of before: no wait, no park.
	z := nsARunWait(t, "", "--answer-wait", "0")
	if z.code != 1 || z.waited >= 30*time.Second || !strings.HasPrefix(z.reason, "not passed: 1.a (blocked), 2.a (abandoned)") {
		nsFail(t, c, "--answer-wait 0: want the run to end at once (exit 1, not passed), got exit %d %.1fs after the block, %q", z.code, z.waited.Seconds(), z.reason)
	}
	if p := nsParks(t, z.f.state, z.run, "answer"); len(p) != 0 {
		nsFail(t, c, "--answer-wait 0: want no park event of kind answer, got %+v", p)
	}
	// (e) a failed task never waits: nothing is blocked.
	f := newRunFix(t, "1.a -> 2.a", nil)
	f.scenario(map[string][]map[string]any{"1.a": {{"op": "exit", "code": 3}}})
	res := f.runNR("--answer-wait", "60s", "--max-attempts", "1")
	if res.timedOut || res.code != 1 {
		t.Fatalf("control: gosplan run (1.a fails): want exit 1, got %s", res)
	}
	run := f.onlyRun()
	failed := nsAStates(t, f.state, run, "1.a", "failed")
	fin, _, _, ok := nsAFinished(t, f.state, run)
	if len(failed) != 1 || !ok {
		t.Fatalf("control: want 1.a failed and a run_finished event, got %d and %v", len(failed), ok)
	}
	if d := nsAMustTime(t, fin.TS).Sub(nsAMustTime(t, failed[0].TS)); d >= 30*time.Second {
		nsFail(t, c, "a run whose only unpassed task failed waited %.1fs with --answer-wait 60s: failed tasks never wait", d.Seconds())
	}
	if p := nsParks(t, f.state, run, "answer"); len(p) != 0 {
		nsFail(t, c, "a failed task got a park of kind answer: %+v", p)
	}
}

// ---------- NS-ANSWER-CHAIN ----------

// TestStaminaAnswerChain: block, answer, block, answer, pass. Each answer
// is applied exactly once and resets the task's attempts; the prompt
// carries the newest answer; an inbox file whose answer event already
// exists (the crash between the transaction and the rename) is moved to
// inbox/cur and not applied again. An answer delivered while the
// orchestrator is dead is applied once by the resumed run.
// Clause: OPERATION_STAMINA/spec.md#NS-ANSWER-CHAIN
func TestStaminaAnswerChain(t *testing.T) {
	const c = "NS-ANSWER-CHAIN"
	f := newRunFix(t, "1.a", nil)
	f.scenario(map[string][]map[string]any{
		"1.a.1": nsABlock("which port?"),
		"1.a.2": nsABlock("which host?"),
		"1.a.3": {commitStep},
	})
	b := f.startBG("--answer-wait", "60s", "--max-attempts", "2")
	run := nsARun(t, f)
	nsAMustBlock(t, f, b, run, "1.a", 1)
	if held, code := nsAHeld(t, f, b, run, "1.a", 1); !held {
		nsFail(t, c, "the run ended (exit %d) when 1.a blocked for the first time, with --answer-wait 60s: no chain of answers can be given to it", code)
	}
	if res := nsAUnblock(f, run, "1.a", "use 8080"); res.code != 0 {
		nsFail(t, c, "first answer: gosplan unblock on the live run: want exit 0, got %s", res)
	}
	if _, ok := nsAWaitBlocked(t, f, b.exited, run, "1.a", 2); !ok {
		nsFail(t, c, "the run exited (code %d) after the first answer, before 1.a's second attempt blocked", b.cmd.ProcessState.ExitCode())
	}
	if held, code := nsAHeld(t, f, b, run, "1.a", 2); !held {
		nsFail(t, c, "the run ended (exit %d) when 1.a blocked for the second time: every block has its own deadline", code)
	}
	first := nsAAnswers(t, f.state, run)
	if len(first) != 1 {
		nsFail(t, c, "after one answer the log has %d answer event(s), want 1", len(first))
	}
	// The crash between the transaction and the rename: the first answer's
	// file is in inbox/new again though its answer event exists. It must go
	// back to inbox/cur without touching the task (spec §3.9, applying, 2).
	dup := first[0].ID + ".json"
	inbox := filepath.Join(f.state, "runs", run, "inbox")
	writeFile(t, inbox, "new/"+dup, readFile(t, filepath.Join(inbox, "cur", dup)))
	if !eventually(30*time.Second, func() bool { return len(nsAInbox(f, run, "new")) == 0 }) {
		nsFail(t, c, "an inbox/new file whose answer event exists was not moved to inbox/cur within 30s")
	}
	if n, bl, s := len(nsAAnswers(t, f.state, run)), len(nsAStates(t, f.state, run, "1.a", "blocked")), nsATaskStatus(t, f, run, "1.a"); n != 1 || bl != 2 || s != "blocked" {
		nsFail(t, c, "an answer already applied was applied again: %d answer event(s) (want 1), %d block(s) (want 2), 1.a %s (want blocked)", n, bl, s)
	}
	if res := nsAUnblock(f, run, "1.a", "the host is db.internal"); res.code != 0 {
		nsFail(t, c, "second answer: gosplan unblock on the live run: want exit 0, got %s", res)
	}
	code, ok := nsAWaitExit(b, 2*time.Minute)
	if !ok || code != 0 {
		nsFail(t, c, "after the second answer the run must complete (exit 0) within 2m, got exited=%v code=%d", ok, code)
	}
	ans := nsAAnswers(t, f.state, run)
	if len(ans) != 2 || ans[0].ID == ans[1].ID {
		nsFail(t, c, "want two answer events with different ids, got %+v", ans)
	}
	nsACheckDelivered(t, c, f, run, "1.a", ans[0], "use 8080", false)
	nsACheckDelivered(t, c, f, run, "1.a", ans[1], "the host is db.internal", false)
	if cur := nsAInbox(f, run, "cur"); len(cur) != 2 {
		nsFail(t, c, "inbox/cur holds %v, want the two applied answers", cur)
	}
	if st := f.starts("1.a"); len(st) != 3 {
		nsFail(t, c, "1.a ran %d attempt(s) with --max-attempts 2, want 3: each answer sets attempts_used back to 0", len(st))
	}
	if p, _ := nsAPrompt(f, "1.a", "2"); !strings.Contains(p, "use 8080") {
		nsFail(t, c, "attempt 2's prompt does not carry the first answer:\n%s", clip(p))
	}
	if p, _ := nsAPrompt(f, "1.a", "3"); !strings.Contains(p, "the host is db.internal") {
		nsFail(t, c, "attempt 3's prompt does not carry the second answer:\n%s", clip(p))
	}
	if r, _ := f.status(); r.Status != "complete" || r.task(t, "1.a").Status != "passed" {
		nsFail(t, c, "want the run complete and 1.a passed, got %s and %s", r.Status, r.task(t, "1.a").Status)
	}

	// An answer delivered while the orchestrator is dead.
	g := newRunFix(t, "1.a", nil)
	g.scenario(map[string][]map[string]any{"1.a.1": nsABlock("which port?"), "1.a.2": {commitStep}})
	gb := g.startBG("--answer-wait", "60s")
	grun := nsARun(t, g)
	nsAMustBlock(t, g, gb, grun, "1.a", 1)
	if held, code := nsAHeld(t, g, gb, grun, "1.a", 1); !held {
		nsFail(t, c, "crash half: the run ended (exit %d) when 1.a blocked, with --answer-wait 60s", code)
	}
	gb.crash(t)
	res := nsAUnblock(g, grun, "1.a", "use 8080")
	if res.code != 0 || !strings.Contains(res.stdout, "delivered to run "+grun) {
		nsFail(t, c, "crash half: the run row is still running, so gosplan unblock must deliver to the inbox (exit 0, `delivered to run %s`), got %s", grun, res)
	}
	if in := nsAInbox(g, grun, "new"); len(in) != 1 {
		nsFail(t, c, "crash half: inbox/new holds %v after the delivery, want one file", in)
	}
	if out := g.runNR("--run", grun, "--answer-wait", "60s"); out.timedOut || out.code != 0 {
		nsFail(t, c, "crash half: the resumed run must apply the answer in inbox/new and complete (exit 0), got %s", out)
	}
	gans := nsAAnswers(t, g.state, grun)
	if len(gans) != 1 {
		nsFail(t, c, "crash half: the answer was applied %d time(s), want exactly once", len(gans))
	}
	nsACheckDelivered(t, c, g, grun, "1.a", gans[0], "use 8080", false)
	if in := nsAInbox(g, grun, "new"); len(in) != 0 {
		nsFail(t, c, "crash half: inbox/new still holds %v", in)
	}
	if p, ok := nsAPrompt(g, "1.a", "2"); !ok || !strings.Contains(p, "use 8080") {
		nsFail(t, c, "crash half: 1.a's attempt 2 must carry the answer (ran=%v)", ok)
	}
	if n := len(g.starts("1.a")); n != 2 {
		nsFail(t, c, "crash half: 1.a ran %d attempt(s), want 2", n)
	}
}

// ---------- NS-ANSWER-GATED ----------

// TestStaminaAnswerGated: delivery to a live run keeps the checks of an
// ended one. An answer naming a path the task cannot change is refused
// (exit 2, nothing in the inbox) unless --force, which is recorded on the
// answer event; a task of the live run that is not blocked takes no answer.
// Clause: OPERATION_STAMINA/spec.md#NS-ANSWER-GATED
func TestStaminaAnswerGated(t *testing.T) {
	const c = "NS-ANSWER-GATED"
	f := newRunFix(t, "1.a -> 2.a", nil)
	f.scenario(map[string][]map[string]any{"1.a.1": nsABlock("which port?"), "1.a.2": {commitStep}})
	b := f.startBG("--answer-wait", "60s")
	run := nsARun(t, f)
	nsAMustBlock(t, f, b, run, "1.a", 1)
	if held, code := nsAHeld(t, f, b, run, "1.a", 1); !held {
		nsFail(t, c, "no live run to refuse an answer on: the run ended (exit %d) when 1.a blocked, with --answer-wait 60s; the path gate must refuse an answer to a blocked task of a running run", code)
	}
	const gated = "put the port in nightrunner.toml"
	res := nsAUnblock(f, run, "1.a", gated)
	if res.code != 2 || !strings.Contains(res.stderr, "cannot change") || !strings.Contains(res.stderr, "nightrunner.toml") {
		nsFail(t, c, "an answer naming nightrunner.toml, given to the live run: want exit 2 and `the answer names paths task 1.a cannot change; it would block again: ... nightrunner.toml ...`, got %s", res)
	}
	res = nsAUnblock(f, run, "2.a", "use 8080")
	if res.code != 2 || !strings.Contains(res.stderr, "task 2.a is pending in run "+run+"; only a blocked task of a live run takes an answer") {
		nsFail(t, c, "an answer for the pending 2.a: want exit 2 and `task 2.a is pending in run %s; only a blocked task of a live run takes an answer`, got %s", run, res)
	}
	time.Sleep(3 * time.Second) // more than one poll: a refused answer that was delivered would be applied by now
	if in, cur := nsAInbox(f, run, "new"), nsAInbox(f, run, "cur"); len(in)+len(cur) != 0 || len(nsAAnswers(t, f.state, run)) != 0 {
		nsFail(t, c, "refused answers reached the inbox: new %v, cur %v, %d answer event(s)", in, cur, len(nsAAnswers(t, f.state, run)))
	}
	if a, d := nsATaskStatus(t, f, run, "1.a"), nsATaskStatus(t, f, run, "2.a"); a != "blocked" || d != "pending" || b.exited() {
		nsFail(t, c, "refused answers moved something: 1.a %s (want blocked), 2.a %s (want pending), run exited=%v", a, d, b.exited())
	}
	res = nsAUnblock(f, run, "1.a", gated, "--force")
	if res.code != 0 || !strings.Contains(res.stdout, "delivered to run "+run+" for 1.a (") {
		nsFail(t, c, "the same answer with --force: want exit 0 and `delivered to run %s for 1.a (<id>)`, got %s", run, res)
	}
	code, ok := nsAWaitExit(b, 2*time.Minute)
	if !ok || code != 0 {
		nsFail(t, c, "after the forced answer the run must complete (exit 0) within 2m, got exited=%v code=%d", ok, code)
	}
	ans := nsAAnswers(t, f.state, run)
	if len(ans) != 1 {
		nsFail(t, c, "want one answer event (the forced one), got %d", len(ans))
	}
	nsACheckDelivered(t, c, f, run, "1.a", ans[0], gated, true)
	if p, ok := nsAPrompt(f, "1.a", "2"); !ok || !strings.Contains(p, gated) {
		nsFail(t, c, "1.a's attempt 2 must carry the forced answer (ran=%v)", ok)
	}
	if r, _ := f.status(); r.Status != "complete" || r.task(t, "2.a").Status != "passed" {
		nsFail(t, c, "want the run complete and 2.a passed, got %s and %s", r.Status, r.task(t, "2.a").Status)
	}
}

// ---------- NS-RESULT-FILE ----------

// nsAResult is an `sh` op that writes content to $GOSPLAN_RESULT_FILE.
// Before the variable exists (task 1.a of the operation) the write fails
// and the worker goes on.
func nsAResult(content string) map[string]any {
	return shStep("result", `printf '%s' '`+content+`' > "$GOSPLAN_RESULT_FILE"`)
}

// TestStaminaResultFile: after a worker exits the orchestrator reads
// <run dir>/results/<task>.<attempt>/result.json. `blocked` blocks the task
// whatever the final message says; `gave_up` consumes the attempt without a
// verify; `done` trusts nothing but makes a GOSPLAN_BLOCKED marker in the
// final message void. A file that is not valid (not JSON, an empty
// question, over 64 KiB) or is a symlink is ignored; one attempt's file
// never decides the next attempt.
// Clause: OPERATION_STAMINA/spec.md#NS-RESULT-FILE
func TestStaminaResultFile(t *testing.T) {
	const c = "NS-RESULT-FILE"
	const blocked = `{"schema":"gosplan.result/v1","status":"blocked","question":"which port?"}`
	f := newRunFix(t, "1.a || 1.b || 1.c || 1.d || 1.e || 1.f || 1.g || 1.h || 1.i", nil)
	elsewhere := filepath.Join(t.TempDir(), "elsewhere.json")
	if err := os.WriteFile(elsewhere, []byte(blocked), 0o644); err != nil {
		t.Fatal(err)
	}
	f.scenario(map[string][]map[string]any{
		// (a) blocked by the file, with a commit and a plain final message.
		"1.a": {commitStep, nsAResult(blocked)},
		// (b) gave_up on attempt 1 (which also commits good work), a plain commit on attempt 2.
		"1.b.1": {commitStep, nsAResult(`{"schema":"gosplan.result/v1","status":"gave_up","reason":"no way"}`)},
		"1.b.2": {commitStep},
		// (c) done in the file, the marker in the final message: the file wins.
		"1.c": {commitStep, nsAResult(`{"schema":"gosplan.result/v1","status":"done"}`), {"op": "result", "text": "All good.\nGOSPLAN_BLOCKED: x"}},
		// (d) control: the marker alone.
		"1.d": nsABlock("which port?"),
		// (e) not JSON.
		"1.e": {commitStep, nsAResult(`blocked: which port?`)},
		// (f) a symlink to a valid blocked file.
		"1.f": {commitStep, shStep("result", `ln -s '`+elsewhere+`' "$GOSPLAN_RESULT_FILE"`)},
		// (g) done, no commit.
		"1.g": {nsAResult(`{"schema":"gosplan.result/v1","status":"done"}`)},
		// (h) blocked with an empty question: not a valid result file.
		"1.h": {commitStep, nsAResult(`{"schema":"gosplan.result/v1","status":"blocked","question":""}`)},
		// (i) a valid blocked file of more than 64 KiB.
		"1.i": {commitStep, shStep("result", `{ printf '%s' '{"schema":"gosplan.result/v1","status":"blocked","question":"which port?","reason":"'; head -c 70000 /dev/zero | tr '\0' x; printf '%s' '"}'; } > "$GOSPLAN_RESULT_FILE"`)},
	})
	res := f.runNR()
	if res.timedOut || res.code != 1 {
		t.Fatalf("control: gosplan run (1.d blocks by the marker, 1.g never commits): want exit 1, got %s", res)
	}
	run := f.onlyRun()
	r, _ := f.status()
	if x := r.task(t, "1.d"); x.Status != "blocked" || x.BlockedReason != "GOSPLAN_BLOCKED: which port?" {
		t.Fatalf("control: (d) the GOSPLAN_BLOCKED marker alone: want 1.d blocked with %q, got %s %q", "GOSPLAN_BLOCKED: which port?", x.Status, x.BlockedReason)
	}
	if x := r.task(t, "1.a"); x.Status != "blocked" || x.BlockedReason != "GOSPLAN_BLOCKED: which port?" {
		nsFail(t, c, "(a) a worker that committed, wrote a result file with status blocked and question \"which port?\", and ended with a plain message: 1.a is %s %q, want blocked %q", x.Status, x.BlockedReason, "GOSPLAN_BLOCKED: which port?")
	}
	if n := len(f.starts("1.a")); n != 1 {
		nsFail(t, c, "(a) 1.a ran %d attempt(s), want 1: a block by the result file is a block", n)
	}
	if n := sql(t, f.db(), "SELECT count(*) FROM attempts WHERE run_id = '"+run+"' AND task_id = '1.a' AND verdict_result IS NOT NULL"); n != "0" {
		nsFail(t, c, "(a) 1.a was verified (%s verdict(s)) though its result file said blocked", n)
	}
	xb := r.task(t, "1.b")
	if xb.Status != "passed" || len(xb.Attempts) != 2 {
		nsFail(t, c, "(b) gave_up on attempt 1, a commit on attempt 2: 1.b is %s with %d attempt(s), want passed with 2", xb.Status, len(xb.Attempts))
	}
	if xb.Attempts[0].Verdict != nil {
		nsFail(t, c, "(b) attempt 1 said gave_up and was verified anyway (%s): the attempt is consumed without a verify", xb.Attempts[0].Verdict.Result)
	}
	if p, _ := nsAPrompt(f, "1.b", "2"); !strings.Contains(p, "gave up: no way") {
		nsFail(t, c, "(b) the retry must run with the failure `gave up: no way`; attempt 2's prompt:\n%s", clip(p))
	}
	if x := r.task(t, "1.c"); x.Status != "passed" {
		nsFail(t, c, "(c) status done in the file and a GOSPLAN_BLOCKED line in the final message: 1.c is %s %q, want passed (the file wins over the marker)", x.Status, x.BlockedReason)
	}
	for _, k := range []struct{ id, what string }{
		{"1.e", "(e) a result file that is not JSON"},
		{"1.h", "(h) a result file with status blocked and an empty question"},
		{"1.i", "(i) a result file of more than 64 KiB"},
	} {
		if x := r.task(t, k.id); x.Status != "passed" {
			nsFail(t, c, "%s must be ignored: %s is %s %q, want passed", k.what, k.id, x.Status, x.BlockedReason)
		}
		if want := "gosplan run: task " + k.id + " attempt 1: result file ignored: "; !strings.Contains(res.stderr, want) {
			nsFail(t, c, "%s: stderr has no line `%s<why>`:\n%s", k.what, want, clip(res.stderr))
		}
	}
	if x := r.task(t, "1.f"); x.Status != "passed" {
		nsFail(t, c, "(f) a symlink at the result path to a valid blocked file must be ignored, not followed: 1.f is %s %q, want passed", x.Status, x.BlockedReason)
	}
	xg := r.task(t, "1.g")
	if xg.Status != "failed" || len(xg.Attempts) != 2 {
		nsFail(t, c, "(g) status done with no commit is still a failed attempt: 1.g is %s with %d attempt(s), want failed with 2", xg.Status, len(xg.Attempts))
	}
	for _, id := range []string{"1.a", "1.b", "1.c", "1.e", "1.f", "1.g", "1.h", "1.i"} {
		if strings.Contains(res.stderr, "task "+id+" attempt") && id != "1.e" && id != "1.h" && id != "1.i" && id != "1.f" {
			nsFail(t, c, "a valid result file of %s was reported on stderr:\n%s", id, clip(res.stderr))
		}
	}
}

// ---------- NS-SEAM-PARK-NOTIFY ----------

// nsACredRun starts the credential-park fixture of
// TestTouchstoneCredentialParkNoAttempt: 1.a launches with a good token,
// the token is then made too short for 2.a, and 1.a ends. It returns with
// the run waiting for a credential.
func nsACredRun(t *testing.T, flags ...string) (*sbFix, *icProc, string, func()) {
	t.Helper()
	f := newSbFix(t, "1.a -> 2.a")
	tok := "ns-credtok-" + icRand(t)
	icCredFile(t, f.home, tok, "ns-refresh", "", time.Now().Add(2*time.Hour))
	f.scenario(map[string][]map[string]any{
		"1.a": {{"op": "sleep", "seconds": 2, "heartbeat": true}, commitStep},
		"2.a": {commitStep},
	})
	p := icStart(t, f.project, f.icEnv(), append([]string{nrBin}, f.args(f.icFlags("token", "none", flags...)...)...)...)
	t.Cleanup(func() { _ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL) })
	gone := func() bool {
		select {
		case <-p.done:
			return true
		default:
			return false
		}
	}
	deadline := time.Now().Add(90 * time.Second)
	for {
		if _, ok := f.find("start", "1.a", "1"); ok {
			break
		}
		if gone() {
			t.Fatalf("infra: gosplan run exited before 1.a started:\n%s", clip(p.se.String()))
		}
		if time.Now().After(deadline) {
			t.Fatalf("infra: 1.a never started")
		}
		time.Sleep(100 * time.Millisecond)
	}
	// --sandbox-token-min-life defaults to 30m; 10m is too short to launch.
	icCredFile(t, f.home, tok, "ns-refresh", "", time.Now().Add(10*time.Minute))
	if !eventually(60*time.Second, func() bool { _, ok := f.find("end", "1.a", "1"); return ok }) {
		t.Fatalf("infra: 1.a never ended")
	}
	fix := func() { icCredFile(t, f.home, tok, "ns-refresh", "", time.Now().Add(2*time.Hour)) }
	return f, p, f.onlyRun(), fix
}

func nsACredParked(lines []map[string]any) []map[string]any {
	var out []map[string]any
	for _, m := range nsAOfKind(lines, "parked") {
		if nsStr(m, "park_kind") == "credential" {
			out = append(out, m)
		}
	}
	return out
}

// TestStaminaSeamParkNotify: a park that has been open for --notify-after
// is notified once (kind parked, the park's kind, reason and until, `gosplan
// status` as the next command), however long it lasts; the run that goes on
// afterwards ends with its run_finished notification; a park shorter than
// --notify-after is never notified.
// Clause: OPERATION_STAMINA/spec.md#NS-SEAM-PARK-NOTIFY
func TestStaminaSeamParkNotify(t *testing.T) {
	const c = "NS-SEAM-PARK-NOTIFY"
	icNeed(t, "bwrap")
	f, p, run, fix := nsACredRun(t, "--sandbox-credential-recheck", "1s", "--notify-after", "3s")
	// One text whether the park event (1.d) or the notifier (1.b) is missing.
	// 30 s bounds --notify-after 3s plus two polls.
	if !eventually(30*time.Second, func() bool { return len(nsACredParked(nsANotify(t, c, f.state, run))) > 0 }) {
		nsFail(t, c, "no notify.jsonl line of kind parked with park_kind credential within 30s of the run waiting for a credential (--notify-after 3s)")
	}
	time.Sleep(4 * time.Second) // four more rechecks of the credential source
	lines := nsANotify(t, c, f.state, run)
	parked := nsACredParked(lines)
	if len(parked) != 1 || len(lines) != 1 {
		nsFail(t, c, "a park is notified once however long it lasts: notify.jsonl has %v, want exactly one parked line", nsAKinds(lines))
	}
	var begin []nsPark
	for _, pk := range nsParksLive(t, f.state, run) {
		if pk.Kind == "credential" && pk.State == "begin" {
			begin = append(begin, pk)
		}
	}
	if len(begin) != 1 {
		nsFail(t, c, "want exactly one park begin event of kind credential (one per park, not one per recheck), got %d", len(begin))
	}
	m := parked[0]
	nsACheckNote(t, c, f.runFix, run, m, 1, "parked")
	if nsStr(m, "status") != "parked" || nsStr(m, "task") != "" {
		nsFail(t, c, "parked: status %q task %q, want parked and no task (a run-level park)", nsStr(m, "status"), nsStr(m, "task"))
	}
	if begin[0].Reason == "" || nsStr(m, "reason") != begin[0].Reason {
		nsFail(t, c, "parked: reason %q, want the park begin event's reason %q", nsStr(m, "reason"), begin[0].Reason)
	}
	if nsStr(m, "deadline") != begin[0].Until {
		nsFail(t, c, "parked: deadline %q, want the park's until %q", nsStr(m, "deadline"), begin[0].Until)
	}
	if n, ok := nsANum(m, "event_seq"); !ok || n != float64(begin[0].Seq) {
		nsFail(t, c, "parked: event_seq %v, want %d (the park begin event)", m["event_seq"], begin[0].Seq)
	}
	if ts, ok := nsATime(nsStr(m, "ts")); !ok || ts.Sub(nsAMustTime(t, begin[0].TS)) < 3*time.Second {
		nsFail(t, c, "parked: written at %q, less than --notify-after 3s after the park began (%s)", nsStr(m, "ts"), begin[0].TS)
	}
	wantNext := []string{"gosplan", "status", "--state-dir", f.state, "--run", run}
	if got := nsAArgv(m["next"]); !slices.Equal(got, wantNext) {
		nsFail(t, c, "parked: next = %q, want %q", got, wantNext)
	}
	fix()
	if res := p.wait(4 * time.Minute); res.timedOut || res.code != 0 {
		nsFail(t, c, "after a usable credential appeared the run must complete (exit 0), got %s", res)
	}
	lines = nsANotify(t, c, f.state, run)
	if !slices.Equal(nsAKinds(lines), []string{"parked", "run_finished"}) || nsStr(lines[1], "status") != "complete" {
		nsFail(t, c, "after the park ended and the run completed notify.jsonl has %v, want [parked run_finished] with status complete", nsAKinds(lines))
	}

	// A park shorter than --notify-after is never notified.
	g, gp, grun, gfix := nsACredRun(t, "--sandbox-credential-recheck", "1s", "--notify-after", "60s")
	time.Sleep(4 * time.Second)
	gfix()
	if res := gp.wait(4 * time.Minute); res.timedOut || res.code != 0 {
		t.Fatalf("control: the second run must complete once the credential is usable, got %s", res)
	}
	short := 0
	for _, pk := range nsParks(t, g.state, grun, "credential") {
		if pk.State == "begin" {
			short++
		}
	}
	if short == 0 {
		t.Fatalf("control: the second run recorded no credential park")
	}
	if k := nsAKinds(nsANotify(t, c, g.state, grun)); !slices.Equal(k, []string{"run_finished"}) {
		nsFail(t, c, "a credential park of about 4s with --notify-after 60s: notify.jsonl has %v, want [run_finished] only", k)
	}
}

// nsParksLive is nsParks("") on a log that may still be written.
func nsParksLive(t *testing.T, state, run string) []nsPark {
	t.Helper()
	var out []nsPark
	for _, ev := range nsAEvents(t, state, run) {
		if ev.Type != "park" {
			continue
		}
		p := nsPark{Seq: ev.Seq, TS: ev.TS, Task: ev.Task}
		if err := json.Unmarshal(ev.Data, &p); err != nil {
			t.Fatalf("infra: park event seq %d: %v", ev.Seq, err)
		}
		out = append(out, p)
	}
	return out
}

// ---------- NS-SEAM-NOTIFY-ANSWER ----------

// TestStaminaSeamNotifyAnswer: the task_blocked notification of a live run
// is enough to answer it: its deadline is the `until` of the task's answer
// park, and its `next` argv with the answer appended unblocks the run,
// which then completes and says so in its last notification.
// Clause: OPERATION_STAMINA/spec.md#NS-SEAM-NOTIFY-ANSWER
func TestStaminaSeamNotifyAnswer(t *testing.T) {
	const c = "NS-SEAM-NOTIFY-ANSWER"
	// One text whether the notifier (1.b) or the answer wait (3.a) is missing.
	const pre = "a blocked task of a live run was not notified with a command that answers it: "
	f := newRunFix(t, "1.a -> 2.a", nil)
	f.scenario(map[string][]map[string]any{"1.a.1": nsABlock("which port?"), "1.a.2": {commitStep}})
	b := f.startBG("--answer-wait", "60s")
	runID := nsARun(t, f)
	nsAMustBlock(t, f, b, runID, "1.a", 1)
	var tb []map[string]any
	deadline := time.Now().Add(20 * time.Second) // a bound on one poll of the notifier
	for len(tb) == 0 && !b.exited() && time.Now().Before(deadline) {
		tb = nsAOfKind(nsANotify(t, c, f.state, runID), "task_blocked")
		time.Sleep(100 * time.Millisecond)
	}
	if held, code := nsAHeld(t, f, b, runID, "1.a", 1); !held {
		nsFail(t, c, pre+"the run ended (exit %d) when 1.a blocked, with --answer-wait 60s", code)
	}
	if len(tb) != 1 || nsStr(tb[0], "task") != "1.a" {
		nsFail(t, c, pre+"notify.jsonl has %d task_blocked line(s) for 1.a within 20s of the block, want 1", len(tb))
	}
	begin := nsAAnswerParks(t, f.state, runID, "1.a", "begin")
	if len(begin) != 1 || begin[0].Until == "" {
		nsFail(t, c, pre+"want one park begin event of kind answer for 1.a with an until, got %+v", begin)
	}
	until, ok1 := nsATime(begin[0].Until)
	dl, ok2 := nsATime(nsStr(tb[0], "deadline"))
	if !ok1 || !ok2 || !dl.Equal(until) {
		nsFail(t, c, pre+"the notification's deadline %q is not the answer park's until %q", nsStr(tb[0], "deadline"), begin[0].Until)
	}
	next := nsAArgv(tb[0]["next"])
	if len(next) < 2 || next[0] != "gosplan" {
		nsFail(t, c, pre+"next = %q, want an argv starting with gosplan", next)
	}
	argv := append(append([]string{nrBin}, next[1:]...), "use 8080")
	res := run(t, time.Minute, f.project, f.env(), argv...)
	if res.timedOut || res.code != 0 {
		nsFail(t, c, pre+"the notification's next with the answer appended (%q): want exit 0, got %s", argv[1:], res)
	}
	code, ok := nsAWaitExit(b, 2*time.Minute)
	if !ok || code != 0 {
		nsFail(t, c, pre+"after it the run must complete (exit 0) within 2m, got exited=%v code=%d", ok, code)
	}
	if p, ok := nsAPrompt(f, "1.a", "2"); !ok || !strings.Contains(p, "use 8080") {
		nsFail(t, c, pre+"1.a's attempt 2 must carry the answer (ran=%v)", ok)
	}
	lines := nsANotify(t, c, f.state, runID)
	if !slices.Equal(nsAKinds(lines), []string{"task_blocked", "run_finished"}) || nsStr(lines[1], "status") != "complete" {
		nsFail(t, c, pre+"notify.jsonl has %v, want [task_blocked run_finished] ending with status complete", nsAKinds(lines))
	}
}

// ---------- NS-SEAM-ANSWER-METRICS ----------

// nsAInterventions reads metrics.interventions of every run from `gosplan
// stats --json`, and the total.
func nsAInterventions(t *testing.T, f *runFix) (map[string]float64, float64) {
	t.Helper()
	res := gosplan(t, f.project, f.env(), "stats", "--state-dir", f.state, "--json")
	st := tcJSON(res)
	if res.code != 0 || st == nil {
		t.Fatalf("infra: gosplan stats --json: %s", res)
	}
	per := map[string]float64{}
	runs, _ := st["runs"].([]any)
	for _, x := range runs {
		mm, _ := x.(map[string]any)
		mt, _ := mm["metrics"].(map[string]any)
		n, ok := nsANum(mt, "interventions")
		if !ok {
			t.Fatalf("infra: gosplan stats --json: run %v has no metrics.interventions", mm["run"])
		}
		per[nsStr(mm, "run")] = n
	}
	total, _ := st["total"].(map[string]any)
	n, ok := nsANum(total, "interventions")
	if !ok {
		t.Fatalf("infra: gosplan stats --json: no total.interventions")
	}
	return per, n
}

// TestStaminaSeamAnswerMetrics: metrics.interventions counts one for every
// answer event of a run. Two answers given on live run A count 2 in A; the
// continuation B that builds on A counts itself and the answer given on the
// ended A, as before; nothing is counted twice.
// Clause: OPERATION_STAMINA/spec.md#NS-SEAM-ANSWER-METRICS
func TestStaminaSeamAnswerMetrics(t *testing.T) {
	const c = "NS-SEAM-ANSWER-METRICS"
	// One text whether the live answer (3.a) or its count (4.a) is missing.
	const pre = "the two answers given on live run A are not 2 interventions of A: "
	f := newRunFix(t, "1.a", nil)
	f.scenario(map[string][]map[string]any{
		"1.a.1": nsABlock("which port?"),
		"1.a.2": nsABlock("which host?"),
		"1.a.3": nsABlock("which user?"),
	})
	b := f.startBG("--answer-wait", "8s", "--max-attempts", "2")
	runA := nsARun(t, f)
	for n, answer := range []string{"use 8080", "the host is db.internal"} {
		if _, ok := nsAWaitBlocked(t, f, b.exited, runA, "1.a", n+1); !ok {
			nsFail(t, c, pre+"the run exited (code %d) before block %d of 1.a", b.cmd.ProcessState.ExitCode(), n+1)
		}
		if held, code := nsAHeld(t, f, b, runA, "1.a", n+1); !held {
			nsFail(t, c, pre+"the run ended (exit %d) at block %d of 1.a, with --answer-wait 8s, before it could be answered", code, n+1)
		}
		if res := nsAUnblock(f, runA, "1.a", answer); res.code != 0 {
			nsFail(t, c, pre+"gosplan unblock on the live run (answer %d): want exit 0, got %s", n+1, res)
		}
	}
	if _, ok := nsAWaitBlocked(t, f, b.exited, runA, "1.a", 3); !ok {
		nsFail(t, c, pre+"the run exited (code %d) before block 3 of 1.a", b.cmd.ProcessState.ExitCode())
	}
	code, ok := nsAWaitExit(b, 2*time.Minute)
	if !ok || code != 1 {
		nsFail(t, c, pre+"the third block was left unanswered, so A must end not passed (exit 1) after its 8s wait, got exited=%v code=%d", ok, code)
	}
	if n := len(nsAAnswers(t, f.state, runA)); n != 2 {
		nsFail(t, c, pre+"run A has %d answer event(s), want 2", n)
	}
	per, _ := nsAInterventions(t, f)
	if per[runA] != 2 {
		nsFail(t, c, pre+"A's metrics.interventions is %v, want 2 (one for every answer event of the run)", per[runA])
	}
	// The ended A is answered the old way and continued.
	if res := nsAUnblock(f, runA, "1.a", "the user is app"); res.code != 0 || !strings.Contains(res.stdout, "recorded for 1.a in run "+runA) {
		nsFail(t, c, "gosplan unblock on the ended run A must do what it did before (exit 0, `recorded for 1.a in run %s`), got %s", runA, res)
	}
	f.scenario(map[string][]map[string]any{"1.a": {commitStep}})
	if res := f.runNR("--continue", runA); res.timedOut || res.code != 0 {
		nsFail(t, c, "gosplan run --continue %s with the answer: want exit 0, got %s", runA, res)
	}
	runB := tcOtherRun(t, f, runA)
	per, total := nsAInterventions(t, f)
	if per[runA] != 2 || per[runB] != 2 || total != 4 {
		nsFail(t, c, "interventions: A %v, B %v, total %v; want A 2 (its two live answers, counted once, in A), B 2 (the continuation and the answer given on the ended A), total 4", per[runA], per[runB], total)
	}
}
