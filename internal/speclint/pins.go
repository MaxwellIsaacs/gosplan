// Rule exact-set-pin (OPERATION_MATERIA, 2026-12-05). A protected test that
// asserts a collection equals an exact literal list fails as soon as a task
// adds a member to it, and the task cannot edit the test. MATERIA:
// tests/sale_photos.rs asserted migrate::run returns exactly vec![502, 503],
// the two files of migrations/, and the task adding migration 601 blocked.
// Flagging every exact collection assertion is useless (57 findings on
// Gosplan's own tree), so the rule fires only when three mechanical facts
// hold at once:
//
//   - pin: a protected test line asserts equality between an expression and
//     a literal collection of two or more scalars (assert_eq! with vec![..],
//     [..] or &[..]; reflect.DeepEqual, slices.Equal, cmp.Equal with a
//     []T{..}; strings.Join(x, "sep") compared with a string; Python
//     assert x == [..] and assertEqual; JS/TS expect(x).toEqual([..]));
//   - family: at least two of its elements are each the token at position i
//     of a distinct non-protected file of one directory whose basenames,
//     split on _ . -, share the tokens before i and the extension
//     (migrations/502_sale_photos.sql, migrations/503_sale_photos_index.sql);
//   - growth: a task names, in its scope or backticked in its prompt, a new
//     path of that family with a new literal token at position i
//     (migrations/601_*.sql).
//
// Known limits, all missed:
//   - an in-code enum pin with no file family (for example
//     [RATE_LIMITED RETRY_STORM SAME_FAILURE] in
//     internal/budget/breakers_test.go);
//   - a prompt that says "add migration 601" without naming a path;
//   - an assertion split over several lines (rustfmt's assert_eq! past 100
//     columns): pins are read one line at a time;
//   - a collection of whole basenames (vec!["502_a.sql", "503_b.sql"]):
//     families are indexed by token, not by basename.

package speclint

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/MaxwellIsaacs/gosplan/internal/spec"
	"github.com/MaxwellIsaacs/gosplan/internal/verify"
)

// RuleExactSetPin names the exact-set-pin rule in its findings.
const RuleExactSetPin = "exact-set-pin"

// Pin is a protected test line that asserts a collection equals an exact
// literal list.
type Pin struct {
	File  string
	Line  int // 1-based
	Expr  string
	Elems []string // unquoted
}

// family is a set of sibling files whose basename token at position Pos
// varies: (Dir, Prefix tokens, Ext, Pos).
type family struct {
	Dir, Prefix, Ext string
	Pos              int
}

// ExactSetPins reports, for each pair (pin, task), a protected test in tree
// that pins an exact literal collection and a task of sp that adds a member
// to that collection's file family. protected are the protected globs. A
// finding is dropped when the task's supersedes_tests covers the test and
// the test is not under verify.DefaultLocked.
func ExactSetPins(tree Tree, protected []string, sp *spec.Spec) []ScopeFinding {
	return ExactSetPinsLocked(tree, protected, verify.DefaultLocked, sp)
}

// ExactSetPinsLocked is ExactSetPins with the project's locked globs: a
// locked test is never waived by supersedes_tests.
func ExactSetPinsLocked(tree Tree, protected, locked []string, sp *spec.Spec) []ScopeFinding {
	pins := FindPins(tree, protected)
	if len(pins) == 0 {
		return nil
	}
	idx := newFamilyIndex(tree, protected)
	var out []ScopeFinding
	for _, p := range pins {
		fams := idx.families(p)
		if len(fams) == 0 {
			continue
		}
		for _, t := range sp.Tasks {
			if Protected(t.SupersedesTests, p.File) && !Protected(locked, p.File) {
				continue
			}
			for _, c := range taskPaths(t) {
				f, ok := idx.grows(fams, c)
				if !ok {
					continue
				}
				out = append(out, ScopeFinding{t.ID, fmt.Sprintf("%s: %s:%d pins %s to exactly [%s]; task %s adds %s to %s (members %s): the test fails once %s lands; give %s supersedes_tests for %s, or relax the test to a subset check in a human commit before the run",
					RuleExactSetPin, p.File, p.Line, p.Expr, strings.Join(p.Elems, " "), t.ID, c, f.Dir, strings.Join(idx.memberList(f), " "), t.ID, t.ID, p.File)})
				break
			}
		}
	}
	return out
}

// taskPaths are the paths a task names: its scope entries, then the
// backticked paths of its prompt, each in order.
func taskPaths(t spec.Task) []string {
	out := append([]string(nil), t.Scope...)
	b, err := os.ReadFile(t.PromptPath)
	if err != nil {
		return out
	}
	for _, m := range tickRE.FindAllStringSubmatch(string(b), -1) {
		if p := m[1]; strings.Contains(p, "/") && !strings.HasPrefix(p, "/") && !strings.HasSuffix(p, "/") {
			out = append(out, p)
		}
	}
	return out
}

