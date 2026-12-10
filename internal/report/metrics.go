package report

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/MaxwellIsaacs/gosplan/internal/events"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// Tokens is a token count split by component. The components are never
// weighted into one number: weighting needs prices, which are policy.
type Tokens struct {
	Input       int64 `json:"input"`
	Output      int64 `json:"output"`
	CacheRead   int64 `json:"cache_read"`
	CacheCreate int64 `json:"cache_create"`
}

func (t *Tokens) add(o Tokens) {
	t.Input += o.Input
	t.Output += o.Output
	t.CacheRead += o.CacheRead
	t.CacheCreate += o.CacheCreate
}

func tokensOf(u events.Usage) Tokens {
	return Tokens{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheCreate: u.CacheCreate}
}

// TokensPer is Tokens divided by a count (waste_per_passed_task).
type TokensPer struct {
	Input       float64 `json:"input"`
	Output      float64 `json:"output"`
	CacheRead   float64 `json:"cache_read"`
	CacheCreate float64 `json:"cache_create"`
}

// Counters are the attempt counters, rates and token sums shared by a whole
// run and by one model. Every rate carries its numerator and denominator,
// so a sum over runs recomputes it instead of averaging rates.
type Counters struct {
	Attempts             int      `json:"attempts"`
	PassedAttempts       int      `json:"passed_attempts"`
	FirstAttempts        int      `json:"first_attempts"`
	FirstAttemptPasses   int      `json:"first_attempt_passes"`
	FirstAttemptPassRate *float64 `json:"first_attempt_pass_rate"` // null when first_attempts is 0
	VerifiedAttempts     int      `json:"verified_attempts"`
	FalseClaims          int      `json:"false_claims"`
	FalseClaimRate       *float64 `json:"false_claim_rate"` // null when verified_attempts is 0
	TokensPassing        Tokens   `json:"tokens_passing"`
	TokensNotPassing     Tokens   `json:"tokens_not_passing"`
}

// ModelMetrics are the counters of the attempts that ran on one model.
type ModelMetrics struct {
	Model string `json:"model"`
	Counters
}

// Metrics are a run's baseline metrics (or a sum over runs), computed only
// from what gosplan already records: attempt and task rows, the run dir's
// subset.json and answers/.
type Metrics struct {
	Counters
	Tasks       int `json:"tasks"`
	TasksPassed int `json:"tasks_passed"`
	// Interventions: one per `answer` event of the run (an answer given
	// on the live run, applied in place), plus 1 if the run is a
	// continuation and each answer the operator gave on the ended run it
	// continues. See BuildMetrics and countInterventions.
	Interventions int `json:"interventions"`
	// WastePerPassedTask is tokens_not_passing / tasks_passed per
	// component; null when no task passed.
	WastePerPassedTask *TokensPer     `json:"waste_per_passed_task"`
	ByModel            []ModelMetrics `json:"by_model"`
}

func (c *Counters) addAttempt(a state.AttemptRow) {
	c.Attempts++
	pass := a.VerdictResult == "pass"
	if pass {
		c.PassedAttempts++
		c.TokensPassing.add(tokensOf(a.Usage))
	} else {
		c.TokensNotPassing.add(tokensOf(a.Usage))
	}
	if a.N == 1 {
		c.FirstAttempts++
		if pass {
			c.FirstAttemptPasses++
		}
	}
	if a.VerdictResult == "pass" || a.VerdictResult == "fail" {
		c.VerifiedAttempts++
	}
	// The worker said done (exit 0, no GOSPLAN_BLOCKED) and the verifier
	// disagreed.
	if a.ExitCode != nil && *a.ExitCode == 0 && a.BlockedRequest == "" && a.VerdictResult == "fail" {
		c.FalseClaims++
	}
}

func (c *Counters) addCounters(o Counters) {
	c.Attempts += o.Attempts
	c.PassedAttempts += o.PassedAttempts
	c.FirstAttempts += o.FirstAttempts
	c.FirstAttemptPasses += o.FirstAttemptPasses
	c.VerifiedAttempts += o.VerifiedAttempts
	c.FalseClaims += o.FalseClaims
	c.TokensPassing.add(o.TokensPassing)
	c.TokensNotPassing.add(o.TokensNotPassing)
}

func ratio(num, den int) *float64 {
	if den == 0 {
		return nil
	}
	f := float64(num) / float64(den)
	return &f
}

func (c *Counters) rates() {
	c.FirstAttemptPassRate = ratio(c.FirstAttemptPasses, c.FirstAttempts)
	c.FalseClaimRate = ratio(c.FalseClaims, c.VerifiedAttempts)
}

// finish recomputes every rate and quotient from the counts.
func (m *Metrics) finish() {
	m.rates()
	m.WastePerPassedTask = nil
	if m.TasksPassed > 0 {
		d := float64(m.TasksPassed)
		w := m.TokensNotPassing
		m.WastePerPassedTask = &TokensPer{
			Input: float64(w.Input) / d, Output: float64(w.Output) / d,
			CacheRead: float64(w.CacheRead) / d, CacheCreate: float64(w.CacheCreate) / d,
		}
	}
	for i := range m.ByModel {
		m.ByModel[i].rates()
	}
	sort.Slice(m.ByModel, func(i, j int) bool { return m.ByModel[i].Model < m.ByModel[j].Model })
}

