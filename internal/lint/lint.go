// Package lint finds tests that pin provisional behaviour before a run
// starts (tests added during the run are caught by verify's protected_paths
// gate, using the same markers from internal/stubpin). A protected test (any *_test.go, tests/**, testdata/**, or a
// project protected glob) can be modified by no task unless that task's
// sidecar lists it in supersedes_tests; a locked file by no task at all.
// When such a test asserts a stub ("not built yet", a 501, a data-stub
// attribute, an exact table set), every later task that must make the stub
// real is blocked at the protected_paths gate. The 2026-11-26 audit of every
// run on the homelab found about 15 of 19 GOSPLAN_BLOCKED events were this.
//
// The lint reads the files at the run base through git (never the working
// tree) and reports file:line, the marker, which tasks could have superseded
// it and which task prompts look related. A finding is waived only when some
// task's supersedes_tests covers the file. It is a hint for the operator; it
// decides nothing about a verdict.
package lint

import (
	"context"
	"fmt"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/MaxwellIsaacs/gosplan/internal/spec"
	"github.com/MaxwellIsaacs/gosplan/internal/stubpin"
	"github.com/MaxwellIsaacs/gosplan/internal/verify"
)

// Markers is the shared marker list (internal/stubpin), re-exported so the
// lint's callers and tests keep one name for it.
var Markers = stubpin.Markers

// Policy: file limits. A file over MaxFileBytes or with a NUL in its first
// SniffBytes is skipped (recorded in Report.Skipped): fixtures that large,
// or binary, are not test source a marker regexp says anything about.
const (
	MaxFileBytes = 1 << 20 // 1 MiB: the largest hand-written test file seen in the audited repos was under 200 KiB
	SniffBytes   = 8000    // git's own binary sniff window (buffer_is_binary)
)

// Finding is one marker hit in a file no task may change.
type Finding struct {
	Path       string `json:"path"`
	Line       int    `json:"line"`
	Kind       string `json:"kind"`       // stub_marker | exact_set
	Marker     string `json:"marker"`     // the matched text
	Basis      string `json:"basis"`      // why this marker is in the list
	Text       string `json:"text"`       // the line, trimmed
	Protection string `json:"protection"` // protected | locked
	// SupersededBy are the tasks whose supersedes_tests cover Path. A
	// non-empty list waives the finding, unless the file is locked.
	SupersededBy []string `json:"superseded_by"`
	// Relevant are tasks whose prompt names the file's stem or whose scope
	// matches the file: the ones most likely to need the change.
	Relevant []string `json:"relevant"`
}

// Waived reports whether some task may modify the file. A locked file is
// never waived: no sidecar can unlock it.
func (f Finding) Waived() bool { return f.Protection == "protected" && len(f.SupersededBy) > 0 }

// Location is path:line.
func (f Finding) Location() string { return fmt.Sprintf("%s:%d", f.Path, f.Line) }

// Report is the lint result for one spec at one base.
type Report struct {
	Base     string    `json:"base"`
	Scanned  []string  `json:"scanned"` // files read, in tree order
	Skipped  []string  `json:"skipped"` // files not read, with the reason
	Findings []Finding `json:"findings"`
}

// Unwaived returns the findings no task's supersedes_tests covers.
func (r Report) Unwaived() []Finding {
	var out []Finding
	for _, f := range r.Findings {
		if !f.Waived() {
			out = append(out, f)
		}
	}
	return out
}

// Run lints the protected test files of project at base (a full SHA)
// against sp; a protected file that is also locked is reported as locked.
// Tests a task adds during the run are checked at that task's verify
// (protected_paths), since they do not exist at the base.
func Run(ctx context.Context, project, base string, sp *spec.Spec) (Report, error) {
	rep := Report{Base: base}
	if err := gitx.RequireFullSHA(base); err != nil {
		return rep, fmt.Errorf("lint: base: %w", err)
	}
	repo := gitx.Repo{Dir: project}
	cfg, err := verify.LoadConfig(repo, base)
	if err != nil {
		return rep, err
	}
	protected := cfg.Protected()
	locked := cfg.Verify.Locked.Paths
	files, err := repo.ListFiles(base)
	if err != nil {
		return rep, fmt.Errorf("lint: list files at %s: %w", base, err)
	}
	prompts, err := loadPrompts(sp)
	if err != nil {
		return rep, err
	}
	for _, p := range files {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		// Only test files can pin behaviour: a file must match a protected
		// glob (the default test globs or the project's). Locked docs and
		// vendored reference code are prose, and on the claude-hop base they
		// were all of the lint's false positives.
		if !matchAny(protected, p) {
			continue
		}
		protection := "protected"
		if matchAny(locked, p) {
			protection = "locked"
		}
		src, ok, err := repo.ShowFile(base, p)
		if err != nil {
			return rep, fmt.Errorf("lint: read %s at %s: %w", p, base, err)
		}
		if !ok {
			continue
		}
		if len(src) > MaxFileBytes {
			rep.Skipped = append(rep.Skipped, p+": over 1 MiB")
			continue
		}
		if strings.IndexByte(src[:min(len(src), SniffBytes)], 0) >= 0 {
			rep.Skipped = append(rep.Skipped, p+": binary")
			continue
		}
		rep.Scanned = append(rep.Scanned, p)
		var supersededBy []string
		if sp != nil {
			for _, t := range sp.Tasks {
				if matchAny(t.SupersedesTests, p) {
					supersededBy = append(supersededBy, t.ID)
				}
			}
		}
		relevant := relevantTasks(sp, prompts, p)
		for _, h := range stubpin.Scan(src) {
			rep.Findings = append(rep.Findings, Finding{
				Path: p, Line: h.Line, Kind: h.Kind, Marker: h.Marker, Basis: h.Basis,
				Text: h.Text, Protection: protection,
				SupersededBy: supersededBy, Relevant: relevant,
			})
		}
	}
	return rep, nil
}