// FindPins returns the exact-collection pins of the protected files of
// tree, skipping testdata (data, not tests), binary files and files it
// cannot read.
func FindPins(tree Tree, protected []string) []Pin {
	var out []Pin
	for _, p := range tree.Paths() {
		if !Protected(protected, p) || strings.Contains(p, "/testdata/") || strings.HasPrefix(p, "testdata/") {
			continue
		}
		lang := pinLang(p)
		if lang == "" {
			continue
		}
		b, err := tree.Read(p)
		if err != nil || bytes.IndexByte(b, 0) >= 0 {
			continue
		}
		for i, l := range strings.Split(string(b), "\n") {
			if expr, elems, ok := pinLine(lang, l); ok {
				out = append(out, Pin{File: p, Line: i + 1, Expr: expr, Elems: elems})
			}
		}
	}
	return out
}

func pinLang(p string) string {
	switch path.Ext(p) {
	case ".rs":
		return "rust"
	case ".go":
		return "go"
	case ".py":
		return "python"
	case ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs":
		return "js"
	}
	return ""
}

var (
	rustCollRE  = regexp.MustCompile(`^(?:vec!\s*)?&?\[(.*)\]$`)
	goCollRE    = regexp.MustCompile(`^\[\][\w.*]+\{(.*)\}$`)
	listCollRE  = regexp.MustCompile(`^\[(.*)\]$`)
	scalarRE    = regexp.MustCompile(`^(?:"[^"\\]*"|'[^'\\]*'|` + "`[^`]*`" + `|[A-Za-z0-9_./:-]+)$`)
	goEqualRE   = regexp.MustCompile(`\b(?:reflect\.DeepEqual|slices\.Equal|cmp\.Equal)\(`)
	goJoinRE    = regexp.MustCompile(`(strings\.Join\(([^()]*(?:\([^()]*\))?[^()]*),\s*"([^"]+)"\))\s*[!=]=\s*"([^"]*)"`)
	goJoinRevRE = regexp.MustCompile(`"([^"]*)"\s*[!=]=\s*(strings\.Join\(([^()]*(?:\([^()]*\))?[^()]*),\s*"([^"]+)"\))`)
	pyAssertRE  = regexp.MustCompile(`^\s*assert\s+(.+)$`)
	pyEqualRE   = regexp.MustCompile(`\bassertEqual\(`)
	jsExpectRE  = regexp.MustCompile(`\bexpect\(`)
	jsToEqualRE = regexp.MustCompile(`^\.(?:toEqual|toStrictEqual)\(`)
)

// pinLine reports whether line l of a file in language lang pins an
// expression to an exact literal collection, and returns the expression and
// the unquoted elements.
func pinLine(lang, l string) (string, []string, bool) {
	switch lang {
	case "rust":
		if i := strings.Index(l, "assert_eq!("); i >= 0 {
			return pairPin(l[i+len("assert_eq!("):], rustCollRE)
		}
	case "go":
		if m := goJoinRE.FindStringSubmatch(l); m != nil {
			return joinPin(m[1], m[3], m[4])
		}
		if m := goJoinRevRE.FindStringSubmatch(l); m != nil {
			return joinPin(m[2], m[4], m[1])
		}
		if loc := goEqualRE.FindStringIndex(l); loc != nil {
			return pairPin(l[loc[1]:], goCollRE)
		}
	case "python":
		if loc := pyEqualRE.FindStringIndex(l); loc != nil {
			return pairPin(l[loc[1]:], listCollRE)
		}
		if m := pyAssertRE.FindStringSubmatch(l); m != nil {
			args, _ := splitTop(m[1], 0)
			if len(args) == 0 {
				return "", nil, false
			}
			sides := strings.SplitN(args[0], "==", 2)
			if len(sides) != 2 || strings.Contains(sides[1], "==") {
				return "", nil, false
			}
			return sidesPin(strings.TrimSpace(sides[0]), strings.TrimSpace(sides[1]), listCollRE)
		}
	case "js":
		loc := jsExpectRE.FindStringIndex(l)
		if loc == nil {
			return "", nil, false
		}
		args, n := splitTop(l[loc[1]:], ')')
		if n < 0 || len(args) != 1 {
			return "", nil, false
		}
		rest := l[loc[1]+n+1:]
		m := jsToEqualRE.FindString(rest)
		if m == "" {
			return "", nil, false
		}
		want, k := splitTop(rest[len(m):], ')')
		if k < 0 || len(want) != 1 {
			return "", nil, false
		}
		if elems, ok := collection(want[0], listCollRE); ok {
			return args[0], elems, true
		}
	}
	return "", nil, false
}

// pairPin reads the arguments of a call (s starts after its open paren) and
// checks its first two for an expression and a literal collection.
func pairPin(s string, coll *regexp.Regexp) (string, []string, bool) {
	args, n := splitTop(s, ')')
	if n < 0 || len(args) < 2 {
		return "", nil, false
	}
	a, b := args[0], args[1]
	return sidesPin(a, b, coll)
}

