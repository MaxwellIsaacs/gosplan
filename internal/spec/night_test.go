package spec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSidecarEffortAndAnswerWait: the two sidecar keys OPERATION_STAMINA
// adds are read, validated at load, and absent by default.
func TestSidecarEffortAndAnswerWait(t *testing.T) {
	write := func(body string) string {
		p := filepath.Join(t.TempDir(), "1.a.task.toml")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	sc, ok, err := ReadSidecar(write("deps = []\neffort = \"xhigh\"\nanswer_wait = \"90m\"\n"))
	if err != nil || !ok {
		t.Fatalf("ReadSidecar: ok=%v err=%v", ok, err)
	}
	if sc.Effort != "xhigh" || !sc.HasAnswerWait || sc.AnswerWait != 90*time.Minute || len(sc.Unknown) != 0 {
		t.Fatalf("got effort=%q answer_wait=%v (has=%v) unknown=%v", sc.Effort, sc.AnswerWait, sc.HasAnswerWait, sc.Unknown)
	}
	sc, _, err = ReadSidecar(write("answer_wait = \"0s\"\n"))
	if err != nil || !sc.HasAnswerWait || sc.AnswerWait != 0 {
		t.Fatalf("answer_wait = \"0s\" is an explicit no-wait: has=%v wait=%v err=%v", sc.HasAnswerWait, sc.AnswerWait, err)
	}
	sc, _, err = ReadSidecar(write("deps = []\n"))
	if err != nil || sc.Effort != "" || sc.HasAnswerWait {
		t.Fatalf("absent keys: effort=%q has=%v err=%v", sc.Effort, sc.HasAnswerWait, err)
	}
	for body, want := range map[string]string{
		"effort = \"extreme\"\n":   "effort must be one of low, medium, high, xhigh, max",
		"effort = \"\"\n":          "effort must be one of",
		"answer_wait = \"soon\"\n": "answer_wait must be a duration",
		"answer_wait = \"-1h\"\n":  "answer_wait must be a duration",
	} {
		if _, _, err := ReadSidecar(write(body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: want an error containing %q, got %v", body, want, err)
		}
	}
}
