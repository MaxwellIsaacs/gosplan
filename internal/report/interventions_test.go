package report

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// ivFixture is a state dir with a store and run dirs, for the interventions
// count: live answers are `answer` events, answers given on an ended run
// reach the continuation through subset.json and answers/.
type ivFixture struct {
	t     *testing.T
	dir   string
	store *state.Store
}

func newIVFixture(t *testing.T) *ivFixture {
	t.Helper()
	dir := t.TempDir()
	s, err := state.Open(filepath.Join(dir, "gosplan.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	mustExec(t, s, `INSERT INTO specs (dir, content_sha256, imported_at) VALUES ('/spec', 'x', '2026-12-10T00:00:00Z')`)
	return &ivFixture{t: t, dir: dir, store: s}
}

// run adds a run row started at at.
func (f *ivFixture) run(id, at string) {
	mustExec(f.t, f.store, `INSERT INTO runs (id, spec_id, project, base_sha, status, started_at) VALUES (?, 1, '/p', 'deadbeef', 'halted', ?)`, id, at)
}

// answers adds n `answer` events of run for task 1.a.
func (f *ivFixture) answers(run string, n int) {
	for i := 0; i < n; i++ {
		mustExec(f.t, f.store, `INSERT INTO events (run_id, task_id, type, data_json, ts) VALUES (?, '1.a', 'answer', ?, '2026-12-10T01:00:00Z')`,
			run, `{"id":"20261210T010000.000000000Z-1.a-0000000`+string(rune('0'+i))+`","sha256":"00"}`)
	}
}

// file writes rel under run's run dir.
func (f *ivFixture) file(run, rel, body string) {
	p := filepath.Join(f.dir, "runs", run, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *ivFixture) interventions(run string) int {
	f.t.Helper()
	m, err := BuildMetrics(context.Background(), f.store, run, filepath.Join(f.dir, "runs", run))
	if err != nil {
		f.t.Fatal(err)
	}
	return m.Interventions
}

// Each `answer` event of a run is one intervention of that run, and only of
// that run.
func TestInterventionsCountLiveAnswers(t *testing.T) {
	f := newIVFixture(t)
	f.run("a", "2026-12-10T00:00:00Z")
	f.run("other", "2026-12-10T00:00:01Z")
	f.answers("a", 2)
	f.answers("other", 1)
	if n := f.interventions("a"); n != 2 {
		t.Errorf("run a with two answer events and no subset.json: interventions %d, want 2", n)
	}
	if n := f.interventions("other"); n != 1 {
		t.Errorf("run other: interventions %d, want 1 (a's answer events are not other's)", n)
	}
}

// A continuation counts itself, the answers given on the ended run it
// continues ("answered"), and its own live answers.
func TestInterventionsContinuationPlusLive(t *testing.T) {
	f := newIVFixture(t)
	f.run("b", "2026-12-10T00:00:00Z")
	f.file("b", "subset.json", `{"on_run":"a","only":["1.a"],"answered":["1.a"]}`)
	f.answers("b", 1)
	if n := f.interventions("b"); n != 3 {
		t.Errorf("continuation with answered [1.a] and one answer event: interventions %d, want 3 (1 + 1 + 1)", n)
	}
}

// A -> B -> C: A is answered twice while live (2). B continues A, and A's
// answers/1.a.json, copied into B, carries the id of a live answer: it was
// counted in A, so B counts only itself (1), whether its subset.json has
// "answered" (filled by freshAnswers, which skips it) or is the legacy
// form (the fallback skips a file with an id). C continues B after
// `gosplan unblock` on the ended B (no id): 1 + 1. The stats total is 5.
func TestInterventionsChainLiveThenEnded(t *testing.T) {
	f := newIVFixture(t)
	f.run("a", "2026-12-10T00:00:00Z")
	f.run("b", "2026-12-10T00:00:01Z")
	f.run("c", "2026-12-10T00:00:02Z")
	f.answers("a", 2)
	f.file("a", "answers/1.a.json", `{"id":"20261210T010000.000000000Z-1.a-00000001","task":"1.a","run":"a","answer":"x","forced":false}`)
	f.file("b", "subset.json", `{"on_run":"a","only":["1.a"]}`) // legacy: no "answered"
	f.file("b", "answers/1.a.json", `{"id":"20261210T010000.000000000Z-1.a-00000001","task":"1.a","run":"a","answer":"x","forced":false}`)
	f.file("c", "subset.json", `{"on_run":"b","only":["1.a"],"answered":["1.a"]}`)
	f.file("c", "answers/1.a.json", `{"task":"1.a","run":"b","answer":"y","forced":false}`)

	want := map[string]int{"a": 2, "b": 1, "c": 2}
	for run, w := range want {
		if n := f.interventions(run); n != w {
			t.Errorf("run %s: interventions %d, want %d", run, n, w)
		}
	}
	// The same B with "answered" as freshAnswers now fills it: [].
	f.file("b", "subset.json", `{"on_run":"a","only":["1.a"],"answered":[]}`)
	if n := f.interventions("b"); n != 1 {
		t.Errorf("run b with answered []: interventions %d, want 1", n)
	}
	st, err := BuildStats(context.Background(), f.store, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Total.Interventions != 5 {
		t.Errorf("stats total interventions %d, want 5 (a 2 + b 1 + c 2)", st.Total.Interventions)
	}
}
