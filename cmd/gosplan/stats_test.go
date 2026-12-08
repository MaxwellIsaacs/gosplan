package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// statsSeed creates a state dir with two runs: run 1 blocked on 1.a, run 2
// a continuation of it carrying the operator's answer, where 1.a passed.
func statsSeed(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	s, err := state.Open(filepath.Join(dir, "gosplan.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB().Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO specs (dir, content_sha256, imported_at) VALUES ('/spec', 'x', '2026-10-27T00:00:00Z')`)
	for _, r := range []struct{ id, at, runStatus, status, blocked, verdict string }{
		{"20261027-000000-aaaa", "2026-10-27T00:00:00Z", "halted", "blocked", "which port?", ""},
		{"20261028-000000-bbbb", "2026-10-28T00:00:00Z", "complete", "passed", "", "pass"},
	} {
		exec(`INSERT INTO runs (id, spec_id, project, base_sha, status, started_at) VALUES (?, 1, '/p', 'deadbeef', ?, ?)`, r.id, r.runStatus, r.at)
		exec(`INSERT INTO tasks (run_id, id, tier, prompt_path, status, deps_source) VALUES (?, '1.a', 1, '/p', ?, 'tiers')`, r.id, r.status)
		exec(`INSERT INTO attempts (run_id, task_id, n, session_id, model, started_at, outcome, exit_code, usage_json, blocked_request, verdict_result)
			VALUES (?, '1.a', 1, 's', 'sonnet', ?, 'exited', 0, '{"input":7,"output":3,"cache_read":0,"cache_create":0}', ?, ?)`,
			r.id, r.at, r.blocked, nullIfEmpty(r.verdict))
	}
	second := filepath.Join(dir, "runs", "20261028-000000-bbbb")
	if err := os.MkdirAll(filepath.Join(second, "answers"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(second, "subset.json"), []byte(`{"on_run":"20261027-000000-aaaa","only":["1.a"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(second, "answers", "1.a.json"), []byte(`{"task":"1.a","run":"20261027-000000-aaaa","answer":"8080"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func statsRun(t *testing.T, args ...string) (int, string) {
	t.Helper()
	old := os.Stdout
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = wr
	done := make(chan string)
	go func() {
		var buf bytes.Buffer
		io.Copy(&buf, rd)
		done <- buf.String()
	}()
	code := cmdStats(args)
	wr.Close()
	os.Stdout = old
	return code, <-done
}

func TestStatsJSON(t *testing.T) {
	dir := statsSeed(t)
	code, out := statsRun(t, "--state-dir", dir, "--json")
	if code != exitPass {
		t.Fatalf("exit %d", code)
	}
	var st struct {
		Schema string `json:"schema"`
		Runs   []struct {
			Run     string         `json:"run"`
			Status  string         `json:"status"`
			Metrics map[string]any `json:"metrics"`
		} `json:"runs"`
		Total map[string]any `json:"total"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if st.Schema != "gosplan.stats/v1" || len(st.Runs) != 2 || st.Runs[0].Run != "20261027-000000-aaaa" {
		t.Fatalf("stats: %+v", st)
	}
	if st.Runs[0].Metrics["interventions"] != 0.0 || st.Runs[1].Metrics["interventions"] != 2.0 {
		t.Errorf("interventions: %v / %v", st.Runs[0].Metrics["interventions"], st.Runs[1].Metrics["interventions"])
	}
	if st.Runs[0].Metrics["false_claim_rate"] != nil {
		t.Errorf("run 1 false_claim_rate = %v, want null (nothing verified)", st.Runs[0].Metrics["false_claim_rate"])
	}
	for k, w := range map[string]float64{"attempts": 2, "passed_attempts": 1, "interventions": 2, "false_claims": 0} {
		if st.Total[k] != w {
			t.Errorf("total %s = %v, want %v", k, st.Total[k], w)
		}
	}
}

func TestStatsText(t *testing.T) {
	dir := statsSeed(t)
	code, out := statsRun(t, "--state-dir", dir)
	if code != exitPass {
		t.Fatalf("exit %d", code)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 {
		t.Fatalf("want header, 2 runs, total; got:\n%s", out)
	}
	if !strings.HasPrefix(lines[1], "20261027-000000-aaaa") || !strings.HasPrefix(lines[3], "total") {
		t.Fatalf("rows:\n%s", out)
	}
	// Run 2: one passed task, no waste; first attempt passed.
	if !strings.Contains(lines[2], "100.0%") || !strings.Contains(lines[2], "0.0") {
		t.Errorf("run 2 row: %q", lines[2])
	}
	// Total: the blocked attempt's 7/3 tokens over one passed task.
	if !strings.Contains(lines[3], "7.0") || !strings.Contains(lines[3], "3.0") || !strings.Contains(lines[3], "50.0%") {
		t.Errorf("total row: %q", lines[3])
	}
}

func TestStatsMissingStateDir(t *testing.T) {
	code, _ := statsRun(t, "--state-dir", filepath.Join(t.TempDir(), "nope"))
	if code != exitError {
		t.Fatalf("exit %d, want %d", code, exitError)
	}
}
