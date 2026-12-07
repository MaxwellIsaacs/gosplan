package verify

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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

// A protected test the task adds that pins a stub fails protected_paths, so
// the worker rewrites it before tier 2 blocks on it (claude-hop's
// TestFndDispatch). It passes when another task's supersedes_tests covers
// it, and a test that asserts lasting behaviour passes regardless.
func TestNewTestPinningAStubFails(t *testing.T) {
	f := newFixture(t, baseToml, map[string]string{"README": "r"})
	write(t, f.dir, "src/cli.go", "package src")
	write(t, f.dir, "pkg/fnd_test.go", "package pkg\n\nfunc TestFndDispatch() { want(\"claude-hop park: not built yet\") }\n")
	f.commit("foundation with a pinned stub")
	opt := func(sup []string) Options {
		return Options{Repo: f.repo, Task: "1.b", Base: f.base, Head: f.head(), AllowNewProtected: true,
			StubPinsSuperseded: sup, LogDir: t.TempDir(), WorkDir: t.TempDir()}
	}
	v, err := Run(context.Background(), opt(nil))
	if err != nil {
		t.Fatal(err)
	}
	if g := gate(v, GateProtectedPaths); g.Status != events.GateFail || !strings.Contains(g.Detail, "pkg/fnd_test.go:3") {
		t.Fatalf("a new test pinning a stub must fail protected_paths with file:line, got %+v", g)
	}
	if v, err = Run(context.Background(), opt([]string{"pkg/*_test.go"})); err != nil {
		t.Fatal(err)
	}
	if g := gate(v, GateProtectedPaths); g.Status != events.GatePass {
		t.Fatalf("a pin some later task supersedes must pass, got %+v", g)
	}
}

func TestNewTestWithLastingAssertionsPasses(t *testing.T) {
	f := newFixture(t, baseToml, map[string]string{"README": "r"})
	write(t, f.dir, "pkg/fnd_test.go", "package pkg\n\n// the stub claude in testdata answers --version\nfunc TestUsage() { want(\"usage: claude-hop\") }\n")
	f.commit("foundation")
	v, err := Run(context.Background(), Options{Repo: f.repo, Task: "1.b", Base: f.base, Head: f.head(),
		AllowNewProtected: true, LogDir: t.TempDir(), WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if g := gate(v, GateProtectedPaths); g.Status != events.GatePass {
		t.Fatalf("a test double named stub is not a pin, got %+v", g)
	}
}

// sealed: an e2e spec 1.a added pinned data-stub, and no later task had it
// in scope. Unprotected test files are checked against the other tasks'
// scopes; a stubpin:ok line is a deliberate, reviewable exception.
func TestNewUnprotectedTestPinOutsideOthersScope(t *testing.T) {
	f := newFixture(t, baseToml, map[string]string{"README": "r"})
	write(t, f.dir, "e2e/skeleton.spec.ts", "test('how', async () => { await expect(page.locator('[data-stub=\"how\"]')).toBeVisible() })\n")
	f.commit("skeleton")
	run := func(editable []string) events.GateData {
		v, err := Run(context.Background(), Options{Repo: f.repo, Task: "1.a", Base: f.base, Head: f.head(),
			StubPinsEditable: editable, LogDir: t.TempDir(), WorkDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		return gate(v, GateProtectedPaths)
	}
	if g := run([]string{"apps/web/src/routes/how/**"}); g.Status != events.GateFail {
		t.Fatalf("a pin no other task can edit must fail, got %+v", g)
	}
	if g := run([]string{"e2e/**"}); g.Status != events.GatePass {
		t.Fatalf("a pin another task has in scope must pass, got %+v", g)
	}

	g2 := newFixture(t, baseToml, map[string]string{"README": "r"})
	write(t, g2.dir, "pkg/plat_test.go", "package pkg\n\nfunc TestWindows() { want(\"not implemented on windows\") } // stubpin:ok lasting behaviour\n")
	g2.commit("platform")
	v, err := Run(context.Background(), Options{Repo: g2.repo, Task: "1.a", Base: g2.base, Head: g2.head(),
		AllowNewProtected: true, LogDir: t.TempDir(), WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if g := gate(v, GateProtectedPaths); g.Status != events.GatePass {
		t.Fatalf("a stubpin:ok line must pass, got %+v", g)
	}
}
