package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

// DeliverAnswer: the id format, tmp then new, the modes, and a JSON file
// carrying the keys ReadAnswer reads (the reconciler writes the same keys
// to answers/<task>.json) plus id and forced.
func TestDeliverAnswer(t *testing.T) {
	runDir := t.TempDir()
	at := time.Date(2026, 12, 10, 3, 4, 5, 123456789, time.UTC)
	id, err := DeliverAnswer(runDir, Answer{Task: "1.a", Run: "r1", BlockedReason: "GOSPLAN_BLOCKED: q", Answer: "use 8080", Time: at, Forced: true})
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^20261210T030405\.123456789Z-1\.a-[0-9a-f]{8}$`).MatchString(id) {
		t.Fatalf("id %q", id)
	}
	path := filepath.Join(runDir, "inbox", "new", id+".json")
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file %v %v", fi, err)
	}
	for _, d := range []string{"inbox", "inbox/new", "inbox/tmp"} {
		if fi, err := os.Stat(filepath.Join(runDir, d)); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v", d, fi, err)
		}
	}
	if ents, _ := os.ReadDir(filepath.Join(runDir, "inbox", "tmp")); len(ents) != 0 {
		t.Errorf("inbox/tmp holds %v after the rename", ents)
	}
	if _, err := os.Stat(filepath.Join(runDir, answersDir)); err == nil {
		t.Error("DeliverAnswer wrote answers/")
	}
	// What the reconciler applies is what ReadAnswer reads: copy the file as
	// it does (same JSON) into answers/ and read it back.
	b, _ := os.ReadFile(path)
	if err := os.MkdirAll(filepath.Join(runDir, answersDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(answerPath(runDir, "1.a"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	a, ok, err := ReadAnswer(runDir, "1.a")
	if err != nil || !ok || a.ID != id || a.Run != "r1" || a.BlockedReason != "GOSPLAN_BLOCKED: q" || a.Answer != "use 8080" || !a.Forced || !a.Time.Equal(at) {
		t.Fatalf("ReadAnswer = %+v %v %v", a, ok, err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"id", "task", "run", "blocked_reason", "answer", "time", "forced"} {
		if _, ok := m[k]; !ok {
			t.Errorf("key %q missing from %s", k, b)
		}
	}
	// An unforced answer still has "forced": false; WriteAnswer's file has no id.
	id2, err := DeliverAnswer(runDir, Answer{Task: "1.a", Run: "r1", Answer: "x", Time: at})
	if err != nil || id2 == id {
		t.Fatalf("second id %q %v", id2, err)
	}
	b2, _ := os.ReadFile(filepath.Join(runDir, "inbox", "new", id2+".json"))
	var m2 map[string]any
	_ = json.Unmarshal(b2, &m2)
	if f, ok := m2["forced"].(bool); !ok || f {
		t.Errorf("forced = %v", m2["forced"])
	}
	if err := WriteAnswer(runDir, Answer{Task: "2.a", Run: "r1", Answer: "y", Time: at}); err != nil {
		t.Fatal(err)
	}
	if w, _ := os.ReadFile(answerPath(runDir, "2.a")); regexp.MustCompile(`"id"`).Match(w) {
		t.Errorf("WriteAnswer wrote an id: %s", w)
	}
}
