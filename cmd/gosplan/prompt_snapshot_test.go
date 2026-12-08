package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// A resume of a run whose spec changed is refused (exit 2) and says what
// changed: a sidecar edit names no prompt, a prompt edit names the task and
// both hashes. A run without a prompt snapshot (created before snapshots)
// gets one on resume once its spec is back to the imported bytes.
func TestPromptSnapshotResume(t *testing.T) {
	f := newAdvFix(t, "1.a", "1.a")
	cmd := f.start(nil, "ADV_MODE=hang")
	f.waitSQL("SELECT count(*) FROM leases WHERE pid IS NOT NULL", "1")
	pgid, _ := strconv.Atoi(f.sql("SELECT pgid FROM leases"))
	f.crash(cmd)
	t.Cleanup(func() {
		if pgid > 0 {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		}
	})
	run := f.runID()
	runDir := filepath.Join(f.state, "runs", run)
	index := filepath.Join(runDir, "prompts", "index.json")
	if fi, err := os.Stat(index); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("new run: prompt index %v (err %v), want mode 0600", fi, err)
	}
	if fi, err := os.Stat(filepath.Dir(index)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("new run: prompt snapshot dir %v (err %v), want mode 0700", fi, err)
	}

	sidecar := filepath.Join(f.spec, "prompts", "1.a.task.toml")
	prompt := filepath.Join(f.spec, "prompts", "1.a.md")
	origSidecar, _ := os.ReadFile(sidecar)
	origPrompt, _ := os.ReadFile(prompt)

	if err := os.WriteFile(sidecar, append(append([]byte{}, origSidecar...), "# edited\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	res := f.runArgs([]string{"--run", run}, "ADV_MODE=happy")
	if res.code != 2 || !strings.Contains(res.stderr, "the sequence or a sidecar changed") ||
		strings.Contains(res.stderr, "prompt changed on disk") ||
		!strings.Contains(res.stderr, "the run dispatches only from its snapshot; restore the file, or start a new run or a continuation") {
		t.Fatalf("resume after a sidecar edit: want exit 2 naming a sequence or sidecar change, got %d\n%s", res.code, res.stderr)
	}
	if err := os.WriteFile(sidecar, origSidecar, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(prompt, []byte("# task 1.a\nedited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = f.runArgs([]string{"--run", run}, "ADV_MODE=happy")
	if res.code != 2 || !strings.Contains(res.stderr, "spec changed since import") || !strings.Contains(res.stderr, "prompt changed on disk: 1.a (snapshot ") {
		t.Fatalf("resume after a prompt edit: want exit 2 naming prompt 1.a, got %d\n%s", res.code, res.stderr)
	}
	if err := os.WriteFile(prompt, origPrompt, 0o644); err != nil {
		t.Fatal(err)
	}

	// A run created before snapshots has none.
	if err := os.RemoveAll(filepath.Dir(index)); err != nil {
		t.Fatal(err)
	}
	res = f.runArgs([]string{"--run", run}, "ADV_MODE=happy")
	if res.code != 0 {
		t.Fatalf("resume of a legacy run: want exit 0, got %d\n%s", res.code, res.stderr)
	}
	if want := "gosplan run: run " + run + ": prompts snapshotted on resume (created before snapshots)"; !strings.Contains(res.stderr, want) {
		t.Errorf("stderr lacks %q:\n%s", want, res.stderr)
	}
	if _, err := os.Stat(index); err != nil {
		t.Errorf("legacy resume wrote no snapshot: %v", err)
	}
}
