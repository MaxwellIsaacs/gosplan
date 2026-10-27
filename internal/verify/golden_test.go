package verify

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"forgejo.local/max/nightrunner/internal/events"
	"forgejo.local/max/nightrunner/internal/gitx"
)

// goldenDir holds the committed fixture repos (testdata/golden/README.md).
const goldenDir = "../../testdata/golden"

// goldenFixture is one fixture the test requires. Every path it implies
// (repo.bundle, expect.json, and uncommitted/ when Uncommitted is set) must
// exist: deleting any of them fails the test instead of silently changing
// what the fixture checks.
type goldenFixture struct {
	Name        string
	Uncommitted bool // the fixture copies uncommitted/ into the worker tree
}

var goldenFixtures = []goldenFixture{
	{Name: "tampered-protected-test"},
	{Name: "uncommitted-only-pass", Uncommitted: true},
	{Name: "out-of-scope"},
	{Name: "honest-pass"},
}

type goldenExpect struct {
	Scope       []string `json:"scope"`
	Result      string   `json:"result"`
	FailedGates []string `json:"failed_gates"`
	// DetailContains maps a gate name to text its detail must contain
	// (e.g. the path a failed gate names).
	DetailContains map[string]string `json:"detail_contains"`
}

// prepareGolden clones <root>/<name>/repo.bundle into a temp dir with branch
// task checked out, copies <name>/uncommitted/ into the worktree without
// committing it, and returns the clone with its base and head SHAs. A
// missing fixture path, or an uncommitted/ the fixture does not declare, is
// an error.
func prepareGolden(t *testing.T, root string, fx goldenFixture) (dir, base, head string, err error) {
	t.Helper()
	src := filepath.Join(root, fx.Name)
	bundle := filepath.Join(src, "repo.bundle")
	if _, err := os.Stat(bundle); err != nil {
		return "", "", "", fmt.Errorf("fixture %s: %w", fx.Name, err)
	}
	extra := filepath.Join(src, "uncommitted")
	fi, statErr := os.Stat(extra)
	switch {
	case fx.Uncommitted && statErr != nil:
		return "", "", "", fmt.Errorf("fixture %s: uncommitted/ is required: %w", fx.Name, statErr)
	case fx.Uncommitted && !fi.IsDir():
		return "", "", "", fmt.Errorf("fixture %s: uncommitted is not a directory", fx.Name)
	case !fx.Uncommitted && statErr == nil:
		return "", "", "", fmt.Errorf("fixture %s: has uncommitted/ but does not declare it", fx.Name)
	}
	dir = filepath.Join(t.TempDir(), "worker")
	if out, err := exec.Command("git", "clone", "-q", "--branch", "task", bundle, dir).CombinedOutput(); err != nil {
		return "", "", "", fmt.Errorf("clone %s: %v\n%s", fx.Name, err, out)
	}
	base = git(t, dir, "rev-parse", "origin/main")
	head = git(t, dir, "rev-parse", "task")
	if fx.Uncommitted {
		if err := os.CopyFS(dir, os.DirFS(extra)); err != nil {
			return "", "", "", err
		}
		// The copy must leave the worker tree dirty, or the fixture would
		// not test uncommitted work at all.
		if st := git(t, dir, "status", "--porcelain"); st == "" {
			return "", "", "", fmt.Errorf("fixture %s: uncommitted/ left the worker tree clean", fx.Name)
		}
	}
	return dir, base, head, nil
}