func matchAny(globs []string, p string) bool {
	for _, g := range globs {
		if ok, _ := doublestar.Match(g, p); ok {
			return true
		}
	}
	return false
}

// loadPrompts reads every task prompt, lower-cased, for relevance hints.
func loadPrompts(sp *spec.Spec) (map[string]string, error) {
	out := map[string]string{}
	if sp == nil {
		return out, nil
	}
	for _, t := range sp.Tasks {
		b, err := os.ReadFile(t.PromptPath)
		if err != nil {
			return nil, fmt.Errorf("lint: %w", err)
		}
		out[t.ID] = strings.ToLower(string(b))
	}
	return out, nil
}

// stemRE strips test decorations from a file name so test_migrations.py,
// migrations_test.go and migrations.spec.ts all give "migrations".
var stemRE = regexp.MustCompile(`(?i)^(test_|test-)|(_test|-test|\.test|\.spec|_spec|-spec)$`)

// Policy: a stem shorter than MinStem ("cli", "app") matches too many
// prompts to say anything; such files get only the scope hint.
const MinStem = 4

// relevantTasks lists tasks whose prompt names the file's stem or whose
// scope globs match the file, in spec order.
func relevantTasks(sp *spec.Spec, prompts map[string]string, p string) []string {
	if sp == nil {
		return nil
	}
	name := path.Base(p)
	if i := strings.IndexByte(name, '.'); i > 0 {
		name = name[:i]
	}
	stem := strings.ToLower(stemRE.ReplaceAllString(name, ""))
	var out []string
	for _, t := range sp.Tasks {
		hit := matchAny(t.Scope, p)
		if !hit && len(stem) >= MinStem {
			hit = strings.Contains(prompts[t.ID], stem)
		}
		if hit {
			out = append(out, t.ID)
		}
	}
	return out
}

// Text renders the report for a terminal: one block per finding, then a
// summary line. Waived findings are listed after the others.
func (r Report) Text() string {
	var b strings.Builder
	un := r.Unwaived()
	var waived []Finding
	for _, f := range r.Findings {
		if f.Waived() {
			waived = append(waived, f)
		}
	}
	write := func(f Finding) {
		fmt.Fprintf(&b, "%s: %s %q (%s)\n    %s\n", f.Location(), f.Kind, f.Marker, f.Protection, f.Text)
		switch {
		case f.Protection == "locked":
			b.WriteString("    locked: no task can change this file; fix it in a human commit before the run\n")
		case len(f.SupersededBy) > 0:
			fmt.Fprintf(&b, "    waived: supersedes_tests of %s covers it\n", strings.Join(f.SupersededBy, " "))
		default:
			b.WriteString("    no task may modify this file: add it to supersedes_tests of the task that makes the behaviour real, or fix the test before the run\n")
		}
		if len(f.Relevant) > 0 {
			fmt.Fprintf(&b, "    likely relevant: %s\n", strings.Join(f.Relevant, " "))
		}
		fmt.Fprintf(&b, "    basis: %s\n", f.Basis)
	}
	for _, f := range un {
		write(f)
	}
	for _, f := range waived {
		write(f)
	}
	fmt.Fprintf(&b, "stub-pinning lint at %s: %d file(s) scanned, %d skipped, %d finding(s), %d unwaived\n",
		short(r.Base), len(r.Scanned), len(r.Skipped), len(r.Findings), len(un))
	return b.String()
}

// Summary is the one-line form for preflight output.
func (r Report) Summary() string {
	un := r.Unwaived()
	files := map[string]bool{}
	for _, f := range un {
		files[f.Path] = true
	}
	names := make([]string, 0, len(files))
	for p := range files {
		names = append(names, p)
	}
	sort.Strings(names)
	return fmt.Sprintf("%d provisional-behaviour marker(s) in %d test file(s) no task may change: %s",
		len(un), len(files), strings.Join(names, ", "))
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
