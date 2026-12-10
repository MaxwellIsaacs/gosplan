package runner

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// answersDir holds the operator's answers to blocked tasks, one file per
// task: <run>/answers/<task>.json. `gosplan unblock` writes them into an
// ended run; a continuation run copies the ones for its tasks into its own
// run dir when it is created, and every launch of those tasks reads them
// from there, so a resume of the continuation builds the same prompt.
//
// Like the spec dir, the state dir is writable by workers until D7
// (docs/trust-until-d7.md): an answer is prompt text, never a verdict.
const answersDir = "answers"

// Answer is the operator's reply to a task's GOSPLAN_BLOCKED reason (or to
// its last failure).
type Answer struct {
	Task          string    `json:"task"`
	Run           string    `json:"run"`            // the run the task blocked in
	BlockedReason string    `json:"blocked_reason"` // what the worker said, as recorded
	Answer        string    `json:"answer"`
	Time          time.Time `json:"time"`
	// Warnings are the paths the answer names that the task's gates would
	// reject, recorded when the operator passed --force past the check.
	Warnings []string `json:"warnings,omitempty"`
	// ID and Forced are set on an answer delivered to a live run's inbox
	// (DeliverAnswer): ID is the inbox file's name without .json, Forced
	// whether --force let it past the path gate. An answer written by
	// WriteAnswer for an ended run has no ID.
	ID     string `json:"id,omitempty"`
	Forced bool   `json:"forced"`
}

// DeliverAnswer drops a for the live run in runDir into its inbox: written
// to inbox/tmp/<id>.json (0600, directories 0700), then renamed to
// inbox/new/<id>.json, where the run's reconciler picks it up. It returns
// the id: <UTC time 20060102T150405.000000000Z>-<task>-<8 hex>. It never
// touches the database or answers/.
func DeliverAnswer(runDir string, a Answer) (string, error) {
	var rnd [4]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", err
	}
	a.ID = a.Time.UTC().Format("20060102T150405.000000000Z") + "-" + a.Task + "-" + hex.EncodeToString(rnd[:])
	inbox := filepath.Join(runDir, "inbox")
	for _, d := range []string{"tmp", "new"} {
		if err := os.MkdirAll(filepath.Join(inbox, d), 0o700); err != nil {
			return "", err
		}
	}
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return "", err
	}
	tmp := filepath.Join(inbox, "tmp", a.ID+".json")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, filepath.Join(inbox, "new", a.ID+".json")); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return a.ID, nil
}

func answerPath(runDir, task string) string {
	return filepath.Join(runDir, answersDir, task+".json")
}

// WriteAnswer stores a, replacing an earlier answer for the same task.
// The file is written to a temp name and renamed, 0600 in a 0700 dir.
func WriteAnswer(runDir string, a Answer) error {
	dir := filepath.Join(runDir, answersDir)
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
	if err := os.Rename(tmp.Name(), answerPath(runDir, a.Task)); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// ReadAnswer returns the answer for task in runDir, or ok=false if there is
// none.
func ReadAnswer(runDir, task string) (a Answer, ok bool, err error) {
	b, err := os.ReadFile(answerPath(runDir, task))
	if errors.Is(err, os.ErrNotExist) {
		return Answer{}, false, nil
	}
	if err != nil {
		return Answer{}, false, err
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return Answer{}, false, fmt.Errorf("%s: %w", answerPath(runDir, task), err)
	}
	return a, true, nil
}

// freshAnswers returns the tasks of tasks whose answer in runDir was given
// on run itself after it ended (Answer.Run == run, no ID), not carried in
// from an earlier run and not applied while the run was live. Never nil.
func freshAnswers(runDir, run string, tasks []string) ([]string, error) {
	got := []string{}
	for _, id := range tasks {
		a, ok, err := ReadAnswer(runDir, id)
		if err != nil {
			return nil, err
		}
		// An answer with an id was given on the live run and is counted
		// there, as its `answer` event; only one written by `gosplan
		// unblock` on the ended run is the continuation's to count.
		if ok && a.Run == run && a.ID == "" {
			got = append(got, id)
		}
	}
	return got, nil
}

// copyAnswers copies the answers for tasks from one run dir to another and
// returns the tasks that had one.
func copyAnswers(from, to string, tasks []string) ([]string, error) {
	var got []string
	for _, id := range tasks {
		a, ok, err := ReadAnswer(from, id)
		if err != nil {
			return got, err
		}
		if !ok {
			continue
		}
		if err := WriteAnswer(to, a); err != nil {
			return got, err
		}
		got = append(got, id)
	}
	return got, nil
}
