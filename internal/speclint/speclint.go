// Package speclint finds spec-authoring defects that no worker can fix
// mid-run, before the run starts. It is mechanical: regular expressions over
// the prompts, the sidecars and the base's test files. No model is called.
//
// The defect it looks for: a test that pins placeholder behaviour (a 501, a
// not_implemented error, a "stub" or "todo" value, an owner task id such as
// detail == "3.a") of something a later task owns. Every test becomes
// protected for every later task (tests/**, **/*_test.go, **/testdata/** by
// default), so the owner can implement the thing, or keep the test passing,
// never both. OPERATION_DRAGOON: 1.a wrote
// tests/foundation_api.rs::stubs_return_501_with_owner (GET
// /api/v1/market/overview -> 501, detail "3.a") and 3.a, told to implement
// that route, blocked six times.
//
// Three rules:
//
//   - test-asserts-stub: a line in task X's prompt asks for a test (it names
//     a test file, says assert, or sits under a Tests heading), names
//     placeholder behaviour, and names a later task Y (its id, or a path in
//     Y's scope) on the line or in its heading.
//   - stub-names-owner: X's prompt defines placeholder output that carries
//     its owner (a "not_implemented(owner)"-style contract), X may add
//     protected tests (allow_new_protected), nothing in X's prompt forbids
//     asserting stubs, and the same section gives something to a later task
//     Y. That contract is an invitation to a locked test; Dragoon took it.
//   - base-test-asserts-stub: a protected file already at the run base has a
//     test block with placeholder markers and a quoted task id of a task in
//     this run ("3.a"). That task cannot pass without editing it.
//
// A prompt silences a pair with <!-- gosplan-lint: allow stub-owner Y -->
// (or without Y, every pair from that prompt), for when the owner really is
// allowed to replace the test.
package speclint

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/MaxwellIsaacs/gosplan/internal/spec"
)

// Rule names, as printed.
const (
	RuleTestAssertsStub     = "test-asserts-stub"
	RuleStubNamesOwner      = "stub-names-owner"
	RuleBaseTestAssertsStub = "base-test-asserts-stub"
)

// Finding is one contradiction between a test and the task that owns what
// the test pins.
type Finding struct {
	Rule   string
	Writer string // task whose prompt asks for (or invites) the test; "" for a base file
	Owner  string // later task that owns the placeholder
	File   string // prompt file (base name) or repo path of the base test file
	Line   int
	Text   string // the offending line, trimmed
	// Evidence is where the owner's claim comes from: "1.a.md:686: | ... | 3.a |".
	Evidence string
}

func (f Finding) String() string {
	var b strings.Builder
	switch f.Rule {
	case RuleTestAssertsStub:
		fmt.Fprintf(&b, "%s: task %s asks for a test of placeholder behaviour that task %s replaces; the test is locked for %s (%s:%d: %s)",
			f.Rule, f.Writer, f.Owner, f.Owner, f.File, f.Line, f.Text)
	case RuleStubNamesOwner:
		fmt.Fprintf(&b, "%s: task %s may add locked tests and defines stubs that report their owner, one of them %s's (%s:%d: %s)",
			f.Rule, f.Writer, f.Owner, f.File, f.Line, f.Text)
	case RuleBaseTestAssertsStub:
		fmt.Fprintf(&b, "%s: %s:%d asserts placeholder behaviour owned by task %s, which cannot edit it (%s)",
			f.Rule, f.File, f.Line, f.Owner, f.Text)
	default:
		fmt.Fprintf(&b, "%s: %s:%d: %s", f.Rule, f.File, f.Line, f.Text)
	}
	if f.Evidence != "" {
		fmt.Fprintf(&b, "; owner: %s", f.Evidence)
	}
	return b.String()
}

// Fix is the one-line remedy printed under the findings.
const Fix = "fix the spec: a locked test may assert that a stub is registered, never what it returns; " +
	"or give the test to the owning task. Silence a reviewed pair with <!-- gosplan-lint: allow stub-owner <task> --> in the writer's prompt."