func sidesPin(a, b string, coll *regexp.Regexp) (string, []string, bool) {
	if elems, ok := collection(b, coll); ok && !isCollection(a, coll) && a != "" {
		return a, elems, true
	}
	if elems, ok := collection(a, coll); ok && !isCollection(b, coll) && b != "" {
		return b, elems, true
	}
	return "", nil, false
}

func isCollection(s string, coll *regexp.Regexp) bool { return coll.MatchString(s) }

func joinPin(expr, sep, joined string) (string, []string, bool) {
	elems := strings.Split(joined, sep)
	if len(elems) < 2 {
		return "", nil, false
	}
	for _, e := range elems {
		if e == "" || !scalarRE.MatchString(e) {
			return "", nil, false
		}
	}
	return expr, elems, true
}

// collection parses s as a literal collection of two or more scalars.
func collection(s string, coll *regexp.Regexp) ([]string, bool) {
	m := coll.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return nil, false
	}
	parts, n := splitTop(m[1], 0)
	if n < 0 {
		return nil, false
	}
	var elems []string
	for i, p := range parts {
		if p == "" && i == len(parts)-1 {
			continue // trailing comma
		}
		if !scalarRE.MatchString(p) {
			return nil, false
		}
		if len(p) >= 2 && strings.ContainsRune("\"'`", rune(p[0])) {
			p = p[1 : len(p)-1]
		}
		elems = append(elems, p)
	}
	if len(elems) < 2 {
		return nil, false
	}
	return elems, true
}

// splitTop splits s at its top-level commas (outside brackets and quotes),
// trimming each part. With end != 0 it stops at the first unmatched end
// byte and returns its index (-1 when there is none); with end == 0 it
// reads all of s and returns len(s), or -1 when the brackets do not balance.
func splitTop(s string, end byte) ([]string, int) {
	var parts []string
	depth, start := 0, 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' && quote != '`' {
				i++
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'', '`':
			quote = c
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth == 0 {
				if end != 0 && c == end {
					return append(parts, strings.TrimSpace(s[start:i])), i
				}
				return nil, -1
			}
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	if end != 0 || depth != 0 || quote != 0 {
		return nil, -1
	}
	return append(parts, strings.TrimSpace(s[start:])), len(s)
}

// familyIndex holds the families of the non-protected files of a tree.
type familyIndex struct {
	files   map[string]bool
	byTok   map[string][]family        // token -> families with it as a member
	members map[family]map[string]bool // family -> member tokens
}

func nameTokens(base string) []string {
	return strings.FieldsFunc(base, func(r rune) bool { return r == '_' || r == '.' || r == '-' })
}

func newFamilyIndex(tree Tree, protected []string) *familyIndex {
	idx := &familyIndex{files: map[string]bool{}, byTok: map[string][]family{}, members: map[family]map[string]bool{}}
	for _, p := range tree.Paths() {
		idx.files[p] = true
		if Protected(protected, p) {
			continue
		}
		toks := nameTokens(path.Base(p))
		if len(toks) < 2 {
			continue
		}
		ext := toks[len(toks)-1]
		for i := 0; i < len(toks)-1; i++ {
			f := family{path.Dir(p), strings.Join(toks[:i], "\x00"), ext, i}
			if idx.members[f] == nil {
				idx.members[f] = map[string]bool{}
			}
			if !idx.members[f][toks[i]] {
				idx.members[f][toks[i]] = true
				idx.byTok[toks[i]] = append(idx.byTok[toks[i]], f)
			}
		}
	}
	return idx
}

// families returns the families of which at least two distinct elements of
// the pin are members, in a fixed order.
func (idx *familyIndex) families(p Pin) []family {
	count := map[family]int{}
	seen := map[string]bool{}
	for _, e := range p.Elems {
		if seen[e] {
			continue
		}
		seen[e] = true
		for _, f := range idx.byTok[e] {
			count[f]++
		}
	}
	var out []family
	for f, n := range count {
		if n >= 2 {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Dir != b.Dir {
			return a.Dir < b.Dir
		}
		if a.Pos != b.Pos {
			return a.Pos < b.Pos
		}
		if a.Prefix != b.Prefix {
			return a.Prefix < b.Prefix
		}
		return a.Ext < b.Ext
	})
	return out
}

// grows returns the first family that path c adds a new literal member to.
func (idx *familyIndex) grows(fams []family, c string) (family, bool) {
	if idx.files[c] {
		return family{}, false
	}
	toks := nameTokens(path.Base(c))
	for _, f := range fams {
		if path.Dir(c) != f.Dir || len(toks) < f.Pos+2 || toks[len(toks)-1] != f.Ext || strings.Join(toks[:f.Pos], "\x00") != f.Prefix {
			continue
		}
		if t := toks[f.Pos]; isLiteral(t) && !idx.members[f][t] {
			return f, true
		}
	}
	return family{}, false
}

func (idx *familyIndex) memberList(f family) []string {
	var out []string
	for t := range idx.members[f] {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}
