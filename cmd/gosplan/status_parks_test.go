package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

func parkedDir(t *testing.T, status string) (string, string) {
	t.Helper()
	dir := statusSeed(t)
	s, err := state.Open(filepath.Join(dir, "gosplan.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	run := "20261028-031500-bbbb"
	if _, err := s.DB().Exec(`UPDATE runs SET status = ? WHERE id = ?`, status, run); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`INSERT INTO events (run_id, task_id, type, data_json, ts) VALUES (?, '', 'park', ?, '2026-10-28T03:50:00Z')`,
		run, `{"kind":"credential","state":"begin","reason":"the access token expires soon","recheck_seconds":1}`); err != nil {
		t.Fatal(err)
	}
	return dir, run
}

func TestStatusShowsOpenParks(t *testing.T) {
	dir, run := parkedDir(t, "running")
	code, out := statusRun(t, "--state-dir", dir, "--run", run)
	if code != 0 || !strings.Contains(out, "parked: credential: the access token expires soon; rechecking every 1s\n") {
		t.Fatalf("exit %d, status text lacks the parked line:\n%s", code, out)
	}
	code, out = statusRun(t, "--state-dir", dir, "--run", run, "--json")
	var r struct {
		Parks []map[string]any `json:"parks"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &r) != nil || len(r.Parks) != 1 ||
		r.Parks[0]["kind"] != "credential" || r.Parks[0]["since"] != "2026-10-28T03:50:00Z" || r.Parks[0]["recheck_seconds"] != 1.0 {
		t.Fatalf("exit %d, parks = %v\n%s", code, r.Parks, out)
	}
}

func TestStatusCompleteRunHasNoParks(t *testing.T) {
	dir, run := parkedDir(t, "complete")
	code, out := statusRun(t, "--state-dir", dir, "--run", run, "--json")
	if code != 0 || !strings.Contains(out, `"parks": []`) {
		t.Fatalf("exit %d, want \"parks\": []:\n%s", code, out)
	}
	if _, text := statusRun(t, "--state-dir", dir, "--run", run); strings.Contains(text, "parked:") {
		t.Fatalf("a complete run shows a parked line:\n%s", text)
	}
}
