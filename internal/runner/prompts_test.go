package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/spec"
)

// promptSpec writes prompts for ids (1.b shares 1.a's content) and returns
// the spec and the run dir.
func promptSpec(t *testing.T) (*spec.Spec, string) {
	t.Helper()
	dir := t.TempDir()
	pdir := filepath.Join(dir, "spec", "prompts")
	if err := os.MkdirAll(pdir, 0o755); err != nil {
		t.Fatal(err)
	}
	sp := &spec.Spec{Dir: filepath.Join(dir, "spec")}
	for _, x := range [][2]string{{"1.a", "same\n"}, {"1.b", "same\n"}, {"2.a", "other\n"}} {
		id, body := x[0], x[1]
		p := filepath.Join(pdir, id+".md")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		sp.Tasks = append(sp.Tasks, spec.Task{ID: id, PromptPath: p})
	}
	return sp, filepath.Join(dir, "runs", "r")
}

func TestPromptSnapshotRoundTrip(t *testing.T) {
	sp, runDir := promptSpec(t)
	if err := snapshotPrompts(runDir, sp); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(promptSnapDir(runDir))
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("snapshot dir: %v %v", fi, err)
	}
	ents, _ := os.ReadDir(promptSnapDir(runDir))
	if len(ents) != 3 { // two distinct contents + index.json
		t.Errorf("snapshot dir has %d entries, want 3", len(ents))
	}
	for _, e := range ents {
		fi, _ := e.Info()
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v, want 0600", e.Name(), fi.Mode().Perm())
		}
	}
	b, _ := os.ReadFile(promptIndexPath(runDir))
	var idx map[string]string
	if err := json.Unmarshal(b, &idx); err != nil {
		t.Fatal(err)
	}
	if idx["1.a"] != sha256Hex([]byte("same\n")) || idx["1.a"] != idx["1.b"] || idx["2.a"] != sha256Hex([]byte("other\n")) {
		t.Errorf("index %v", idx)
	}
	// An edit to the spec dir after the snapshot changes nothing.
	if err := os.WriteFile(sp.Tasks[0].PromptPath, []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tk := range sp.Tasks {
		got, err := snapshotPrompt(runDir, tk.ID)
		if err != nil {
			t.Fatal(err)
		}
		want := "same\n"
		if tk.ID == "2.a" {
			want = "other\n"
		}
		if string(got) != want {
			t.Errorf("%s: snapshot %q, want %q", tk.ID, got, want)
		}
	}
}

func TestPromptSnapshotErrors(t *testing.T) {
	sp, runDir := promptSpec(t)
	if _, err := snapshotPrompt(runDir, "1.a"); err == nil || !strings.Contains(err.Error(), "1.a") || !strings.Contains(err.Error(), "index.json") {
		t.Errorf("no index: %v", err)
	}
	if err := snapshotPrompts(runDir, sp); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshotPrompt(runDir, "9.z"); err == nil || !strings.Contains(err.Error(), "9.z") || !strings.Contains(err.Error(), "no entry") {
		t.Errorf("missing entry: %v", err)
	}
	file := filepath.Join(promptSnapDir(runDir), sha256Hex([]byte("other\n"))+".md")
	if err := os.WriteFile(file, []byte("tampered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshotPrompt(runDir, "2.a"); err == nil || !strings.Contains(err.Error(), "2.a") || !strings.Contains(err.Error(), file) {
		t.Errorf("altered file: %v", err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshotPrompt(runDir, "2.a"); err == nil || !strings.Contains(err.Error(), "2.a") || !strings.Contains(err.Error(), file) {
		t.Errorf("missing file: %v", err)
	}
	// Never a fallback to the spec dir: 1.a's spec file is intact, its
	// snapshot is not.
	if err := os.Remove(filepath.Join(promptSnapDir(runDir), sha256Hex([]byte("same\n"))+".md")); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshotPrompt(runDir, "1.a"); err == nil {
		t.Error("missing snapshot fell back to the spec dir")
	}
}

func TestPromptChangesMessage(t *testing.T) {
	sp, runDir := promptSpec(t)
	if err := snapshotPrompts(runDir, sp); err != nil {
		t.Fatal(err)
	}
	const tail = "the run dispatches only from its snapshot; restore the file, or start a new run or a continuation"
	if got := promptChanges(runDir, sp); got != "the sequence or a sidecar changed; "+tail {
		t.Errorf("no prompt changed: %q", got)
	}
	if err := os.WriteFile(sp.Tasks[0].PromptPath, []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	id := sp.Tasks[0].ID
	want := "prompt changed on disk: " + id + " (snapshot " + sha256Hex([]byte("same\n"))[:12] + ", now " + sha256Hex([]byte("edited\n"))[:12] + "); " + tail
	if got := promptChanges(runDir, sp); got != want {
		t.Errorf("prompt changed:\n got %q\nwant %q", got, want)
	}
}
