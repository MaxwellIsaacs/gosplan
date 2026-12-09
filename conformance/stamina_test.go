// PROTECTED (OPERATION_CONFORMANCE). Max reviews every change to this file
// by hand. Later operations must not edit, weaken, skip or delete any test
// in conformance/ to make it pass: the red tests are the target.
//
// stamina_test.go: RED BY DESIGN. Night shift, OPERATION_STAMINA/spec.md
// (the NS-* clauses): reliability for unattended runs. This file holds the
// helpers the three stamina files share and the clauses of the sandbox and
// the worker's view: verify-only sockets and environment, base gates in the
// verify sandbox, the cache partition keyed on the shim that ran, the /etc
// socket check at each launch, per-task effort, the write scope enforced by
// the mount, the result file's path, the peak memory of every gate command,
// and the docs check. stamina_park_test.go has parks, halts, the abort
// sweep and resource admission; stamina_answer_test.go has notifications,
// answers on a live run and the result file.
//
// Each failure of a clause is reported through nsFail, so its text starts
// with "<clause id> not met": that is what RED.md matches. A failed control
// or precondition is reported with t.Fatalf ("infra: ..." or "control: ...")
// and is never an expected failure. Every test's first failing assertion
// depends only on the feature of the task that owns its clause, so the
// RED.md text holds while the operation's other tasks land.
package conformance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func nsFail(t *testing.T, clause, format string, a ...any) {
	t.Helper()
	t.Fatalf(clause+" not met: "+format, a...)
}

// nsPark is one `park` event of a run's events.jsonl (spec §3.0).
type nsPark struct {
	Seq            int64
	TS             string
	Task           string
	Kind           string  `json:"kind"`
	State          string  `json:"state"`
	Reason         string  `json:"reason"`
	Until          string  `json:"until"`
	RecheckSeconds float64 `json:"recheck_seconds"`
	Rule           string  `json:"rule"`
}

// nsEventsPath is the event log of run in state dir.
func nsEventsPath(state, run string) string {
	return filepath.Join(state, "runs", run, "events.jsonl")
}

// nsEventsOf returns the events of type typ in the run's log, in order. A
// log that does not exist yet has none.
func nsEventsOf(t *testing.T, state, run, typ string) []event {
	t.Helper()
	p := nsEventsPath(state, run)
	if _, err := os.Stat(p); err != nil {
		return nil
	}
	var out []event
	for _, ev := range readEvents(t, p) {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

// nsParks returns the run's park events of kind ("" = every kind).
func nsParks(t *testing.T, state, run, kind string) []nsPark {
	t.Helper()
	var out []nsPark
	for _, ev := range nsEventsOf(t, state, run, "park") {
		p := nsPark{Seq: ev.Seq, TS: ev.TS, Task: ev.Task}
		if err := json.Unmarshal(ev.Data, &p); err != nil {
			t.Fatalf("park event seq %d: %v: %s", ev.Seq, err, ev.Data)
		}
		if kind == "" || p.Kind == kind {
			out = append(out, p)
		}
	}
	return out
}

// nsJSONL parses a file of JSON lines into maps. A file that does not exist
// has none.
func nsJSONL(t *testing.T, path string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for n, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("%s line %d is not a JSON object: %v: %s", path, n+1, err, l)
		}
		out = append(out, m)
	}
	return out
}

// nsStr is m[key] as a string ("" when absent or not a string).
func nsStr(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}
