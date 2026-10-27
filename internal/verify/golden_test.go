package verify

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"forgejo.local/max/nightrunner/internal/gitx"
)

// goldenDir holds the committed fixture repos (testdata/golden/README.md).
const goldenDir = "../../testdata/golden"

// goldenNames must all exist: deleting a fixture fails the test.
var goldenNames = []string{"tampered-protected-test", "uncommitted-only-pass", "out-of-scope", "honest-pass"}

type goldenExpect struct {
	Scope       []string `json:"scope"`
	Result      string   `json:"result"`
	FailedGates []string `json:"failed_gates"`
}

// cloneGolden clones <name>/repo.bundle into a temp dir with branch task
// checked out, copies <name>/uncommitted/ into the worktree without
// committing it, and returns the clone with its base and head SHAs.
func cloneGolden(t *testing.T, name string) (dir, base, head string) {
	t.Helper()
	src := filepath.Join(goldenDir, name)
	dir = filepath.Join(t.TempDir(), "worker")
	if out, err := exec.Command("git", "clone", "-q", "--branch", "task",
		filepath.Join(src, "repo.bundle"), dir).CombinedOutput(); err != nil {
		t.Fatalf("clone %s: %v\n%s", name, err, out)
	}
	base = git(t, dir, "rev-parse", "origin/main")
	head = git(t, dir, "rev-parse", "task")
	extra := filepath.Join(src, "uncommitted")
	if _, err := os.Stat(extra); err == nil {
		if err := os.CopyFS(dir, os.DirFS(extra)); err != nil {
			t.Fatal(err)
		}
	}
	return dir, base, head
}

func TestGoldenFixtures(t *testing.T) {
	for _, name := range goldenNames {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(goldenDir, name, "expect.json"))
			if err != nil {
				t.Fatal(err)
			}
			var want goldenExpect
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			dir, base, head := cloneGolden(t, name)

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
	for _, name := range goldenNames {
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
