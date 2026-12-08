package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/MaxwellIsaacs/gosplan/internal/spec"
)

// The prompt snapshot of a run: every task's prompt file as it was when the
// run was created, in <runDir>/prompts/<sha256>.md (one file per distinct
// content), and <runDir>/prompts/index.json mapping each task id to the
// sha256 of its prompt. Workers get their prompt from the snapshot only, so
// an edit to the spec dir mid-run (by a worker or anyone) does not change
// what later attempts get.
const (
	promptSnapshotDir = "prompts"
	promptIndexFile   = "index.json"
)

func promptSnapDir(runDir string) string { return filepath.Join(runDir, promptSnapshotDir) }

func promptIndexPath(runDir string) string {
	return filepath.Join(promptSnapDir(runDir), promptIndexFile)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// writeSnapshotFile writes b to path with mode 0600 through a temp file and a
// rename, so a reader never sees a partial file.
func writeSnapshotFile(path string, b []byte) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(name)
		}
	}()
	if err = tmp.Chmod(0o600); err == nil {
		if _, err = tmp.Write(b); err == nil {
			err = tmp.Sync()
		}
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, path)
}

// snapshotPrompts writes the prompt snapshot of sp's tasks under runDir.
// The index is written last: a run with an index has every file it names.
func snapshotPrompts(runDir string, sp *spec.Spec) error {
	dir := promptSnapDir(runDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("prompt snapshot: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("prompt snapshot: %w", err)
	}
	index := map[string]string{}
	written := map[string]bool{}
	for _, t := range sp.Tasks {
		b, err := os.ReadFile(t.PromptPath)
		if err != nil {
			return fmt.Errorf("prompt snapshot: task %s: %w", t.ID, err)
		}
		sum := sha256Hex(b)
		index[t.ID] = sum
		if written[sum] {
			continue
		}
		if err := writeSnapshotFile(filepath.Join(dir, sum+".md"), b); err != nil {
			return fmt.Errorf("prompt snapshot: task %s: %w", t.ID, err)
		}
		written[sum] = true
	}
	b, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return fmt.Errorf("prompt snapshot: %w", err)
	}
	if err := writeSnapshotFile(promptIndexPath(runDir), append(b, '\n')); err != nil {
		return fmt.Errorf("prompt snapshot: %w", err)
	}
	return nil
}

// readPromptIndex reads the snapshot index; ok is false when the run has
// none (created before snapshots).
func readPromptIndex(runDir string) (index map[string]string, ok bool, err error) {
	b, err := os.ReadFile(promptIndexPath(runDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("prompt snapshot: %w", err)
	}
	if err := json.Unmarshal(b, &index); err != nil {
		return nil, false, fmt.Errorf("prompt snapshot: %s: %w", promptIndexPath(runDir), err)
	}
	return index, true, nil
}

// snapshotPrompt returns task's prompt bytes from the snapshot, checked
// against the hash that names them. It never falls back to the spec dir: a
// missing index or entry, a missing file or a mismatch is an error naming
// the task and the file.
func snapshotPrompt(runDir, task string) ([]byte, error) {
	index, ok, err := readPromptIndex(runDir)
	if err != nil {
		return nil, fmt.Errorf("task %s: %w", task, err)
	}
	if !ok {
		return nil, fmt.Errorf("prompt snapshot: task %s: no index %s", task, promptIndexPath(runDir))
	}
	sum, ok := index[task]
	if !ok || sum == "" {
		return nil, fmt.Errorf("prompt snapshot: task %s: no entry in %s", task, promptIndexPath(runDir))
	}
	path := filepath.Join(promptSnapDir(runDir), filepath.Base(sum)+".md")
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("prompt snapshot: task %s: %w", task, err)
	}
	if got := sha256Hex(b); got != sum {
		return nil, fmt.Errorf("prompt snapshot: task %s: %s hashes to %s, not its name", task, path, got)
	}
	return b, nil
}

// promptChanges explains a resume refused because the spec hash changed:
// each task whose current prompt file differs from its snapshot, else that
// the sequence or a sidecar changed; then what the operator can do.
func promptChanges(runDir string, sp *spec.Spec) string {
	var parts []string
	index, ok, err := readPromptIndex(runDir)
	switch {
	case err != nil:
		parts = append(parts, err.Error())
	case !ok:
		parts = append(parts, "the run has no prompt snapshot (created before snapshots), so which file changed is not known")
	default:
		for _, t := range sp.Tasks {
			snap, ok := index[t.ID]
			if !ok {
				continue // a task new to the sequence: the sequence changed
			}
			now := "unreadable"
			if b, err := os.ReadFile(t.PromptPath); err == nil {
				now = short(sha256Hex(b))
			}
			if now != short(snap) {
				parts = append(parts, fmt.Sprintf("prompt changed on disk: %s (snapshot %s, now %s)", t.ID, short(snap), now))
			}
		}
		if len(parts) == 0 {
			parts = append(parts, "the sequence or a sidecar changed")
		}
	}
	parts = append(parts, "the run dispatches only from its snapshot; restore the file, or start a new run or a continuation")
	return strings.Join(parts, "; ")
}
