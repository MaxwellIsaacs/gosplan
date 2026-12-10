package report

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

func seedParks(t *testing.T, status string) string {
	t.Helper()
	path := seed(t, "")
	s, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mustExec(t, s, `UPDATE runs SET status = ? WHERE id = ?`, status, run)
	ins := func(task, data, ts string) {
		mustExec(t, s, `INSERT INTO events (run_id, task_id, type, data_json, ts) VALUES (?, ?, 'park', ?, ?)`, run, task, data, ts)
	}
	ins("", `{"kind":"disk","state":"begin","reason":"1.0 GB free","recheck_seconds":2}`, "2026-10-28T03:50:00Z")
	ins("", `{"kind":"infrastructure","state":"begin","reason":"a","until":"2026-10-28T03:51:00Z"}`, "2026-10-28T03:50:30Z")
	ins("", `{"kind":"infrastructure","state":"end","reason":"backoff over"}`, "2026-10-28T03:51:00Z")
	ins("", `{"kind":"infrastructure","state":"begin","reason":"b","until":"2026-10-28T03:52:00Z","recheck_seconds":60}`, "2026-10-28T03:51:01Z")
	ins("1.a", `{"kind":"answer","state":"begin","reason":"waiting for the answer","until":"2026-10-28T15:00:00Z","rule":"default"}`, "2026-10-28T03:51:30Z")
	return path
}

func TestParksBuildRunningAndHalted(t *testing.T) {
	r := build(t, seedParks(t, "running"))
	if len(r.Parks) != 3 {
		t.Fatalf("parks = %+v, want disk, infrastructure and answer open", r.Parks)
	}
	d := r.Parks[0]
	if d.Kind != "disk" || d.Task != "" || d.Reason != "1.0 GB free" || d.Since != "2026-10-28T03:50:00Z" || d.Until != "" || d.RecheckSeconds != 2 {
		t.Errorf("disk park = %+v", d)
	}
	if a := r.Parks[2]; a.Kind != "answer" || a.Task != "1.a" || a.Rule != "default" || a.Until != "2026-10-28T15:00:00Z" {
		t.Errorf("answer park = %+v", a)
	}
	h := build(t, seedParks(t, "halted"))
	if h.Parks == nil || len(h.Parks) != 0 {
		t.Fatalf("a halted run's parks = %#v, want []", h.Parks)
	}
	b, err := JSON(h)
	if err != nil || !strings.Contains(string(b), `"parks": []`) {
		t.Fatalf("JSON of a halted run lacks \"parks\": []:\n%s", b)
	}
}

func TestParksTextLines(t *testing.T) {
	r := build(t, seedParks(t, "running"))
	text := Text(r, testNow)
	for _, want := range []string{
		"parked: disk: 1.0 GB free; rechecking every 2s\n",
		"parked: infrastructure: b; until 2026-10-28T03:52:00Z; rechecking every 1m0s\n",
		"parked: answer (1.a): waiting for the answer; until 2026-10-28T15:00:00Z\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("Text lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "infrastructure: a") {
		t.Errorf("an ended park is listed:\n%s", text)
	}
}

func TestParksJSONHasEveryKey(t *testing.T) {
	r := build(t, seedParks(t, "running"))
	b, err := JSON(r)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Parks []map[string]any `json:"parks"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	for _, p := range out.Parks {
		for _, k := range []string{"kind", "task", "reason", "since", "until", "recheck_seconds", "rule"} {
			if _, ok := p[k]; !ok {
				t.Errorf("park %v lacks key %q", p, k)
			}
		}
	}
}
