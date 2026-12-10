package reconcile

// The worker's result file (OPERATION_STAMINA): after a worker exits the
// reconciler reads <RunDir>/results/<task>.<attempt>/result.json, the path
// the worker had in $GOSPLAN_RESULT_FILE. It never creates, moves or
// deletes anything under results/.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

const (
	resultSchema = "gosplan.result/v1"
	// maxResultBytes bounds what is read of a result file; a larger file is
	// invalid (it is not a decision input, only a bound).
	maxResultBytes = 64 << 10
)

// workerResult is a valid result file.
type workerResult struct {
	Status   string `json:"status"` // done | blocked | gave_up
	Question string `json:"question"`
	Reason   string `json:"reason"`
}

// readResultFile reads the result file of task's attempt. present is false
// when there is no file; ignored is non-empty when there is one that is not
// valid (the caller falls back to the stream and says why).
func readResultFile(runDir, task string, attempt int) (res workerResult, present bool, ignored string) {
	path := filepath.Join(runDir, "results", fmt.Sprintf("%s.%d", task, attempt), "result.json")
	// O_NOFOLLOW: a symlink at the path is not followed; O_NONBLOCK: a FIFO
	// there does not hang the open.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			return res, false, ""
		case errors.Is(err, syscall.ELOOP):
			return res, true, "not a regular file (a symlink)"
		}
		return res, true, err.Error()
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return res, true, err.Error()
	}
	if !fi.Mode().IsRegular() {
		return res, true, "not a regular file"
	}
	if fi.Size() > maxResultBytes {
		return res, true, fmt.Sprintf("larger than %d KiB", maxResultBytes>>10)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxResultBytes+1))
	if err != nil {
		return res, true, err.Error()
	}
	if len(b) > maxResultBytes {
		return res, true, fmt.Sprintf("larger than %d KiB", maxResultBytes>>10)
	}
	var raw struct {
		Schema string `json:"schema"`
		workerResult
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return res, true, "not JSON: " + err.Error()
	}
	if raw.Schema != resultSchema {
		return res, true, fmt.Sprintf("schema %q, want %q", raw.Schema, resultSchema)
	}
	switch raw.Status {
	case "done", "gave_up":
	case "blocked":
		if raw.Question == "" {
			return res, true, "status blocked with no question"
		}
	default:
		return res, true, fmt.Sprintf("unknown status %q", raw.Status)
	}
	return raw.workerResult, true, ""
}