var (
	// placeholder behaviour in prose.
	placeholderRe = regexp.MustCompile(`(?i)\b501\b|not[_ ]implemented|notimplemented|\bunimplemented\b|not yet implemented|not (built|done) yet|\bstub(s|bed)?\b|\btodo!?|\bplaceholder\b`)
	// a line that is about a test.
	testFileRe = regexp.MustCompile(`(?i)(^|[\s` + "`" + `(/])(tests?/[\w./*{},-]+|[\w./-]*_test\.go|[\w./-]*\.(test|spec)\.[jt]sx?|test_\w+\.py)`)
	assertRe   = regexp.MustCompile(`(?i)\bassert`)
	testHeadRe = regexp.MustCompile(`(?i)\btests?\b`)
	headingRe  = regexp.MustCompile(`^#{1,6}\s`)
	fenceRe    = regexp.MustCompile("^\\s*(```|~~~)")
	// a stub contract that reports its owner: owner_task, "owner task id", "<owner>".
	ownerRe = regexp.MustCompile(`(?i)\bowner[_ ](task|id)\b|<owner>|\(owner\)`)
	// an assignment line: a table row or a list item.
	rowRe = regexp.MustCompile(`^\s*(\||[-*+]\s|\d+\.\s)`)
	// a line that forbids rather than asks for an assertion.
	// a line that forbids rather than asks for an assertion, or checks the
	// stub is gone ("grep ... 'stub' ... prints nothing").
	negRe = regexp.MustCompile(`(?i)\b(do not|don't|never|must not|no)\b[^.]{0,60}\b(assert|test|pin)|\bprints? nothing\b|\bfinds? nothing\b|\bno longer\b|\bnot needed\b`)
	// a sentence that forbids asserting stubs.
	waiverRe = regexp.MustCompile(`(?i)\b(do not|don't|never|must not|no test)\b[^.\n]{0,80}\b(assert|test|pin|check)[^.\n]{0,80}(stub|placeholder|501|not[_ ]implemented|unimplemented)`)
	allowRe  = regexp.MustCompile(`gosplan-lint:\s*allow\s+stub-owner\b([^>]*)`)

	// placeholder behaviour in test code.
	// A bare 501 is a status only next to an operator or call ("Levi's 501"
	// is a jean).
	codeMarkerRe = regexp.MustCompile(`NOT_IMPLEMENTED|NotImplemented|not_implemented|not implemented|not built yet|(==|\(|,|:)\s*501\s*[),;]|\b501\s*==|\bunimplemented\b|todo!\(|"stub"|'stub'`)
	// where a test starts, across the languages gosplan projects use.
	testStartRe = regexp.MustCompile(`^\s*(#\[[\w:]*test\b|func Test\w*\(|def test_\w*|(it|test)\(\s*['"` + "`" + `])`)
)

