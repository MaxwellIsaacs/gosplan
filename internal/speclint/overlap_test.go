package speclint

import (
	"path/filepath"
	"strings"
	"testing"
)

func scopeStrings(fs []ScopeFinding) string {
	var s []string
	for _, f := range fs {
		s = append(s, f.String())
	}
	return strings.Join(s, "\n")
}

// TestScopesGlobOverlap: a literal entry of one task matched by a glob of a
// concurrent task is advice; on a dependency path it is not.
func TestScopesGlobOverlap(t *testing.T) {
	sp := writeScopeSpec(t, map[string]string{
		"sequence.txt":  "1.a -> (2.a || 2.b)\n",
		"1.a.md":        "# 1.a\n",
		"1.a.task.toml": `scope = ["src/db/pool.go"]` + "\n",
		"2.a.md":        "# 2.a\n",
		"2.a.task.toml": `scope = ["src/api/*_handler.go"]` + "\n",
		"2.b.md":        "# 2.b\n",
		"2.b.task.toml": `scope = ["src/api/new_handler.go"]` + "\n",
	})
	all := scopeStrings(Scopes(sp))
	if !strings.Contains(all, "2.b: scope entry src/api/new_handler.go of 2.b is matched by src/api/*_handler.go of 2.a, which can run at the same time: integration conflict") {
		t.Errorf("glob overlap missing:\n%s", all)
	}

	sp = writeScopeSpec(t, map[string]string{
		"sequence.txt":  "1.a -> 2.a -> 3.a\n",
		"1.a.md":        "# 1.a\n",
		"1.a.task.toml": `scope = ["src/**"]` + "\n",
		"2.a.md":        "# 2.a\n",
		"2.a.task.toml": `scope = ["src/api/*_handler.go"]` + "\n",
		"3.a.md":        "# 3.a\n",
		"3.a.task.toml": `scope = ["src/api/new_handler.go"]` + "\n",
	})
	if fs := Scopes(sp); len(fs) != 0 {
		t.Errorf("one dependency path flagged:\n%s", scopeStrings(fs))
	}
}

func TestScopeConflicts(t *testing.T) {
	base := []string{"src/db/pool.go", "src/api/routes.go", "src/api/util.go", "README"}

	// Two globs covering an existing file.
	sp := writeScopeSpec(t, map[string]string{
		"sequence.txt":  "1.a -> (2.a || 2.b)\n",
		"1.a.md":        "# 1.a\n",
		"2.a.md":        "# 2.a\n",
		"2.a.task.toml": `scope = ["src/api/*.go"]` + "\n",
		"2.b.md":        "# 2.b\n",
		"2.b.task.toml": `scope = ["src/**/routes.go"]` + "\n",
	})
	fs := ScopeConflicts(sp, base, Writable{})
	want := "2.a: scope conflict: tasks 2.a (src/api/*.go) and 2.b (src/**/routes.go) can run at the same time and both cover src/api/routes.go (1 file(s) of the base tree)"
	if len(fs) != 1 || !strings.HasPrefix(fs[0].String(), want) {
		t.Errorf("got:\n%s\nwant prefix %s", scopeStrings(fs), want)
	}

	// The count, and the first file in sorted order.
	sp = writeScopeSpec(t, map[string]string{
		"sequence.txt":  "(1.a || 1.b)\n",
		"1.a.md":        "# 1.a\n",
		"1.a.task.toml": `scope = ["src/**"]` + "\n",
		"1.b.md":        "# 1.b\n",
		"1.b.task.toml": `scope = ["src/api/util.go", "src/api/*.go"]` + "\n",
	})
	fs = ScopeConflicts(sp, base, Writable{})
	if len(fs) != 1 || !strings.Contains(fs[0].Msg, "tasks 1.a (src/**) and 1.b (src/api/*.go) can run at the same time and both cover src/api/routes.go (2 file(s) of the base tree)") {
		t.Errorf("got:\n%s", scopeStrings(fs))
	}

	// An unscoped task is not considered (1.a has no sidecar scope).
	sp = writeScopeSpec(t, map[string]string{
		"sequence.txt":  "(1.a || 1.b)\n",
		"1.a.md":        "# 1.a\n",
		"1.b.md":        "# 1.b\n",
		"1.b.task.toml": `scope = ["src/api/routes.go"]` + "\n",
	})
	if fs := ScopeConflicts(sp, base, Writable{}); len(fs) != 0 {
		t.Errorf("unscoped task: got\n%s", scopeStrings(fs))
	}

	// One dependency path.
	sp = writeScopeSpec(t, map[string]string{
		"sequence.txt":  "1.a -> 2.a -> 3.a\n",
		"1.a.md":        "# 1.a\n",
		"2.a.md":        "# 2.a\n",
		"2.a.task.toml": `scope = ["src/api/*.go"]` + "\n",
		"3.a.md":        "# 3.a\n",
		"3.a.task.toml": `scope = ["src/**/routes.go"]` + "\n",
	})
	if fs := ScopeConflicts(sp, base, Writable{}); len(fs) != 0 {
		t.Errorf("dependency path: got\n%s", scopeStrings(fs))
	}

	// The same literal new file: refused. A glob matching it: not.
	sp = writeScopeSpec(t, map[string]string{
		"sequence.txt":  "(1.a || 1.b || 1.c)\n",
		"1.a.md":        "# 1.a\n",
		"1.a.task.toml": `scope = ["src/api/new_handler.go"]` + "\n",
		"1.b.md":        "# 1.b\n",
		"1.b.task.toml": `scope = ["src/api/new_handler.go"]` + "\n",
		"1.c.md":        "# 1.c\n",
		"1.c.task.toml": `scope = ["src/api/*_handler.go"]` + "\n",
	})
	fs = ScopeConflicts(sp, base, Writable{})
	want = "1.a: scope conflict: tasks 1.a (src/api/new_handler.go) and 1.b (src/api/new_handler.go) can run at the same time and both name src/api/new_handler.go, which is not in the base tree"
	if len(fs) != 1 || !strings.HasPrefix(fs[0].String(), want) {
		t.Errorf("got:\n%s\nwant prefix %s", scopeStrings(fs), want)
	}
}

