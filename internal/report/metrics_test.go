package report

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/events"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

func ip(i int) *int { return &i }

var zeroU = events.Usage{}

func att(task string, n int, model string, exit *int, blocked, verdict string, u events.Usage) state.AttemptRow {
	return state.AttemptRow{Task: task, N: n, Model: model, ExitCode: exit, BlockedRequest: blocked, VerdictResult: verdict, Usage: u}
}

func near(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil || math.Abs(*got-want) > 1e-9 {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func modelOf(t *testing.T, m *Metrics, name string) ModelMetrics {
	t.Helper()
	for _, bm := range m.ByModel {
		if bm.Model == name {
			return bm
		}
	}
	t.Fatalf("no by_model entry %q in %+v", name, m.ByModel)
	return ModelMetrics{}
}

// The TC-METRICS scenario on hand-built rows.
func TestComputeMetricsTouchstone(t *testing.T) {
	tasks := []state.TaskRow{{ID: "1.a", Status: "passed"}, {ID: "2.a", Status: "passed"}}
	atts := []state.AttemptRow{
		att("1.a", 1, "sonnet", ip(0), "", "fail", events.Usage{Input: 100, Output: 10, CacheRead: 1000, CacheCreate: 50}),
		att("1.a", 2, "opus", ip(0), "", "pass", events.Usage{Input: 200, Output: 20, CacheRead: 2000, CacheCreate: 100}),
		att("2.a", 1, "sonnet", ip(0), "", "pass", events.Usage{Input: 300, Output: 30, CacheRead: 3000, CacheCreate: 150}),
	}
	m := ComputeMetrics(tasks, atts, 0)
	if m.Attempts != 3 || m.PassedAttempts != 2 || m.Tasks != 2 || m.TasksPassed != 2 || m.VerifiedAttempts != 3 || m.FalseClaims != 1 || m.Interventions != 0 {
		t.Fatalf("counts: %+v", m)
	}
	near(t, "first_attempt_pass_rate", m.FirstAttemptPassRate, 0.5)
	near(t, "false_claim_rate", m.FalseClaimRate, 1.0/3)
	if m.TokensPassing != (Tokens{500, 50, 5000, 250}) || m.TokensNotPassing != (Tokens{100, 10, 1000, 50}) {
		t.Fatalf("tokens: %+v / %+v", m.TokensPassing, m.TokensNotPassing)
	}
	if m.WastePerPassedTask == nil || *m.WastePerPassedTask != (TokensPer{50, 5, 500, 25}) {
		t.Fatalf("waste: %+v", m.WastePerPassedTask)
	}
	if len(m.ByModel) != 2 || m.ByModel[0].Model != "opus" || m.ByModel[1].Model != "sonnet" {
		t.Fatalf("by_model not sorted: %+v", m.ByModel)
	}
	son, opus := modelOf(t, m, "sonnet"), modelOf(t, m, "opus")
	if son.Attempts != 2 || son.PassedAttempts != 1 || son.FalseClaims != 1 || son.TokensNotPassing.Input != 100 {
		t.Errorf("sonnet: %+v", son)
	}
	near(t, "sonnet first_attempt_pass_rate", son.FirstAttemptPassRate, 0.5)
	if opus.Attempts != 1 || opus.PassedAttempts != 1 || opus.FalseClaims != 0 || opus.TokensPassing.Input != 200 || opus.FirstAttemptPassRate != nil {
		t.Errorf("opus: %+v", opus)
	}
	// JSON: opus's first_attempt_pass_rate is present and null.
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		ByModel []map[string]any `json:"by_model"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	if v, ok := raw.ByModel[0]["first_attempt_pass_rate"]; !ok || v != nil {
		t.Errorf("opus first_attempt_pass_rate in JSON = %v (present %v), want null", v, ok)
	}
}

func TestComputeMetricsZeroDenominatorsAreNull(t *testing.T) {
	m := ComputeMetrics([]state.TaskRow{{ID: "1.a", Status: "failed"}}, nil, 0)
	if m.FirstAttemptPassRate != nil || m.FalseClaimRate != nil || m.WastePerPassedTask != nil {
		t.Fatalf("want null rates, got %+v", m)
	}
	b, _ := json.Marshal(m)
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"first_attempt_pass_rate", "false_claim_rate", "waste_per_passed_task"} {
		if v, ok := raw[k]; !ok || v != nil {
			t.Errorf("%s = %v (present %v), want null", k, v, ok)
		}
	}
	if bm, ok := raw["by_model"].([]any); !ok || len(bm) != 0 {
		t.Errorf("by_model = %v, want []", raw["by_model"])
	}
}

func TestComputeMetricsVerdictKinds(t *testing.T) {
	atts := []state.AttemptRow{
		att("1.a", 1, "m", nil, "", "", events.Usage{Input: 1}),                  // no verdict (lost)
		att("1.a", 2, "m", ip(0), "which port?", "fail", events.Usage{Input: 2}), // blocked
		att("1.a", 3, "m", ip(0), "", "error", events.Usage{Input: 4}),           // verifier error
		att("1.a", 4, "m", ip(1), "", "fail", events.Usage{Input: 8}),            // worker failed
	}
	m := ComputeMetrics([]state.TaskRow{{ID: "1.a", Status: "failed"}}, atts, 0)
	if m.Attempts != 4 {
		t.Errorf("attempts = %d, want 4", m.Attempts)
	}
	if m.VerifiedAttempts != 2 {
		t.Errorf("verified_attempts = %d, want 2 (no verdict and error are not verified)", m.VerifiedAttempts)
	}
	if m.FalseClaims != 0 {
		t.Errorf("false_claims = %d, want 0 (blocked, error and nonzero exit are not false claims)", m.FalseClaims)
	}
	near(t, "false_claim_rate", m.FalseClaimRate, 0)
	if m.TokensNotPassing.Input != 15 || m.TokensPassing.Input != 0 {
		t.Errorf("tokens: %+v / %+v", m.TokensPassing, m.TokensNotPassing)
	}
	if m.FirstAttempts != 1 || m.FirstAttemptPasses != 0 {
		t.Errorf("first attempts: %d/%d", m.FirstAttemptPasses, m.FirstAttempts)
	}
}

func TestCountInterventions(t *testing.T) {
	dir := t.TempDir()
	if n, err := countInterventions(filepath.Join(dir, "missing"), "r2"); err != nil || n != 0 {
		t.Fatalf("missing dir: %d %v", n, err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "answers"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "subset.json"), []byte(`{"on_run":"r1","only":["1.a"]}`), 0o600)
	os.WriteFile(filepath.Join(dir, "answers", "1.a.json"), []byte(`{"task":"1.a","run":"r1","answer":"x"}`), 0o600)
	os.WriteFile(filepath.Join(dir, "answers", "1.b.json"), []byte(`{"task":"1.b","run":"r2","answer":"own"}`), 0o600)
	if n, err := countInterventions(dir, "r2"); err != nil || n != 2 {
		t.Fatalf("got %d %v, want 2 (continuation + one copied answer)", n, err)
	}
}
