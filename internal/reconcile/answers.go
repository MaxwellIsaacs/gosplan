package reconcile

// Answers on a live run (OPERATION_STAMINA). `gosplan unblock` on a running
// run drops <RunDir>/inbox/new/<id>.json and never touches the database:
// the reconciler owns it. On every run-key poll applyInbox takes the files
// in name order and applies each exactly once: answers/<task>.json, then one
// transaction (blocked -> pending "answered: <id>", attempts reset, the
// `answer` event, the end of the task's answer park), then the file moves to
// inbox/cur. The `answer` event in the transaction makes a replay exact: a
// file still in new/ whose event exists was applied before a crash and only
// moves.
//
// A blocked task also holds the run open until its deadline (the time of
// its newest task_state event to blocked plus AnswerWaitFor), shown as a
// park of kind answer (answerTick). The park never changes a task's status.
//
// Known limit: an answer to a task blocked with `infrastructure: <n>
// lost/start_failed attempts` resets attempts_used, but that bound counts
// attempt rows (state.CountInfraAttempts) and blocks the task again at its
// next dispatch.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/events"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// inboxAnswer is an inbox file and answers/<task>.json: the JSON of
// runner.Answer (the same keys; this package cannot import runner).
type inboxAnswer struct {
	ID            string    `json:"id,omitempty"`
	Task          string    `json:"task"`
	Run           string    `json:"run"`
	BlockedReason string    `json:"blocked_reason"`
	Answer        string    `json:"answer"`
	Time          time.Time `json:"time"`
	Warnings      []string  `json:"warnings,omitempty"`
	Forced        bool      `json:"forced"`
}

// blockWait is one blocked task's wait for an answer.
type blockWait struct {
	Task     string
	Reason   string // the task's blocked_reason
	Rule     string
	Wait     time.Duration
	Deadline time.Time // the block event's time + Wait; zero when there is no wait
}

// answerWaits computes the wait of every blocked task of snap from the
// event log. A task whose block event cannot be found has no wait.
func (r *Reconciler) answerWaits(ctx context.Context, snap *memState) ([]blockWait, error) {
	var out []blockWait
	for _, t := range snap.rows() {
		if t.Status != core.StatusBlocked {
			continue
		}
		w := blockWait{Task: t.ID, Reason: t.BlockedReason}
		w.Wait, w.Rule = AnswerWaitFor(r.cfg.Night, t.ID, t.BlockedReason)
		if w.Wait > 0 {
			at, ok, err := r.blockedAt(ctx, t.ID)
			if err != nil {
				return nil, err
			}
			if ok {
				w.Deadline = at.Add(w.Wait)
			}
		}
		out = append(out, w)
	}
	return out, nil
}

// blockedAt is the time of the newest task_state event of task whose `to`
// is blocked (the ts column, as state.Transition wrote it).
func (r *Reconciler) blockedAt(ctx context.Context, task string) (time.Time, bool, error) {
	rows, err := r.cfg.Store.DB().QueryContext(ctx,
		`SELECT data_json, ts FROM events WHERE run_id = ? AND task_id = ? AND type = ? ORDER BY id DESC`,
		r.cfg.Run, task, string(events.TaskState))
	if err != nil {
		return time.Time{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var data, ts string
		if err := rows.Scan(&data, &ts); err != nil {
			return time.Time{}, false, err
		}
		var d events.TaskStateData
		if json.Unmarshal([]byte(data), &d) != nil || d.To != core.StatusBlocked {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			return time.Time{}, false, fmt.Errorf("event ts %q: %w", ts, err)
		}
		return at, true, rows.Close()
	}
	return time.Time{}, false, rows.Err()
}

// appliedAnswers is the set of ids of the run's `answer` events.
func (r *Reconciler) appliedAnswers(ctx context.Context) (map[string]bool, error) {
	rows, err := r.cfg.Store.DB().QueryContext(ctx,
		`SELECT data_json FROM events WHERE run_id = ? AND type = ?`, r.cfg.Run, string(events.Answer))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := map[string]bool{}
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var d events.AnswerData
		if json.Unmarshal([]byte(data), &d) == nil {
			ids[d.ID] = true
		}
	}
	return ids, rows.Err()
}

// answerTick is the run key's answer step: apply the inbox, then begin the
// answer park of each blocked task that has a wait still open and end the
// ones whose deadline passed.
func (r *Reconciler) answerTick(ctx context.Context, now time.Time) error {
	if err := r.applyInbox(ctx); err != nil {
		return err
	}
	r.cfg.bst.mu.Lock()
	budgetHalted := r.cfg.bst.halt.Kind != ""
	r.cfg.bst.mu.Unlock()
	if budgetHalted {
		return nil // no halt is delayed by a park
	}
	waits, err := r.answerWaits(ctx, r.snapshot())
	if err != nil {
		return err
	}
	for _, w := range waits {
		if p, open := r.openPark(events.ParkAnswer, w.Task); open {
			if !p.Until.After(now) {
				if err := r.endPark(ctx, events.ParkAnswer, w.Task, "deadline passed"); err != nil {
					return err
				}
			}
			continue
		}
		if w.Wait <= 0 || !w.Deadline.After(now) {
			continue
		}
		if err := r.beginPark(ctx, park{Kind: events.ParkAnswer, Task: w.Task, Reason: firstLine(w.Reason), Until: w.Deadline, Rule: w.Rule}); err != nil {
			return err
		}
	}
	return nil
}

