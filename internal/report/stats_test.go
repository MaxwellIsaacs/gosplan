package report

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// Totals recompute rates from summed counts: 1/1 and 0/3 give 1/4, not 0.5.
func TestSumMetricsRecomputesRates(t *testing.T) {
	a := ComputeMetrics([]state.TaskRow{{ID: "1.a", Status: "passed"}}, []state.AttemptRow{
		att("1.a", 1, "m", ip(0), "", "fail", zeroU),
	}, 0)
	b := ComputeMetrics([]state.TaskRow{{ID: "1.a", Status: "passed"}}, []state.AttemptRow{
		att("1.a", 1, "m", ip(1), "", "fail", zeroU),
		att("1.a", 2, "m", ip(1), "", "fail", zeroU),
		att("1.a", 3, "m", ip(0), "", "pass", zeroU),
	}, 2)
	near(t, "a false_claim_rate", a.FalseClaimRate, 1)
	near(t, "b false_claim_rate", b.FalseClaimRate, 0)
	tot := SumMetrics([]*Metrics{a, b})
	near(t, "total false_claim_rate", tot.FalseClaimRate, 0.25)
	near(t, "total by_model false_claim_rate", tot.ByModel[0].FalseClaimRate, 0.25)
	if tot.Attempts != 4 || tot.VerifiedAttempts != 4 || tot.FalseClaims != 1 || tot.Interventions != 2 || tot.TasksPassed != 2 {
		t.Fatalf("total counts: %+v", tot)
	}
	near(t, "total first_attempt_pass_rate", tot.FirstAttemptPassRate, 0)
}

func TestBuildStats(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gosplan.db")
	s, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, `INSERT INTO specs (dir, content_sha256, imported_at) VALUES ('/spec', 'x', '2026-10-27T00:00:00Z')`)
	for _, r := range []struct{ id, at, status, verdict string }{
		{"r-new", "2026-10-28T00:00:00Z", "passed", "pass"}, {"r-old", "2026-10-27T00:00:00Z", "failed", "fail"},
	} {
		mustExec(t, s, `INSERT INTO runs (id, spec_id, project, base_sha, status, started_at) VALUES (?, 1, '/p', 'deadbeef', 'complete', ?)`, r.id, r.at)
		mustExec(t, s, `INSERT INTO tasks (run_id, id, tier, prompt_path, status, deps_source) VALUES (?, '1.a', 1, '/p', ?, 'tiers')`, r.id, r.status)
		mustExec(t, s, `INSERT INTO attempts (run_id, task_id, n, session_id, model, started_at, outcome, exit_code, usage_json, verdict_result)
			VALUES (?, '1.a', 1, 's', 'opus', ?, 'exited', 0, '{"input":10,"output":1,"cache_read":0,"cache_create":0}', ?)`, r.id, r.at, r.verdict)
	}
	s.Close()
	ro, err := state.OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	st, err := BuildStats(context.Background(), ro, dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Schema != StatsSchema || len(st.Runs) != 2 || st.Runs[0].Run != "r-old" || st.Runs[1].Run != "r-new" {
		t.Fatalf("stats: %+v", st)
	}
	if st.Total.Attempts != 2 || st.Total.PassedAttempts != 1 || st.Total.FalseClaims != 1 || st.Total.TokensNotPassing.Input != 10 {
		t.Fatalf("total: %+v", st.Total)
	}
	txt := StatsText(st)
	if !strings.Contains(txt, "r-old") || !strings.Contains(txt, "total") || !strings.Contains(txt, "50.0%") {
		t.Fatalf("text:\n%s", txt)
	}
}
