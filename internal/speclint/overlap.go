package speclint

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/MaxwellIsaacs/gosplan/internal/spec"
)

// Tree is a base tree the lint reads.
type Tree interface {
	Paths() []string // every file, slash-separated, sorted
	Read(path string) ([]byte, error)
}

type gitTree struct {
	r     gitx.Repo
	base  string
	paths []string
}

func (t *gitTree) Paths() []string { return t.paths }

func (t *gitTree) Read(p string) ([]byte, error) {
	b, err := t.r.Command("show", t.base+":"+p).Output()
	if err != nil {
		return nil, fmt.Errorf("speclint: show %s:%s: %w", t.base, p, err)
	}
	return b, nil
}

// GitTree is commit base of project: its file list from ls-tree, its files
// from git show.
func GitTree(project, base string) (Tree, error) {
	r := gitx.Repo{Dir: project}
	out, err := r.Command("ls-tree", "-r", "-z", "--name-only", base).Output()
	if err != nil {
		return nil, fmt.Errorf("speclint: ls-tree %s: %w", base, err)
	}
	var ps []string
	for _, p := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if p != "" {
			ps = append(ps, p)
		}
	}
	sort.Strings(ps)
	return &gitTree{r: r, base: base, paths: ps}, nil
}

type dirTree struct {
	root  string
	paths []string
}

func (t *dirTree) Paths() []string { return t.paths }

func (t *dirTree) Read(p string) ([]byte, error) {
	return os.ReadFile(filepath.Join(t.root, filepath.FromSlash(p)))
}

// DirTree is the regular files on disk under root, skipping .git (a
// directory, or a worktree's .git file).
func DirTree(root string) (Tree, error) {
	var ps []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" && p != root {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		ps = append(ps, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("speclint: walk %s: %w", root, err)
	}
	sort.Strings(ps)
	return &dirTree{root: root, paths: ps}, nil
}

// concurrency returns a test of whether two tasks of sp can run at the same
// time: neither is a descendant of the other.
func concurrency(sp *spec.Spec) func(a, b string) bool {
	desc := map[string]map[string]bool{}
	for _, t := range sp.Tasks {
		d := map[string]bool{}
		for _, id := range sp.Descendants(t.ID) {
			d[id] = true
		}
		desc[t.ID] = d
	}
	return func(a, b string) bool {
		return a != b && !desc[a][b] && !desc[b][a]
	}
}

// isLiteral reports whether a scope entry names one path: no glob characters.
func isLiteral(s string) bool { return !strings.ContainsAny(s, "*?[{") }

// entryCovers reports whether a scope entry covers path p: equal to it, or
// matching it as a doublestar glob.
func entryCovers(entry, p string) bool {
	if entry == p {
		return true
	}
	ok, _ := doublestar.Match(entry, p)
	return ok
}

func firstCovering(scope []string, p string) (string, bool) {
	for _, e := range scope {
		if entryCovers(e, p) {
			return e, true
		}
	}
	return "", false
}

// Writable is what the verifier lets a task change (internal/verify's
// locked_paths and protected_paths gates): a locked path never; a protected
// path only by a modify its supersedes_tests covers, or by an add with
// allow_new_protected. The zero Writable locks and protects nothing.
type Writable struct {
	Protected []string // globs: the project's protected paths
	Locked    []string // globs: the project's locked paths
}

// modify reports whether t may change p, a file of the base tree.
func (w Writable) modify(t spec.Task, p string) bool {
	if matchAnyGlob(w.Locked, p) {
		return false
	}
	return !matchAnyGlob(w.Protected, p) || matchAnyGlob(t.SupersedesTests, p)
}

// add reports whether t may add p, a path not in the base tree.
func (w Writable) add(t spec.Task, p string) bool {
	if matchAnyGlob(w.Locked, p) {
		return false
	}
	return !matchAnyGlob(w.Protected, p) || t.AllowNewProtected
}

func matchAnyGlob(globs []string, p string) bool {
	for _, g := range globs {
		if entryCovers(g, p) {
			return true
		}
	}
	return false
}

// coverage is the files of the base tree one task's scope covers and the
// verifier lets it change, sorted, each with the first scope entry that
// covers it.
type coverage struct {
	paths []string
	entry map[string]string
}

