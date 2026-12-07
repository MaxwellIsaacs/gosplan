package runner

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/MaxwellIsaacs/gosplan/internal/spec"
	"github.com/MaxwellIsaacs/gosplan/internal/verify"
)

// LintFinding is a spec problem that validates but is likely to cost
// attempts at run time: a block, a scope failure or an integration conflict.
type LintFinding struct {
	Task string
	Msg  string
}

func (f LintFinding) String() string { return f.Task + ": " + f.Msg }

var (
	headingRE = regexp.MustCompile(`^(#+)\s+(.*)$`)
	filesRE   = regexp.MustCompile(`(?i)files you (may|can) (change|edit|touch|write)|file ownership|^([0-9.]+\s*)?(files|scope)$`)
	testsRE   = regexp.MustCompile(`(?i)\btests?\b`)
	tickRE    = regexp.MustCompile("`([^`\\s]+)`")
	negateRE  = regexp.MustCompile(`(?i)\b(do not|don't|never|not|no|except)\b`)
	harnessRE = regexp.MustCompile(`\b(DONE|TESTS)\.md\b`)
	// Placeholder results a later task replaces. A foundation test that
	// asserts one is protected once it merges, and blocks that later task.
	stubRE = regexp.MustCompile(`(?i)\b501\b|not (yet )?implemented|unimplemented|todo!|data-stub|stub (behaviou?r|output|response|result)`)
	fileRE = regexp.MustCompile(`/|^[\w.-]+\.(go|rs|ts|tsx|js|jsx|py|md|toml|json|sql|ya?ml|html|css|sh|nix|txt|lock|snap)$`)
)

// Lint checks the spec for the mistakes that most often block or fail tasks
// in otherwise valid specs. It reads only the spec directory.
func Lint(sp *spec.Spec) []LintFinding {
	var out []LintFinding
	add := func(t, format string, a ...any) { out = append(out, LintFinding{t, fmt.Sprintf(format, a...)}) }

	dependents := map[string][]string{}
	for _, t := range sp.Tasks {
		for _, d := range t.Deps {
			dependents[d] = append(dependents[d], t.ID)
		}
	}
	for _, t := range sp.Tasks {
		b, err := os.ReadFile(t.PromptPath)
		if err != nil {
			add(t.ID, "read prompt: %v", err)
			continue
		}
		lines := strings.Split(string(b), "\n")

		for i, l := range lines {
			if harnessRE.MatchString(l) && !negateRE.MatchString(l) {
				add(t.ID, "line %d mentions %s: old-harness prompt, the worker will write it and fail scope", i+1, harnessRE.FindString(l))
				break
			}
		}

		if t.Scope != nil {
			for _, p := range sectionPaths(lines, filesRE) {
				if !scopeCovers(t.Scope, p) {
					add(t.ID, "prompt lists `%s` under its files but scope does not cover it", p)
				}
			}
		}

		if !t.AllowNewProtected && writesTests(t) {
			add(t.ID, "adds tests but the sidecar lacks allow_new_protected = true")
		}

		if len(dependents[t.ID]) > 0 {
			for _, s := range sections(lines, testsRE) {
				for _, i := range s {
					if m := stubRE.FindString(lines[i]); m != "" {
						add(t.ID, "line %d: a test asserts placeholder behaviour (%q); it is protected once %s merges and blocks %s when they replace it: %s",
							i+1, m, t.ID, strings.Join(dependents[t.ID], ","), strings.TrimSpace(lines[i]))
					}
				}
			}
		}
	}
	return append(out, scopeOverlaps(sp)...)
}

// sections returns, for each heading whose text matches re, the line indexes
// of its body up to the next heading of the same or a higher level.
func sections(lines []string, re *regexp.Regexp) [][]int {
	var out [][]int
	for i := 0; i < len(lines); i++ {
		m := headingRE.FindStringSubmatch(lines[i])
		if m == nil || !re.MatchString(m[2]) {
			continue
		}
		var body []int
		j := i + 1
		for ; j < len(lines); j++ {
			if n := headingRE.FindStringSubmatch(lines[j]); n != nil && len(n[1]) <= len(m[1]) {
				break
			}
			body = append(body, j)
		}
		out = append(out, body)
		i = j - 1
	}
	return out
}

