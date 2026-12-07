package main

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// AnswerGates is what a task may touch, as its verifier will judge it.
type AnswerGates struct {
	Files             map[string]bool // every path at the run base
	Locked, Protected []string        // globs from the config at base (defaults included)
	Scope             []string        // the task's sidecar scope; nil = unrestricted
	SupersedesTests   []string        // the task's sidecar supersedes_tests
	AllowNewProtected bool
}

// AnswerProblem is one path an operator's answer names that the task's
// gates would reject.
type AnswerProblem struct {
	Path string `json:"path"`
	Why  string `json:"why"`
}

func (p AnswerProblem) String() string { return p.Path + ": " + p.Why }

// pathToken is a path-like word: has a dot or a slash, no spaces or quotes.
// Trailing punctuation from prose (a comma, a period, a bracket) is trimmed.
var pathToken = regexp.MustCompile(`[A-Za-z0-9_@~.-][A-Za-z0-9_@./-]*`)

// CheckAnswer finds the paths an unblock answer names that the task cannot
// change: locked (no task can), protected and not in its supersedes_tests
// (a modify fails protected_paths), protected and new without
// allow_new_protected, or outside its scope. A word counts as a path only if
// it exists at the base or matches a locked or protected glob, so prose
// ("e.g.", "v1.2") is not flagged. The check is advisory text analysis:
// it catches the answer that told a worker to edit a locked test today, not
// every impossible instruction.
func CheckAnswer(answer string, g AnswerGates) []AnswerProblem {
	seen := map[string]bool{}
	var out []AnswerProblem
	for _, w := range pathToken.FindAllString(answer, -1) {
		p := strings.TrimRight(w, ".,;:")
		p = strings.TrimPrefix(p, "./")
		if p == "" || seen[p] || (!strings.ContainsAny(p, "/.") && !g.Files[p]) {
			continue
		}
		exists := g.Files[p]
		locked, protected := matchAny(g.Locked, p), matchAny(g.Protected, p)
		if !exists && !locked && !protected {
			continue // not a path in this project
		}
		seen[p] = true
		switch {
		case locked:
			out = append(out, AnswerProblem{p, "locked: no task can change it; fix it in a human commit and --continue --base on top of the run's integration tip"})
		case protected && exists && !matchAny(g.SupersedesTests, p):
			out = append(out, AnswerProblem{p, "protected and not in this task's supersedes_tests: a modify fails protected_paths"})
		case protected && !exists && !g.AllowNewProtected:
			out = append(out, AnswerProblem{p, "protected and new: adding it needs allow_new_protected in the task sidecar"})
		case g.Scope != nil && !matchAny(g.Scope, p):
			out = append(out, AnswerProblem{p, fmt.Sprintf("outside the task's scope %v: a change fails the scope gate", g.Scope)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func matchAny(globs []string, p string) bool {
	for _, g := range globs {
		if ok, _ := doublestar.Match(g, p); ok {
			return true
		}
	}
	return false
}