func covers(t spec.Task, sorted []string, w Writable) coverage {
	c := coverage{entry: map[string]string{}}
	for _, p := range sorted {
		e, ok := firstCovering(t.Scope, p)
		if !ok || !w.modify(t, p) {
			continue
		}
		c.paths = append(c.paths, p)
		c.entry[p] = e
	}
	return c
}

// ScopeConflicts reports each pair of tasks with no dependency path whose
// scopes both cover a file of the base tree (paths) that both may change,
// or both list the same literal path, not in the base tree, that both may
// add: their merges would conflict. "May" is w, the verifier's rules: a
// protected or locked file that a scope covers but its task cannot touch
// conflicts with nothing. Tasks without a scope are not considered.
func ScopeConflicts(sp *spec.Spec, paths []string, w Writable) []ScopeFinding {
	sorted := append([]string(nil), paths...)
	sort.Strings(sorted)
	inTree := make(map[string]bool, len(sorted))
	for _, p := range sorted {
		inTree[p] = true
	}
	cov := map[string]coverage{}
	for _, t := range sp.Tasks {
		if t.Scope != nil {
			cov[t.ID] = covers(t, sorted, w)
		}
	}
	concurrent := concurrency(sp)
	var out []ScopeFinding
	for i, a := range sp.Tasks {
		if a.Scope == nil {
			continue
		}
		for _, b := range sp.Tasks[i+1:] {
			if b.Scope == nil || !concurrent(a.ID, b.ID) {
				continue
			}
			if f, ok := existingConflict(a, b, cov[a.ID], cov[b.ID]); ok {
				out = append(out, f)
				continue
			}
			if f, ok := newFileConflict(a, b, inTree, w); ok {
				out = append(out, f)
			}
		}
	}
	return out
}

func existingConflict(a, b spec.Task, ca, cb coverage) (ScopeFinding, bool) {
	var first string
	n := 0
	for _, p := range ca.paths {
		if _, ok := cb.entry[p]; !ok {
			continue
		}
		if n == 0 {
			first = p
		}
		n++
	}
	if n == 0 {
		return ScopeFinding{}, false
	}
	return ScopeFinding{a.ID, fmt.Sprintf("scope conflict: tasks %s (%s) and %s (%s) can run at the same time and both cover %s (%d file(s) of the base tree): their merges would conflict; add a dependency between them or split the scopes (or relaunch with --skip-preflight)",
		a.ID, ca.entry[first], b.ID, cb.entry[first], first, n)}, true
}

func newFileConflict(a, b spec.Task, inTree map[string]bool, w Writable) (ScopeFinding, bool) {
	for _, e := range a.Scope {
		if !isLiteral(e) || inTree[e] || !w.add(a, e) || !w.add(b, e) {
			continue
		}
		for _, f := range b.Scope {
			if f == e {
				return ScopeFinding{a.ID, fmt.Sprintf("scope conflict: tasks %s (%s) and %s (%s) can run at the same time and both name %s, which is not in the base tree: both would add it and their merges would conflict; add a dependency between them or split the scopes (or relaunch with --skip-preflight)",
					a.ID, e, b.ID, e, e)}, true
			}
		}
	}
	return ScopeFinding{}, false
}

// globOverlaps flags a literal scope entry of one task matched by a glob of
// another task that can run at the same time. Spec only: it cannot tell an
// existing file from a new one (ScopeConflicts refuses the existing ones).
func globOverlaps(sp *spec.Spec, concurrent func(a, b string) bool) []ScopeFinding {
	var out []ScopeFinding
	for _, a := range sp.Tasks {
		for _, lit := range a.Scope {
			if !isLiteral(lit) {
				continue
			}
			for _, b := range sp.Tasks {
				if !concurrent(a.ID, b.ID) {
					continue
				}
				for _, g := range b.Scope {
					if isLiteral(g) {
						continue
					}
					if ok, _ := doublestar.Match(g, lit); ok {
						out = append(out, ScopeFinding{a.ID, fmt.Sprintf("scope entry %s of %s is matched by %s of %s, which can run at the same time: integration conflict", lit, a.ID, g, b.ID)})
					}
				}
			}
		}
	}
	return out
}