// Spec lints the prompts and sidecars of sp. The tasks it compares are the
// ones in sp, so a filtered spec (a continuation) is linted as it will run.
func Spec(sp *spec.Spec) ([]Finding, error) {
	anc := ancestors(sp)
	prompts := map[string][]line{}
	for _, t := range sp.Tasks {
		b, err := os.ReadFile(t.PromptPath)
		if err != nil {
			return nil, err
		}
		prompts[t.ID] = parse(string(b))
	}
	var out []Finding
	for _, x := range sp.Tasks {
		lines := prompts[x.ID]
		name := filepath.Base(x.PromptPath)
		allowAll, allowed := allows(lines)
		if allowAll {
			continue
		}
		later := func(y spec.Task) bool { return y.ID != x.ID && !anc[x.ID][y.ID] && !allowed[y.ID] }
		seen := map[string]bool{}
		add := func(f Finding) {
			k := f.Rule + "\x00" + f.Owner
			if !seen[k] {
				seen[k] = true
				out = append(out, f)
			}
		}

		// test-asserts-stub
		for i, l := range lines {
			if l.fence && !assertRe.MatchString(l.text) {
				continue
			}
			if !placeholderRe.MatchString(l.text) || !l.testy() || negated(lines, i) {
				continue
			}
			for _, y := range sp.Tasks {
				if !later(y) {
					continue
				}
				if why, ok := names(l.text, y); ok {
					add(Finding{Rule: RuleTestAssertsStub, Writer: x.ID, Owner: y.ID, File: name, Line: l.n, Text: clip(l.text), Evidence: why})
				} else if hasID(l.heading, y.ID) {
					// Headings by id only: a heading that names a file is often
					// "Repair of <file>", not a claim on it.
					add(Finding{Rule: RuleTestAssertsStub, Writer: x.ID, Owner: y.ID, File: name, Line: l.n, Text: clip(l.text), Evidence: "heading " + clip(l.heading)})
				}
			}
		}

		// stub-names-owner
		if !x.AllowNewProtected || waived(lines) {
			continue
		}
		for i, l := range lines {
			if !placeholderRe.MatchString(l.text) || !ownerRe.MatchString(l.text) {
				continue
			}
			for _, y := range sp.Tasks {
				if !later(y) {
					continue
				}
				for _, m := range lines {
					if m.section != lines[i].section || m.n == l.n || !rowRe.MatchString(m.text) || !hasID(m.text, y.ID) {
						continue
					}
					add(Finding{Rule: RuleStubNamesOwner, Writer: x.ID, Owner: y.ID, File: name, Line: l.n, Text: clip(l.text),
						Evidence: fmt.Sprintf("%s:%d: %s", name, m.n, clip(m.text))})
					break
				}
			}
		}
	}
	sortFindings(out)
	return out, nil
}

// File lints one protected file already at the run base: a test block that
// shows placeholder markers and quotes the id of a task in sp.
func File(sp *spec.Spec, path string, content []byte) []Finding {
	ids := map[string]bool{}
	for _, t := range sp.Tasks {
		ids[t.ID] = true
	}
	var out []Finding
	seen := map[string]bool{}
	var block []line
	flush := func() {
		marked := false
		for _, l := range block {
			if codeMarkerRe.MatchString(l.text) {
				marked = true
				break
			}
		}
		if marked {
			for _, l := range block {
				for _, id := range quotedIDs(l.text) {
					if ids[id] && !seen[id] {
						seen[id] = true
						out = append(out, Finding{Rule: RuleBaseTestAssertsStub, Owner: id, File: path, Line: l.n,
							Text: testName(block) + ": " + clip(l.text)})
					}
				}
			}
		}
		block = nil
	}
	sc := bufio.NewScanner(bytes.NewReader(content))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for n := 1; sc.Scan(); n++ {
		t := sc.Text()
		if testStartRe.MatchString(t) {
			flush()
		}
		block = append(block, line{n: n, text: t})
	}
	flush()
	return out
}

// Protected reports whether path matches one of the protected globs.
func Protected(globs []string, path string) bool {
	for _, g := range globs {
		if ok, _ := doublestar.Match(g, path); ok {
			return true
		}
	}
	return false
}

// MayAssert is a cheap pre-filter for File: content that has no placeholder
// marker cannot produce a finding.
func MayAssert(content []byte) bool { return codeMarkerRe.Match(content) }

type line struct {
	n       int
	text    string
	heading string // nearest heading above, "" before the first
	section int    // index of that heading
	fence   bool   // inside a code fence
}

func (l line) testy() bool {
	if testFileRe.MatchString(l.text) || assertRe.MatchString(l.text) {
		return true
	}
	// Under a Tests heading the line must still be about what a test checks,
	// not a command to run.
	return testHeadRe.MatchString(l.heading) && (testHeadRe.MatchString(l.text) || checkRe.MatchString(l.text))
}

var checkRe = regexp.MustCompile(`(?i)\b(expect\w*|returns?|equals?|responds?)\b|==`)

func parse(src string) []line {
	var out []line
	heading, section, fence := "", 0, false
	for i, t := range strings.Split(src, "\n") {
		if fenceRe.MatchString(t) {
			fence = !fence
			continue
		}
		if !fence && headingRe.MatchString(t) {
			heading, section = strings.TrimSpace(t), section+1
			continue
		}
		out = append(out, line{n: i + 1, text: t, heading: heading, section: section, fence: fence})
	}
	return out
}

