// Owned by task 2.b of OPERATION_VITTLES; stub until then.

package budget

import "time"

// Order is the fairness order of the candidates (spec §11.2).
func Order(cands []Candidate, runs []RunState, c Config) []Candidate { return nil }

// Admit decides s.For from the pool views and estimates (spec §10.1). The
// stub admits with the For candidate's first model.
func Admit(s Snapshot, views map[string]PoolView, est map[string]Estimate) Decision {
	model := ""
	for _, c := range s.Candidates {
		if c.Key == s.For && len(c.Models) > 0 {
			model = c.Models[0]
			break
		}
	}
	return Decision{For: s.For, Admit: true, Rule: RuleAdmit, Model: model, Notes: []string{"budget: admission not implemented"}}
}

// Jitter is a deterministic delay in [0, max) derived from key (spec §10.2).
func Jitter(key string, max time.Duration) time.Duration { return 0 }
