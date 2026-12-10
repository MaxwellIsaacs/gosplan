package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/spec"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

const liveRun = "20261210-000000-live"

// liveFix is a state dir with a run whose row says status, 1.a blocked and
// 2.a pending behind it.
type liveFix struct {
	dir, db string
}

func newLiveFix(t *testing.T, status string) *liveFix {
	t.Helper()
	dir := t.TempDir()
	db := filepath.Join(dir, "gosplan.db")
	s, err := state.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	sp := &spec.Spec{Dir: filepath.Join(dir, "spec"), ContentSHA256: "x", Tasks: []spec.Task{
		{ID: "1.a", Tier: 1, DepsSource: "tiers"}, {ID: "2.a", Tier: 2, Deps: []string{"1.a"}, DepsSource: "tiers"}}}
	if err := s.ImportRun(context.Background(), liveRun, filepath.Join(dir, "project"), "0000000000000000000000000000000000000000", sp); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE tasks SET status = 'blocked', blocked_reason = 'GOSPLAN_BLOCKED: which port?' WHERE id = '1.a'`,
		`UPDATE runs SET status = '` + status + `'`,
	} {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return &liveFix{dir: dir, db: db}
}

// unblock runs cmdUnblock in-process and returns its exit code and output.
func (f *liveFix) unblock(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	oo, oe := os.Stdout, os.Stderr
	ro, wo, _ := os.Pipe()
	re, we, _ := os.Pipe()
	os.Stdout, os.Stderr = wo, we
	code = cmdUnblock(append([]string{"--state-dir", f.dir, "--run", liveRun}, args...))
	os.Stdout, os.Stderr = oo, oe
	wo.Close()
	we.Close()
	var bo, be bytes.Buffer
	_, _ = io.Copy(&bo, ro)
	_, _ = io.Copy(&be, re)
	return code, bo.String(), be.String()
}

func (f *liveFix) inbox(t *testing.T, sub string) []string {
	ents, _ := os.ReadDir(filepath.Join(f.dir, "runs", liveRun, "inbox", sub))
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// A live run's blocked task takes the answer into inbox/new; the database
// and answers/ are not written.
func TestUnblockLiveDelivers(t *testing.T) {
	f := newLiveFix(t, "running")
	before, _ := os.ReadFile(f.db)
	code, out, errOut := f.unblock(t, "--task", "1.a", "--answer", "use 8080")
	m := regexp.MustCompile(`^gosplan unblock: delivered to run ` + liveRun + ` for 1\.a \((\d{8}T\d{6}\.\d{9}Z-1\.a-[0-9a-f]{8})\)\n$`).FindStringSubmatch(out)
	if code != exitPass || m == nil || strings.Contains(out, "next:") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if after, _ := os.ReadFile(f.db); !bytes.Equal(before, after) {
		t.Error("gosplan.db changed")
	}
	if _, err := os.Stat(filepath.Join(f.dir, "runs", liveRun, "answers")); err == nil {
		t.Error("a live delivery wrote answers/")
	}
	if got := f.inbox(t, "new"); len(got) != 1 || got[0] != m[1]+".json" {
		t.Fatalf("inbox/new = %v", got)
	}
	b, _ := os.ReadFile(filepath.Join(f.dir, "runs", liveRun, "inbox", "new", m[1]+".json"))
	var file map[string]any
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	if file["id"] != m[1] || file["task"] != "1.a" || file["run"] != liveRun || file["answer"] != "use 8080" ||
		file["blocked_reason"] != "GOSPLAN_BLOCKED: which port?" {
		t.Errorf("file %s", b)
	}
	if forced, ok := file["forced"].(bool); !ok || forced {
		t.Errorf("forced = %v, want a JSON false", file["forced"])
	}
}

// A task that is not blocked takes no answer from a live run, and nothing
// reaches the inbox.
func TestUnblockLiveRefusesNotBlocked(t *testing.T) {
	f := newLiveFix(t, "running")
	code, _, errOut := f.unblock(t, "--task", "2.a", "--answer", "x")
	if code != exitError || !strings.Contains(errOut, "task 2.a is pending in run "+liveRun+"; only a blocked task of a live run takes an answer") {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if got := f.inbox(t, "new"); len(got) != 0 {
		t.Errorf("inbox/new = %v", got)
	}
}

// A halted run still gets today's answers/<task>.json and the --continue line.
func TestUnblockHaltedRunUnchanged(t *testing.T) {
	f := newLiveFix(t, "halted")
	code, out, errOut := f.unblock(t, "--task", "1.a", "--answer", "use 8080")
	if code != exitPass || !strings.Contains(out, "recorded for 1.a in run "+liveRun) || !strings.Contains(out, "--continue "+liveRun) {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	b, err := os.ReadFile(filepath.Join(f.dir, "runs", liveRun, "answers", "1.a.json"))
	if err != nil || strings.Contains(string(b), `"id"`) {
		t.Errorf("answers/1.a.json %s (%v): want no id", b, err)
	}
	if got := f.inbox(t, "new"); len(got) != 0 {
		t.Errorf("inbox/new = %v", got)
	}
}

// A complete run refuses.
func TestUnblockCompleteRunRefuses(t *testing.T) {
	f := newLiveFix(t, "complete")
	if code, _, errOut := f.unblock(t, "--task", "1.a", "--answer", "x"); code != exitError || !strings.Contains(errOut, "is complete") {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
}
