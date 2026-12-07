package runner

import (
	"slices"
	"strings"
	"testing"
)

// The operator-only variables of gosplan itself never reach a worker, while
// an unrelated GOSPLAN_* variable still does.
func TestWorkerEnvDropsGosplanClaudeAndBudgetConfig(t *testing.T) {
	base := []string{"HOME=/h", "GOSPLAN_CLAUDE=/x/claude", "GOSPLAN_BUDGET_CONFIG=/x/b.toml", "GOSPLAN_OTHER=keep"}
	for name, env := range map[string][]string{
		"filterEnv": filterEnv(base),
		"workerEnv": workerEnv(base, "r1", "1.a", 1),
	} {
		for _, bad := range []string{"GOSPLAN_CLAUDE=", "GOSPLAN_BUDGET_CONFIG="} {
			if slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, bad) }) {
				t.Errorf("%s kept %s: %q", name, bad, env)
			}
		}
		if !slices.Contains(env, "GOSPLAN_OTHER=keep") || !slices.Contains(env, "HOME=/h") {
			t.Errorf("%s dropped an unrelated variable: %q", name, env)
		}
	}
}
