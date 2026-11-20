package reconcile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// TestPromptWithAnswer: the operator's answer sits after the preamble and
// before the failure summary and the task text, on every attempt; with no
// answer the prompt is exactly DefaultPrompt's.
func TestPromptWithAnswer(t *testing.T) {
	p := filepath.Join(t.TempDir(), "2.b.md")
	if err := os.WriteFile(p, []byte("Do the thing.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	row := state.TaskRow{ID: "2.b", PromptPath: p}

	plain, err := DefaultPrompt(row, 2, "verify failed")
	if err != nil {
		t.Fatal(err)
	}
	same, err := PromptWithAnswer(row, 2, "verify failed", "ignored without an answer", "")
	if err != nil || same != plain {
		t.Fatalf("no answer should give DefaultPrompt's text: %v\n%q\n%q", err, same, plain)
	}

	got, err := PromptWithAnswer(row, 2, "verify failed", "GOSPLAN_BLOCKED: which port?", "Use 8830.\n")
	if err != nil {
		t.Fatal(err)
	}
	iPre := strings.Index(got, "Rules:")
	iAns := strings.Index(got, answerHeader)
	iWhy := strings.Index(got, "which port?")
	iUse := strings.Index(got, "Use 8830.")
	iFail := strings.Index(got, failureHeader)
	iTask := strings.Index(got, "Do the thing.")
	if !(iPre >= 0 && iPre < iAns && iAns < iWhy && iWhy < iUse && iUse < iFail && iFail < iTask) {
		t.Fatalf("sections out of order (pre %d, answer %d, reason %d, text %d, failure %d, task %d):\n%s",
			iPre, iAns, iWhy, iUse, iFail, iTask, got)
	}

	first, err := PromptWithAnswer(row, 1, "", "", "Use 8830.")
	if err != nil || !strings.Contains(first, "Use 8830.") || strings.Contains(first, failureHeader) {
		t.Fatalf("attempt 1 with an answer: %v\n%s", err, first)
	}
}