// ComputeMetrics is the arithmetic of BuildMetrics over rows already read:
// a run's tasks, all its attempts, and its intervention count.
func ComputeMetrics(tasks []state.TaskRow, attempts []state.AttemptRow, interventions int) *Metrics {
	m := &Metrics{Interventions: interventions, ByModel: []ModelMetrics{}}
	for _, t := range tasks {
		m.Tasks++
		if t.Status == "passed" {
			m.TasksPassed++
		}
	}
	idx := map[string]int{}
	for _, a := range attempts {
		m.addAttempt(a)
		i, ok := idx[a.Model]
		if !ok {
			i = len(m.ByModel)
			idx[a.Model] = i
			m.ByModel = append(m.ByModel, ModelMetrics{Model: a.Model})
		}
		m.ByModel[i].addAttempt(a)
	}
	m.finish()
	return m
}

// SumMetrics adds every count and token object of ms (by_model per model)
// and recomputes each rate from the summed numerator and denominator,
// never by averaging rates. Nil entries are skipped.
func SumMetrics(ms []*Metrics) *Metrics {
	out := &Metrics{ByModel: []ModelMetrics{}}
	idx := map[string]int{}
	for _, m := range ms {
		if m == nil {
			continue
		}
		out.addCounters(m.Counters)
		out.Tasks += m.Tasks
		out.TasksPassed += m.TasksPassed
		out.Interventions += m.Interventions
		for _, bm := range m.ByModel {
			i, ok := idx[bm.Model]
			if !ok {
				i = len(out.ByModel)
				idx[bm.Model] = i
				out.ByModel = append(out.ByModel, ModelMetrics{Model: bm.Model})
			}
			out.ByModel[i].addCounters(bm.Counters)
		}
	}
	out.finish()
	return out
}

// countInterventions counts the operator interventions a run consumed: 1
// if the run is a continuation (its run dir has subset.json), plus one per
// answer the operator gave on the run it continues. The continuation
// records those tasks in subset.json's "answered" when it is created, so
// the number never changes afterwards (a later unblock rewrites
// answers/<task>.json, not subset.json) and an answer carried down a chain
// of continuations is counted once, on the first run that consumed it.
//
// A subset.json written before "answered" existed falls back to the
// answers/ files whose run field is the on-run; a later unblock of the
// same task in that run can still change its number.
//
// An answer given on a live run is not counted here: it is an `answer`
// event of the run it was given on, which BuildMetrics counts there. The
// reconciler leaves such an answer in answers/<task>.json with an "id"; a
// continuation copies that file, so the fallback skips a file with an id
// (runner.freshAnswers skips it the same way when it fills "answered").
//
// Gap: an answer nobody continued (written to a blocked run that was never
// continued) is not counted anywhere.
func countInterventions(runDir string) (int, error) {
	if runDir == "" {
		return 0, nil
	}
	b, err := os.ReadFile(filepath.Join(runDir, "subset.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var sub struct {
		OnRun    string    `json:"on_run"`
		Answered *[]string `json:"answered"`
	}
	if err := json.Unmarshal(b, &sub); err != nil {
		return 0, fmt.Errorf("report: %s: %w", filepath.Join(runDir, "subset.json"), err)
	}
	if sub.Answered != nil {
		return 1 + len(*sub.Answered), nil
	}
	n := 1
	ents, err := os.ReadDir(filepath.Join(runDir, "answers"))
	if errors.Is(err, fs.ErrNotExist) {
		return n, nil
	}
	if err != nil {
		return 0, err
	}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		p := filepath.Join(runDir, "answers", e.Name())
		b, err := os.ReadFile(p)
		if err != nil {
			return 0, err
		}
		var a struct {
			ID  string `json:"id"`
			Run string `json:"run"`
		}
		if err := json.Unmarshal(b, &a); err != nil {
			return 0, fmt.Errorf("report: %s: %w", p, err)
		}
		if a.Run != "" && a.Run == sub.OnRun && a.ID == "" {
			n++
		}
	}
	return n, nil
}

// BuildMetrics reads run's tasks and attempts from s (read-only queries)
// and computes its metrics. Interventions are the run's `answer` events
// (answers applied while it was live) plus countInterventions(runDir)
// (empty runDir: none).
func BuildMetrics(ctx context.Context, s *state.Store, run, runDir string) (*Metrics, error) {
	tasks, err := s.ListTasks(ctx, run)
	if err != nil {
		return nil, err
	}
	var atts []state.AttemptRow
	for _, t := range tasks {
		a, err := s.ListAttempts(ctx, run, t.ID)
		if err != nil {
			return nil, err
		}
		atts = append(atts, a...)
	}
	iv, err := countInterventions(runDir)
	if err != nil {
		return nil, err
	}
	live, err := s.CountEvents(ctx, run, string(events.Answer))
	if err != nil {
		return nil, err
	}
	return ComputeMetrics(tasks, atts, iv+live), nil
}

// runDirOf is the run directory next to s's database, or "" when s has no
// path.
func runDirOf(s *state.Store, run string) string {
	if s.Path() == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(s.Path()), "runs", run)
}
