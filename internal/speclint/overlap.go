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
// time: neither reaches the other through its dependencies.
func concurrency(sp *spec.Spec) func(a, b string) bool {
	deps := map[string][]string{}
	for _, t := range sp.Tasks {
		deps[t.ID] = t.Deps
	}
	var reach func(a, b string, seen map[string]bool) bool
	reach = func(a, b string, seen map[string]bool) bool {
		for _, d := range deps[a] {
			if d == b {
				return true
			}
			if !seen[d] {
				seen[d] = true
				if reach(d, b, seen) {
					return true
				}
			}
		}
		return false
	}
	return func(a, b string) bool {
		return a != b && !reach(a, b, map[string]bool{}) && !reach(b, a, map[string]bool{})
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

// ScopeConflicts reports each pair of tasks with no dependency path whose
// scopes both cover a file of the base tree (paths), or both list the same
// literal path for a file not in it: their merges would conflict. Tasks
// without a scope are not considered.
func ScopeConflicts(sp *spec.Spec, paths []string) []ScopeFinding {
	sorted := append([]string(nil), paths...)
	sort.Strings(sorted)
	inTree := make(map[string]bool, len(sorted))
	for _, p := range sorted {
		inTree[p] = true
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
			if f, ok := existingConflict(a, b, sorted); ok {
				out = append(out, f)
				continue
			}
			if f, ok := newFileConflict(a, b, inTree); ok {
				out = append(out, f)
			}
		}
	}
	return out
}

func existingConflict(a, b spec.Task, sorted []string) (ScopeFinding, bool) {
	var first, ea, eb string
	n := 0
	for _, p := range sorted {
		x, ok := firstCovering(a.Scope, p)
		if !ok {
			continue
		}
		y, ok := firstCovering(b.Scope, p)
		if !ok {
			continue
		}
		if n == 0 {
			first, ea, eb = p, x, y
		}
		n++
	}
	if n == 0 {
		return ScopeFinding{}, false
	}
	return ScopeFinding{a.ID, fmt.Sprintf("scope conflict: tasks %s (%s) and %s (%s) can run at the same time and both cover %s (%d file(s) of the base tree): their merges would conflict; add a dependency between them or split the scopes (or relaunch with --skip-preflight)",
		a.ID, ea, b.ID, eb, first, n)}, true
}

func newFileConflict(a, b spec.Task, inTree map[string]bool) (ScopeFinding, bool) {
	for _, e := range a.Scope {
		if !isLiteral(e) || inTree[e] {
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
