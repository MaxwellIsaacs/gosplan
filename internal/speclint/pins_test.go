package speclint

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/spec"
	"github.com/MaxwellIsaacs/gosplan/internal/verify"
)

// copySpec copies a spec fixture under testdata into a temp dir, so a test
// can edit its sidecars.
func copySpec(t *testing.T, name string) string {
	t.Helper()
	src := filepath.Join("testdata", name)
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(dst, filepath.Dir(rel)), 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func loadSpec(t *testing.T, dir string) *spec.Spec {
	t.Helper()
	sp, err := spec.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return sp
}

func mustDirTree(t *testing.T, root string) Tree {
	t.Helper()
	tr, err := DirTree(root)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func writeSpecFile(t *testing.T, dir, rel, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestExactSetPinsMateria: the MATERIA reconstruction gives exactly one
// finding (2.a adds migration 601 to the family that tests/sale_photos.rs
// pins), none when 2.a supersedes the test, none when 2.a adds no migration.
func TestExactSetPinsMateria(t *testing.T) {
	tree := mustDirTree(t, filepath.Join("testdata", "materia"))
	dir := copySpec(t, "materia-spec")
	fs := ExactSetPins(tree, verify.DefaultProtected, loadSpec(t, dir))
	if len(fs) != 1 {
		t.Fatalf("got %d findings, want 1: %v", len(fs), fs)
	}
	f := fs[0]
	if f.Task != "2.a" || !strings.HasPrefix(f.Msg, RuleExactSetPin+": tests/sale_photos.rs:7 pins applied to exactly [502 503]; task 2.a adds migrations/601_*.sql to migrations (members 502 503)") {
		t.Errorf("finding = %s", f)
	}
	t.Logf("MATERIA: %d pin(s), %d finding(s): %s", len(FindPins(tree, verify.DefaultProtected)), len(fs), f)

	side := filepath.Join("prompts", "2.a.task.toml")
	orig, err := os.ReadFile(filepath.Join(dir, side))
	if err != nil {
		t.Fatal(err)
	}
	writeSpecFile(t, dir, side, string(orig)+"supersedes_tests = [\"tests/sale_photos.rs\"]\n")
	if fs := ExactSetPins(tree, verify.DefaultProtected, loadSpec(t, dir)); len(fs) != 0 {
		t.Errorf("2.a supersedes the test: got %v", fs)
	}
	// A locked test is never waived.
	if fs := ExactSetPinsLocked(tree, verify.DefaultProtected, []string{"tests/**"}, loadSpec(t, dir)); len(fs) != 1 {
		t.Errorf("locked test waived by supersedes_tests: got %v", fs)
	}

	writeSpecFile(t, dir, side, "deps = [\"1.a\"]\nscope = [\"src/api/fees.rs\", \"tests/api_fees.rs\"]\nallow_new_protected = true\n")
	writeSpecFile(t, dir, filepath.Join("prompts", "2.a.md"), "# 2.a listing fees API\nAdd the fee endpoint in `src/api/fees.rs`.\n")
	if fs := ExactSetPins(tree, verify.DefaultProtected, loadSpec(t, dir)); len(fs) != 0 {
		t.Errorf("2.a adds only src/api/fees.rs: got %v", fs)
	}
}

// TestExactSetPinsPromptPath: a path backticked in the prompt grows the
// family when the scope does not name one.
func TestExactSetPinsPromptPath(t *testing.T) {
	tree := mustDirTree(t, filepath.Join("testdata", "materia"))
	dir := copySpec(t, "materia-spec")
	writeSpecFile(t, dir, filepath.Join("prompts", "2.a.task.toml"), "deps = [\"1.a\"]\nscope = [\"migrations/**\", \"src/migrate.rs\"]\n")
	fs := ExactSetPins(tree, verify.DefaultProtected, loadSpec(t, dir))
	if len(fs) != 1 || !strings.Contains(fs[0].Msg, "adds migrations/601_listing_fees.sql") {
		t.Errorf("got %v", fs)
	}
}

// TestExactSetPinsOwnTree: Gosplan's own tree and this operation's spec
// give no finding.
func TestExactSetPinsOwnTree(t *testing.T) {
	tree := mustDirTree(t, filepath.Join("..", ".."))
	sp := loadSpec(t, filepath.Join("testdata", "touchstone-spec"))
	pins := FindPins(tree, verify.DefaultProtected)
	idx := newFamilyIndex(tree, verify.DefaultProtected)
	fam := 0
	for _, p := range pins {
		if len(idx.families(p)) > 0 {
			fam++
			t.Logf("family pin: %s:%d %v", p.File, p.Line, p.Elems)
		}
	}
	fs := ExactSetPins(tree, verify.DefaultProtected, sp)
	t.Logf("own tree: %d pin(s), %d with a file family, %d finding(s) for the touchstone spec", len(pins), fam, len(fs))
	if len(fs) != 0 {
		t.Errorf("findings on Gosplan's own tree: %v", fs)
	}
}

func TestPinLine(t *testing.T) {
	for _, c := range []struct {
		lang, line string
		expr       string
		elems      []string // nil: not a pin
	}{
		// Rust
		{"rust", `    assert_eq!(applied, vec![502, 503]);`, "applied", []string{"502", "503"}},
		{"rust", `assert_eq!(names(&x), ["kq7", "kq8"], "names");`, "names(&x)", []string{"kq7", "kq8"}},
		{"rust", `assert_eq!(&[71, 72, 73], got.as_slice());`, "got.as_slice()", []string{"71", "72", "73"}},
		{"rust", `assert!(x.len() == 2);`, "", nil},
		{"rust", `assert_eq!(x, vec![502]);`, "", nil},
		{"rust", `assert_eq!(x, vec![(1, 2), (3, 4)]);`, "", nil},
		// Go
		{"go", `if !reflect.DeepEqual(got, []string{"kq7", "kq8"}) {`, "got", []string{"kq7", "kq8"}},
		{"go", `if !slices.Equal([]int{71, 72}, ids(x)) {`, "ids(x)", []string{"71", "72"}},
		{"go", `if !cmp.Equal(got, []string{"kq7"}) {`, "", nil},
		{"go", `want := []string{"kq7", "kq8"}`, "", nil},
		{"go", `if got := strings.Join(ids, ","); got != "kq7,kq8" {`, "", nil},
		{"go", `if strings.Join(ids, ",") != "kq7,kq8,kq9" {`, `strings.Join(ids, ",")`, []string{"kq7", "kq8", "kq9"}},
		{"go", `if strings.Join(ids, " ") != "solo" {`, "", nil},
		// Python
		{"python", `    assert applied == [502, 503]`, "applied", []string{"502", "503"}},
		{"python", `assert ["kq7", "kq8"] == names(x), "msg"`, "names(x)", []string{"kq7", "kq8"}},
		{"python", `self.assertEqual(run(db), [71, 72])`, "run(db)", []string{"71", "72"}},
		{"python", `assert len(x) == 2`, "", nil},
		{"python", `assert x == [1]`, "", nil},
		// JS/TS
		{"js", `expect(run(db)).toEqual([502, 503]);`, "run(db)", []string{"502", "503"}},
		{"js", `expect(ids).toStrictEqual(["kq7", "kq8"])`, "ids", []string{"kq7", "kq8"}},
		{"js", `expect(ids.length).toBe(2);`, "", nil},
		{"js", `expect(ids).toEqual(["kq7"]);`, "", nil},
	} {
		expr, elems, ok := pinLine(c.lang, c.line)
		if c.elems == nil {
			if ok {
				t.Errorf("%s %q: pin %q %v, want none", c.lang, c.line, expr, elems)
			}
			continue
		}
		if !ok || expr != c.expr || !reflect.DeepEqual(elems, c.elems) {
			t.Errorf("%s %q: got %q %v %v, want %q %v", c.lang, c.line, expr, elems, ok, c.expr, c.elems)
		}
	}
}

// TestPinLangOnlyItsOwnSyntax: a Rust assertion inside a Go string is not a
// pin of the Go file.
func TestPinLangOnlyItsOwnSyntax(t *testing.T) {
	if _, _, ok := pinLine("go", `"    assert_eq!(applied, vec![502, 503]);\n"`); ok {
		t.Error("Rust syntax matched in a Go file")
	}
}
