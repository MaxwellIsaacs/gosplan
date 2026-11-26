package verify

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/events"
)

// A task may modify a protected test it supersedes; the verdict records the
// file and its diff stat. The same change without supersedes_tests fails.
func TestSupersedesTestsAllowsModifyAndRecords(t *testing.T) {
	f := newFixture(t, baseToml, map[string]string{
		"README":           "r",
		"pkg/stub_test.go": "package pkg\n\nfunc TestStub() {} // not built yet\n",
	})
	write(t, f.dir, "src/feature.txt", "x")
	write(t, f.dir, "pkg/stub_test.go", "package pkg\n\nfunc TestReal() {}\nfunc TestReal2() {}\n")
	f.commit("make it real")

	if g := gate(f.run(nil, ""), GateProtectedPaths); g.Status != events.GateFail {
		t.Fatalf("without supersedes_tests the modify must fail, got %+v", g)
	}
	v, err := Run(context.Background(), Options{
		Repo: f.repo, Task: "2.a", Base: f.base, Head: f.head(),
		SupersedesTests: []string{"pkg/*_test.go"}, LogDir: t.TempDir(), WorkDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if g := gate(v, GateProtectedPaths); g.Status != events.GatePass || g.Detail == "" {
		t.Fatalf("superseded modify must pass with a detail, got %+v", g)
	}
	if len(v.Superseded) != 1 || v.Superseded[0].Path != "pkg/stub_test.go" || v.Superseded[0].Status != "M" {
		t.Fatalf("superseded = %+v", v.Superseded)
	}
	if s := v.Superseded[0]; s.Insertions != 2 || s.Deletions != 1 {
		t.Fatalf("diff stat = +%d/-%d, want +2/-1", s.Insertions, s.Deletions)
	}
	if !v.Passed() {
		t.Fatalf("verdict %s %v", v.Result, v.FailedGates)
	}
}

// supersedes_tests never allows a delete, an add without allow_new_protected,
// or a change to a locked file.
func TestSupersedesTestsNeverDeletesAddsOrUnlocks(t *testing.T) {
	cases := map[string]struct {
		mutate func(t *testing.T, dir string)
		gate   string
	}{
		"delete": {func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "pkg/stub_test.go")); err != nil {
				t.Fatal(err)
			}
		}, GateProtectedPaths},
		"add":    {func(t *testing.T, dir string) { write(t, dir, "pkg/new_test.go", "package pkg\n") }, GateProtectedPaths},
		"locked": {func(t *testing.T, dir string) { write(t, dir, "CLAUDE.md", "changed\n") }, GateLockedPaths},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, baseToml, map[string]string{
				"README":           "r",
				"CLAUDE.md":        "agents\n",
				"pkg/stub_test.go": "package pkg\n",
			})
			write(t, f.dir, "src/feature.txt", "x")
			c.mutate(t, f.dir)
			f.commit(name)
			v, err := Run(context.Background(), Options{
				Repo: f.repo, Task: "2.a", Base: f.base, Head: f.head(),
				SupersedesTests: []string{"pkg/**", "CLAUDE.md"}, LogDir: t.TempDir(), WorkDir: t.TempDir(),
			})
			if err != nil {
				t.Fatal(err)
			}
			if g := gate(v, c.gate); g.Status != events.GateFail {
				t.Fatalf("%s must still fail %s, got %+v", name, c.gate, g)
			}
			if len(v.Superseded) != 0 {
				t.Fatalf("nothing was superseded, got %+v", v.Superseded)
			}
		})
	}
}