// answerTick and answerPending take the same now, read once per run-key
// poll: with two clock reads a deadline could pass between them, and the
// run would end with the answer park still open (no `end`).
//
// answerPending reports whether some blocked task of snap still has a
// deadline in the future, so the run must not end yet.
func (r *Reconciler) answerPending(ctx context.Context, snap *memState, now time.Time) (bool, error) {
	waits, err := r.answerWaits(ctx, snap)
	if err != nil {
		return false, err
	}
	for _, w := range waits {
		if w.Deadline.After(now) {
			return true, nil
		}
	}
	return false, nil
}

// applyInbox applies inbox/new/*.json in name order.
func (r *Reconciler) applyInbox(ctx context.Context) error {
	inbox := filepath.Join(r.cfg.RunDir, "inbox")
	ents, err := os.ReadDir(filepath.Join(inbox, "new"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var applied map[string]bool
	for _, e := range ents { // ReadDir sorts by name
		name := e.Name()
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || e.IsDir() {
			continue
		}
		path := filepath.Join(inbox, "new", name)
		b, err := os.ReadFile(path)
		if err != nil {
			if err := r.rejectAnswer(inbox, id, "unreadable: "+err.Error()); err != nil {
				return err
			}
			continue
		}
		var a inboxAnswer
		snap := r.snapshot()
		var why string
		switch {
		case json.Unmarshal(b, &a) != nil:
			why = "not a JSON answer"
		case a.ID != id:
			why = fmt.Sprintf("id %q is not the file name %q", a.ID, id)
		case a.Run != r.cfg.Run:
			why = fmt.Sprintf("run %q is not this run (%s)", a.Run, r.cfg.Run)
		case snap.tasks[a.Task] == nil:
			why = fmt.Sprintf("task %q is not a task of this run", a.Task)
		case strings.TrimSpace(a.Answer) == "":
			why = "the answer is empty"
		}
		if why != "" {
			if err := r.rejectAnswer(inbox, id, why); err != nil {
				return err
			}
			continue
		}
		if applied == nil {
			if applied, err = r.appliedAnswers(ctx); err != nil {
				return err
			}
		}
		if applied[id] {
			// Applied before a crash: only the move is left.
			if err := moveInbox(inbox, "new", "cur", id); err != nil {
				return err
			}
			continue
		}
		row := snap.tasks[a.Task]
		if row.Status != core.StatusBlocked {
			if err := r.rejectAnswer(inbox, id, fmt.Sprintf("task %s is %s, not blocked", a.Task, row.Status)); err != nil {
				return err
			}
			continue
		}
		if a.BlockedReason == "" {
			a.BlockedReason = row.BlockedReason
		}
		done, err := r.applyAnswer(ctx, inbox, a, b)
		if err != nil {
			return err
		}
		if done {
			applied[id] = true
		}
	}
	return nil
}

// applyAnswer is steps 4 of the inbox contract. done is false when the
// task was no longer blocked (the file stays for the next poll to reject).
func (r *Reconciler) applyAnswer(ctx context.Context, inbox string, a inboxAnswer, raw []byte) (done bool, err error) {
	if err := writeAnswerFile(r.cfg.RunDir, a); err != nil {
		return false, err
	}
	sum := sha256.Sum256(raw)
	t := r.parks
	t.op.Lock()
	defer t.op.Unlock()
	pk, parked := r.openPark(events.ParkAnswer, a.Task)
	why := "answered: " + a.ID
	err = r.apply(ctx, func(x *txn) error {
		if err := x.transition(a.Task, core.StatusBlocked, core.StatusPending, why); err != nil {
			return err
		}
		zero, empty := 0, ""
		var noBackoff *time.Time
		if err := x.update(a.Task, state.TaskUpdate{BlockedReason: &empty, AttemptsUsed: &zero, VerifyErrors: &zero, NotBefore: &noBackoff}); err != nil {
			return err
		}
		if err := state.AppendEvent(x.tx, x.now, r.cfg.Run, a.Task, events.Answer,
			events.AnswerData{ID: a.ID, SHA256: hex.EncodeToString(sum[:]), Forced: a.Forced}); err != nil {
			return err
		}
		if parked {
			return appendParkEvent(x.tx, x.now, r.cfg.Run, pk, events.ParkEnd, why)
		}
		return nil
	})
	if errors.Is(err, core.ErrConflict) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Committed: the park is closed in memory before anything can fail, so
	// no later poll writes a second end.
	t.mu.Lock()
	delete(t.open, parkKey{events.ParkAnswer, a.Task})
	t.mu.Unlock()
	r.queue.Add(taskKey(a.Task))
	if err := moveInbox(inbox, "new", "cur", a.ID); err != nil {
		return true, err
	}
	return true, r.afterStep(ctx)
}

// writeAnswerFile writes answers/<task>.json in the layout runner.ReadAnswer
// reads, replacing an earlier one.
func writeAnswerFile(runDir string, a inboxAnswer) error {
	dir := filepath.Join(runDir, "answers")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+a.Task+".*.tmp")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, a.Task+".json")); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

func moveInbox(inbox, from, to, id string) error {
	if err := os.MkdirAll(filepath.Join(inbox, to), 0o700); err != nil {
		return err
	}
	return os.Rename(filepath.Join(inbox, from, id+".json"), filepath.Join(inbox, to, id+".json"))
}

// rejectAnswer moves inbox/new/<id>.json to inbox/rejected/ and writes why
// beside it as <id>.reason.
func (r *Reconciler) rejectAnswer(inbox, id, why string) error {
	if err := moveInbox(inbox, "new", "rejected", id); err != nil {
		return err
	}
	fmt.Fprintf(r.parkStderr(), "gosplan run: inbox answer %s rejected: %s\n", id, why)
	return os.WriteFile(filepath.Join(inbox, "rejected", id+".reason"), []byte(why+"\n"), 0o600)
}
