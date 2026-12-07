package sandbox

import "strings"

// FixedEnv are the names a worker keeps from the orchestrator's environment
// without being asked (spec §6.1).
var FixedEnv = []string{"LANG", "LC_ALL", "LC_CTYPE", "TERM", "TZ"}

// WorkerEnv returns the environment of a sandboxed launch (spec §6.1):
// every entry of set (complete KEY=VALUE entries, which win), then from
// base exactly the entries whose name is in FixedEnv or keep (the
// --sandbox-env names), skipping empty values. No name appears twice and
// nothing else from base is ever included. HOME, PATH, the GOSPLAN_* values
// and the credential are the caller's to put in set.
func WorkerEnv(base []string, keep []string, set []string) []string {
	allowed := map[string]bool{}
	for _, n := range FixedEnv {
		allowed[n] = true
	}
	for _, n := range keep {
		allowed[n] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, kv := range set {
		name, _, ok := strings.Cut(kv, "=")
		if !ok || name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, kv)
	}
	for _, kv := range base {
		name, val, ok := strings.Cut(kv, "=")
		if !ok || val == "" || !allowed[name] || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, kv)
	}
	return out
}