// sectionPaths returns the backticked paths a prompt grants in its files
// section. Sentences with a negation ("Do not edit `x`") are skipped.
func sectionPaths(lines []string, re *regexp.Regexp) []string {
	var out []string
	for _, s := range sections(lines, re) {
		var text []string
		for _, i := range s {
			text = append(text, lines[i])
		}
		for _, sent := range regexp.MustCompile(`\.\s|\n\s*\n`).Split(strings.Join(text, "\n"), -1) {
			if negateRE.MatchString(sent) {
				continue
			}
			for _, m := range tickRE.FindAllStringSubmatch(sent, -1) {
				// Bare names ("mod.rs") are ambiguous about their directory: skipped.
				if p := m[1]; strings.Contains(p, "/") && fileRE.MatchString(p) && !strings.HasPrefix(p, "/") && !strings.HasSuffix(p, "/") && !strings.ContainsAny(p, "(\"'<>=:") {
					out = append(out, p)
				}
			}
		}
	}
	return out
}

// scopeCovers reports whether a path or glob named in a prompt falls inside
// the scope globs. A glob is checked with its wildcards filled in.
func scopeCovers(scope []string, p string) bool {
	if i, j := strings.Index(p, "{"), strings.Index(p, "}"); i >= 0 && j > i {
		for _, alt := range strings.Split(p[i+1:j], ",") {
			if !scopeCovers(scope, p[:i]+alt+p[j+1:]) {
				return false
			}
		}
		return true
	}
	sample := strings.NewReplacer("**", "x/y", "*", "x").Replace(p)
	for _, g := range scope {
		if g == p {
			return true
		}
		if ok, _ := doublestar.Match(g, sample); ok {
			return true
		}
	}
	return false
}

func writesTests(t spec.Task) bool {
	for _, g := range t.Scope {
		sample := strings.NewReplacer("**", "x/y", "*", "x").Replace(g)
		for _, p := range verify.DefaultProtected {
			if ok, _ := doublestar.Match(p, sample); ok {
				return true
			}
		}
	}
	return false
}

// scopeOverlaps flags literal scope entries shared by two tasks that can run
// concurrently: both write the file, and integration halts on the conflict.
func scopeOverlaps(sp *spec.Spec) []LintFinding {
	deps := map[string][]string{}
	for _, t := range sp.Tasks {
		deps[t.ID] = t.Deps
	}
	var reach func(a, b string, seen map[string]bool) bool
	reach = func(a, b string, seen map[string]bool) bool {
		for _, d := range deps[a] {
			if d == b || (!seen[d] && func() bool { seen[d] = true; return reach(d, b, seen) }()) {
				return true
			}
		}
		return false
	}
	writers := map[string][]string{} // literal scope entry -> tasks, sequence order
	for _, t := range sp.Tasks {
		for _, g := range t.Scope {
			writers[g] = append(writers[g], t.ID)
		}
	}
	var entries []string
	for g := range writers {
		entries = append(entries, g)
	}
	sort.Strings(entries)
	var out []LintFinding
	for _, g := range entries {
		ids := writers[g]
		concurrent := map[string]bool{}
		for i, a := range ids {
			for _, b := range ids[i+1:] {
				if !reach(a, b, map[string]bool{}) && !reach(b, a, map[string]bool{}) {
					concurrent[a], concurrent[b] = true, true
				}
			}
		}
		if len(concurrent) == 0 {
			continue
		}
		var cs []string
		for _, id := range ids {
			if concurrent[id] {
				cs = append(cs, id)
			}
		}
		out = append(out, LintFinding{cs[0], fmt.Sprintf("scope entry %s is shared by %s, which can run at the same time: integration conflict", g, strings.Join(cs, ", "))})
	}
	return out
}