// A file both scopes cover but neither task may change (protected without
// supersedes_tests, or locked) conflicts with nothing; one both may change
// does. A new literal path that is protected conflicts only when both
// tasks may add it.
func TestScopeConflictsWritable(t *testing.T) {
	base := []string{"tests/common/mod.rs", "nightrunner.toml", "src/x.rs"}
	w := Writable{Protected: []string{"tests/**"}, Locked: []string{"nightrunner.toml"}}
	sp := writeScopeSpec(t, map[string]string{
		"sequence.txt":  "(2.a || 2.b)\n",
		"2.a.md":        "# 2.a\n",
		"2.a.task.toml": `scope = ["tests/**", "nightrunner.toml", "src/a.rs"]` + "\nallow_new_protected = true\n",
		"2.b.md":        "# 2.b\n",
		"2.b.task.toml": `scope = ["tests/**", "nightrunner.toml", "src/b.rs"]` + "\nallow_new_protected = true\n",
	})
	if fs := ScopeConflicts(sp, base, w); len(fs) != 0 {
		t.Errorf("unwritable files refused:\n%s", scopeStrings(fs))
	}
	if fs := ScopeConflicts(sp, base, Writable{}); len(fs) != 1 {
		t.Errorf("without the verifier's rules: got\n%s\nwant one conflict", scopeStrings(fs))
	}

	// supersedes_tests makes the protected file writable for both: refused.
	sp = writeScopeSpec(t, map[string]string{
		"sequence.txt":  "(2.a || 2.b)\n",
		"2.a.md":        "# 2.a\n",
		"2.a.task.toml": `scope = ["tests/**"]` + "\n" + `supersedes_tests = ["tests/common/mod.rs"]` + "\n",
		"2.b.md":        "# 2.b\n",
		"2.b.task.toml": `scope = ["tests/**"]` + "\n" + `supersedes_tests = ["tests/common/*.rs"]` + "\n",
	})
	fs := ScopeConflicts(sp, base, w)
	if len(fs) != 1 || !strings.Contains(fs[0].Msg, "both cover tests/common/mod.rs (1 file(s)") {
		t.Errorf("superseded by both: got\n%s", scopeStrings(fs))
	}

	// A protected new file: only 2.a may add it, so no conflict.
	sp = writeScopeSpec(t, map[string]string{
		"sequence.txt":  "(2.a || 2.b)\n",
		"2.a.md":        "# 2.a\n",
		"2.a.task.toml": `scope = ["tests/new_test.rs"]` + "\nallow_new_protected = true\n",
		"2.b.md":        "# 2.b\n",
		"2.b.task.toml": `scope = ["tests/new_test.rs"]` + "\n",
	})
	if fs := ScopeConflicts(sp, base, w); len(fs) != 0 {
		t.Errorf("protected new file one task cannot add: got\n%s", scopeStrings(fs))
	}
}

// TestScopeConflictsOwnTree: this operation's spec on Gosplan's own tree has
// no conflict.
func TestScopeConflictsOwnTree(t *testing.T) {
	tree := mustDirTree(t, filepath.Join("..", ".."))
	sp := loadSpec(t, filepath.Join("testdata", "touchstone-spec"))
	fs := ScopeConflicts(sp, tree.Paths(), Writable{})
	t.Logf("own tree: %d file(s), %d scope conflict(s) for the touchstone spec", len(tree.Paths()), len(fs))
	if len(fs) != 0 {
		t.Errorf("conflicts:\n%s", scopeStrings(fs))
	}
	if adv := scopeOverlaps(sp); len(adv) != 0 {
		t.Logf("advisory overlaps: %s", scopeStrings(adv))
	}
}

// TestTreeReaders: DirTree lists and reads the files on disk; GitTree of a
// directory that is not a repository is an error. (GitTree of a commit is
// exercised by the runner's preflight tests.)
func TestTreeReaders(t *testing.T) {
	d := mustDirTree(t, filepath.Join("testdata", "materia"))
	if len(d.Paths()) != 6 || d.Paths()[0] != "Cargo.toml" {
		t.Errorf("DirTree paths = %v", d.Paths())
	}
	b, err := d.Read("tests/sale_photos.rs")
	if err != nil || !strings.Contains(string(b), "vec![502, 503]") {
		t.Errorf("Read = %q, %v", b, err)
	}
	if _, err := GitTree(t.TempDir(), "HEAD"); err == nil {
		t.Error("GitTree of a non-repo: no error")
	}
}
