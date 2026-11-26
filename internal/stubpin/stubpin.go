// Package stubpin holds the provisional-behaviour markers shared by the
// pre-run lint (internal/lint) and the verify gate. A test that asserts one
// of these pins a stub: once it is protected, the later task that makes the
// stub real cannot pass it. It has no dependencies so verify can import it.
package stubpin

import (
	"regexp"
	"strings"
)

// Marker is one provisional-behaviour pattern with the observed case it
// comes from.
type Marker struct {
	Kind  string         // "stub_marker" or "exact_set"
	RE    *regexp.Regexp // matched against each line
	Basis string         // the blocked run it was taken from, or "generic form"
}

// Policy: the marker list. Every stub_marker entry is the literal text that
// pinned a stub in an audited GOSPLAN_BLOCKED run (named in Basis) or the
// generic form of one; the exact_set entries are the assertion shapes that
// pinned a whole collection (plates test_migrations.py: the exact table
// set). Bare "stub" and "placeholder" are deliberately absent: on the
// claude-hop base they matched 40+ lines naming legitimate test doubles
// (`stub claude`, `claude-stub`) and none of the pinning assertions. Add a
// row when a new run blocks on text this list missed, with its basis.
var Markers = []Marker{
	{"stub_marker", regexp.MustCompile(`(?i)not built yet`), "claude-hop: TestFndDispatch required every subcommand stub to print this and exit 1; 7 tier-2 tasks blocked"},
	{"stub_marker", regexp.MustCompile(`(?i)not (yet )?implemented`), "standby: stubs_are_not_implemented_until_tier_two; generic form of 'not built yet'"},
	{"stub_marker", regexp.MustCompile(`(?i)\bunimplemented\b`), "Rust unimplemented!() asserted by a tier-1 test (standby)"},
	{"stub_marker", regexp.MustCompile(`\btodo!\s*\(`), "Rust todo!() asserted by a tier-1 test (standby)"},
	{"stub_marker", regexp.MustCompile(`(?i)data-stub`), "sealed: e2e test required [data-stub=\"how\"] on routes later tasks make real"},
	{"stub_marker", regexp.MustCompile(`(?i)until[_ ]tier[_ ]?\w+|stubs?_(are|is)_`), "standby: a test named for the stub it pins (stubs_are_not_implemented_until_tier_two)"},
	{"stub_marker", regexp.MustCompile(`StatusNotImplemented|\b501\b`), "HTTP 501 Not Implemented asserted for a stub route (generic form of sealed)"},
	{"stub_marker", regexp.MustCompile(`(?i)coming soon`), "generic form: a 'coming soon' page asserted by an e2e test"},
	// Exact-collection assertions: a literal list/set/map compared whole.
	// Each needs a literal collection on the line, so a comparison against
	// a computed value is not flagged.
	{"exact_set", regexp.MustCompile(`assert\s.*==\s*[\[{(]|assert\s.*[\]})]\s*==|assert(Equal|CountEqual|ListEqual|SetEqual|DictEqual)\(.*[\[{]`), "plates: test_migrations.py asserted the exact table set; adding a table blocked"},
	{"exact_set", regexp.MustCompile(`reflect\.DeepEqual\(.*(\[\]|map\[).*\{|cmp\.Diff\(.*(\[\]|map\[).*\{`), "Go form of the exact-set assertion"},
	{"exact_set", regexp.MustCompile(`assert_eq!\(.*(vec!\[|\[\s*"|HashSet::from)`), "Rust form of the exact-set assertion"},
	{"exact_set", regexp.MustCompile(`to(Strict)?Equal\(\s*[\[{]`), "JS/TS form of the exact-set assertion"},
}

// Policy: TestFileGlobs name test files that are not protected by default
// but are still pinned in practice, because only the task that wrote them
// has them in scope. Basis: sealed's e2e/1.a-skeleton.spec.ts required
// data-stub on routes 3.f and 3.g had to make real; neither could edit it.
// The rest are the common JS/TS/Python test-file conventions.
var TestFileGlobs = []string{
	"**/*.spec.*", "**/*.test.*", "**/*_spec.*", "**/test_*.py", "**/*_test.*",
	"**/e2e/**", "**/__tests__/**", "**/test/**", "**/tests/**",
}

// Hit is one marker match.
type Hit struct {
	Line   int    // 1-based
	Kind   string // stub_marker | exact_set
	Marker string // the matched text
	Basis  string
	Text   string // the line, trimmed
}

// OK on a line marks a deliberate assertion of lasting behaviour that reads
// like a stub (an unsupported platform really answers "not implemented").
// It is visible in review, which is the point: the escape is per line.
const OK = "stubpin:ok"

// Scan returns the first marker hit on each line of src whose kind is in
// kinds (all kinds when kinds is empty), in line order. Lines holding OK
// are skipped.
func Scan(src string, kinds ...string) []Hit {
	var out []Hit
	for i, line := range strings.Split(src, "\n") {
		if strings.Contains(line, OK) {
			continue
		}
		for _, m := range Markers {
			if len(kinds) > 0 && !contains(kinds, m.Kind) {
				continue
			}
			if loc := m.RE.FindStringIndex(line); loc != nil {
				out = append(out, Hit{Line: i + 1, Kind: m.Kind, Marker: line[loc[0]:loc[1]], Basis: m.Basis, Text: strings.TrimSpace(line)})
				break // one hit per line: the first marker in list order
			}
		}
	}
	return out
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
