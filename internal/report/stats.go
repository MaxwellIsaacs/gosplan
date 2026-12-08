package report

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// StatsSchema is the schema id of `gosplan stats --json`.
const StatsSchema = "gosplan.stats/v1"

// Stats are the baseline metrics of every run of a state dir and their sum.
type Stats struct {
	Schema   string     `json:"schema"`
	StateDir string     `json:"state_dir"`
	Runs     []StatsRun `json:"runs"`
	// Total sums every count and token object over the runs and recomputes
	// each rate from the summed numerator and denominator.
	Total *Metrics `json:"total"`
}

// StatsRun is one run's metrics.
type StatsRun struct {
	Run        string   `json:"run"`
	Status     string   `json:"status"`
	StartedAt  string   `json:"started_at"`
	FinishedAt *string  `json:"finished_at"`
	Metrics    *Metrics `json:"metrics"`
}

// BuildStats computes the metrics of every run in s, oldest first. The run
// dirs are <stateDir>/runs/<run> (stateDir empty: next to s's database).
func BuildStats(ctx context.Context, s *state.Store, stateDir string) (Stats, error) {
	ids, err := s.ListRuns(ctx)
	if err != nil {
		return Stats{}, err
	}
	st := Stats{Schema: StatsSchema, StateDir: stateDir, Runs: []StatsRun{}}
	var all []*Metrics
	for _, id := range ids {
		rr, err := s.GetRun(ctx, id)
		if err != nil {
			return Stats{}, err
		}
		runDir := runDirOf(s, id)
		if stateDir != "" {
			runDir = filepath.Join(stateDir, "runs", id)
		}
		m, err := BuildMetrics(ctx, s, id, runDir)
		if err != nil {
			return Stats{}, err
		}
		sr := StatsRun{Run: rr.ID, Status: rr.Status, StartedAt: ts(rr.StartedAt), Metrics: m}
		if rr.FinishedAt != nil {
			f := ts(*rr.FinishedAt)
			sr.FinishedAt = &f
		}
		st.Runs = append(st.Runs, sr)
		all = append(all, m)
	}
	st.Total = SumMetrics(all)
	return st, nil
}

func pct(p *float64) string {
	if p == nil {
		return "-"
	}
	return fmt.Sprintf("%.1f%%", *p*100)
}

func perTask(w *TokensPer, out bool) string {
	if w == nil {
		return "-"
	}
	if out {
		return fmt.Sprintf("%.1f", w.Output)
	}
	return fmt.Sprintf("%.1f", w.Input)
}

// StatsText renders st as a table: one row per run and a total row.
func StatsText(st Stats) string {
	var b strings.Builder
	row := func(run, status string, m *Metrics) {
		fmt.Fprintf(&b, "%-24s %-10s %8d %6d %9s %9s %6d %12s %12s\n", run, status,
			m.Attempts, m.PassedAttempts, pct(m.FirstAttemptPassRate), pct(m.FalseClaimRate),
			m.Interventions, perTask(m.WastePerPassedTask, false), perTask(m.WastePerPassedTask, true))
	}
	fmt.Fprintf(&b, "%-24s %-10s %8s %6s %9s %9s %6s %12s %12s\n", "RUN", "STATUS",
		"ATTEMPTS", "PASSED", "1ST-PASS", "FALSE", "INTERV", "WASTE-IN/T", "WASTE-OUT/T")
	for _, r := range st.Runs {
		row(r.Run, r.Status, r.Metrics)
	}
	if st.Total != nil {
		row("total", "", st.Total)
	}
	return b.String()
}