// names reports whether text refers to task y: by id, or by a path in y's
// scope.
func names(text string, y spec.Task) (string, bool) {
	if hasID(text, y.ID) {
		return "names " + y.ID, true
	}
	for _, g := range y.Scope {
		p := literalPrefix(g)
		if len(p) < 8 || !strings.Contains(p, "/") || strings.Contains(strings.ToLower(p), "test") {
			continue
		}
		if strings.Contains(text, p) {
			return fmt.Sprintf("%s is in %s's scope (%s)", p, y.ID, g), true
		}
	}
	return "", false
}

// hasID reports whether id occurs in s as a token: not inside a longer id,
// version or word ("3.a" in "| 3.a |" or "(3.a fills)", not in "13.a" or
// "3.ab"; a trailing sentence dot is fine).
func hasID(s, id string) bool {
	for from := 0; ; {
		i := strings.Index(s[from:], id)
		if i < 0 {
			return false
		}
		i += from
		j := i + len(id)
		before := i == 0 || !idChar(s[i-1])
		after := j == len(s) || !idChar(s[j]) || (s[j] == '.' && (j+1 == len(s) || !idChar(s[j+1])))
		if before && after {
			return true
		}
		from = i + 1
	}
}

func idChar(c byte) bool {
	return c == '.' || c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

var quotedRe = regexp.MustCompile(`["'` + "`" + `]([0-9]+\.[a-z][a-z0-9]*)["'` + "`" + `]`)

func quotedIDs(s string) []string {
	var out []string
	for _, m := range quotedRe.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

func literalPrefix(glob string) string {
	if i := strings.IndexAny(glob, "*?[{"); i >= 0 {
		return glob[:i]
	}
	return glob
}

func allows(lines []line) (all bool, ids map[string]bool) {
	ids = map[string]bool{}
	for _, l := range lines {
		for _, m := range allowRe.FindAllStringSubmatch(l.text, -1) {
			fields := strings.Fields(strings.TrimSuffix(strings.TrimSpace(m[1]), "--"))
			if len(fields) == 0 {
				all = true
			}
			for _, f := range fields {
				ids[f] = true
			}
		}
	}
	return all, ids
}

// negated reports whether line i, read with the next line (prose wraps),
// forbids the assertion instead of asking for it.
func negated(lines []line, i int) bool {
	s := lines[i].text
	if i+1 < len(lines) {
		s += " " + lines[i+1].text
	}
	return negRe.MatchString(s)
}

func waived(lines []line) bool {
	for _, l := range lines {
		if waiverRe.MatchString(l.text) {
			return true
		}
	}
	return false
}

func ancestors(sp *spec.Spec) map[string]map[string]bool {
	deps := map[string][]string{}
	for _, t := range sp.Tasks {
		deps[t.ID] = t.Deps
	}
	out := map[string]map[string]bool{}
	var walk func(id string, into map[string]bool)
	walk = func(id string, into map[string]bool) {
		for _, d := range deps[id] {
			if !into[d] {
				into[d] = true
				walk(d, into)
			}
		}
	}
	for _, t := range sp.Tasks {
		out[t.ID] = map[string]bool{}
		walk(t.ID, out[t.ID])
	}
	return out
}

func testName(block []line) string {
	fn := regexp.MustCompile(`(?:fn|func|def)\s+(\w+)|(?:it|test)\(\s*['"` + "`" + `]([^'"` + "`" + `]+)`)
	for _, l := range block {
		if m := fn.FindStringSubmatch(l.text); m != nil {
			if m[1] != "" {
				return m[1]
			}
			return m[2]
		}
	}
	return "test"
}

func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		s = s[:157] + "..."
	}
	return s
}

func sortFindings(fs []Finding) {
	sort.SliceStable(fs, func(i, j int) bool {
		a, b := fs[i], fs[j]
		if a.Writer != b.Writer {
			return a.Writer < b.Writer
		}
		if a.Rule != b.Rule {
			return a.Rule < b.Rule
		}
		return a.Owner < b.Owner
	})
}