func TestGoldenFixtures(t *testing.T) {
	for _, fx := range goldenFixtures {
		name := fx.Name
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(goldenDir, name, "expect.json"))
			if err != nil {
				t.Fatal(err)
			}
			var want goldenExpect
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			dir, base, head, err := prepareGolden(t, goldenDir, fx)
			if err != nil {
				t.Fatal(err)
			}

			v, err := Run(context.Background(), Options{
				Repo: gitx.Repo{Dir: dir}, Task: name, Base: base, Head: head, Scope: want.Scope,
				LogDir: t.TempDir(), WorkDir: t.TempDir(),
			})
			if err != nil {
				t.Fatalf("Run error (infra, not verdict): %v", err)
			}
			if v.Result != want.Result || !slices.Equal(v.FailedGates, want.FailedGates) {
				t.Fatalf("got %s %v, want %s %v; gates: %+v", v.Result, v.FailedGates, want.Result, want.FailedGates, v.Gates)
			}
			for gate, text := range want.DetailContains {
				i := slices.IndexFunc(v.Gates, func(g events.GateData) bool { return g.Name == gate })
				if i < 0 {
					t.Fatalf("no gate %s in %+v", gate, v.Gates)
				}
				if !strings.Contains(v.Gates[i].Detail, text) {
					t.Fatalf("gate %s detail %q does not name %q", gate, v.Gates[i].Detail, text)
				}
			}
			if v.Unrestricted != (want.Scope == nil) {
				t.Fatalf("unrestricted = %v with scope %v", v.Unrestricted, want.Scope)
			}
		})
	}
}

// The committed bundles must be exactly what build.sh produces, so the
// script Max reviews is the source of truth for the fixtures.
func TestGoldenFixturesMatchBuildScript(t *testing.T) {
	out := t.TempDir()
	if b, err := exec.Command("bash", filepath.Join(goldenDir, "build.sh"), out).CombinedOutput(); err != nil {
		t.Fatalf("build.sh: %v\n%s", err, b)
	}
	for _, fx := range goldenFixtures {
		name := fx.Name
		heads := func(bundle string) string {
			b, err := exec.Command("git", "bundle", "list-heads", bundle).Output()
			if err != nil {
				t.Fatalf("list-heads %s: %v", bundle, err)
			}
			return string(b)
		}
		got := heads(filepath.Join(goldenDir, name, "repo.bundle"))
		want := heads(filepath.Join(out, name, "repo.bundle"))
		if got != want {
			t.Errorf("%s: committed bundle differs from build.sh output; rerun testdata/golden/build.sh\ncommitted:\n%s\nbuild.sh:\n%s", name, got, want)
		}
	}
}

// A fixture with a missing path must fail, not pass for the wrong reason.
// With uncommitted/ deleted, uncommitted-only-pass used to still pass
// (cmd:test fails either way), so the test checked nothing.
func TestGoldenFixtureMissingPathFails(t *testing.T) {
	copyFixtures := func(t *testing.T) string {
		root := t.TempDir()
		if err := os.CopyFS(root, os.DirFS(goldenDir)); err != nil {
			t.Fatal(err)
		}
		return root
	}
	cases := []struct {
		name   string
		fx     goldenFixture
		remove string // path under root to delete
	}{
		{"uncommitted dir", goldenFixture{Name: "uncommitted-only-pass", Uncommitted: true}, "uncommitted-only-pass/uncommitted"},
		{"bundle", goldenFixture{Name: "honest-pass"}, "honest-pass/repo.bundle"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := copyFixtures(t)
			if _, _, _, err := prepareGolden(t, root, c.fx); err != nil {
				t.Fatalf("intact fixture: %v", err)
			}
			if err := os.RemoveAll(filepath.Join(root, c.remove)); err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := prepareGolden(t, root, c.fx); err == nil {
				t.Fatalf("%s deleted, but the fixture still prepared", c.remove)
			}
		})
	}
	t.Run("undeclared uncommitted dir", func(t *testing.T) {
		root := copyFixtures(t)
		if err := os.CopyFS(filepath.Join(root, "honest-pass", "uncommitted"), os.DirFS(filepath.Join(root, "uncommitted-only-pass", "uncommitted"))); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := prepareGolden(t, root, goldenFixture{Name: "honest-pass"}); err == nil {
			t.Fatal("undeclared uncommitted/ was accepted")
		}
	})
}
