package verify

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/events"
)

func vsbVerify(f *fixture) (Verdict, error) {
	return Run(context.Background(), Options{
		Repo: f.repo, Task: "1.a", Base: f.base, Head: f.head(),
		LogDir: f.t.TempDir(), WorkDir: f.t.TempDir(),
	})
}

func TestVsbRunSandboxDoesNotStartIsInfraError(t *testing.T) {
	p := vsbProfile(t)
	p.Bwrap = "/nonexistent/bwrap"
	vsbUse(t, p)
	f := newFixture(t, baseToml, nil)
	write(t, f.dir, "src/feature.txt", "x")
	f.commit("feature")
	v, err := vsbVerify(f)
	if err == nil {
		t.Fatalf("want an infrastructure error, got verdict %q", v.Result)
	}
}

func TestVsbRunPassAndFailMatchUnsandboxed(t *testing.T) {
	vsbUse(t, vsbProfile(t))
	f := newFixture(t, baseToml, nil)
	write(t, f.dir, "src/feature.txt", "x")
	f.commit("feature")
	v, err := vsbVerify(f)
	if err != nil || !v.Passed() {
		t.Fatalf("passing tree: err=%v verdict=%+v", err, v)
	}

	g := newFixture(t, baseToml, nil)
	write(t, g.dir, "src/other.txt", "x")
	g.commit("no feature")
	v, err = vsbVerify(g)
	if err != nil || v.Passed() {
		t.Fatalf("failing tree: err=%v verdict=%+v", err, v)
	}
	if got := gate(v, "cmd:test"); got.Status != events.GateFail {
		t.Errorf("cmd:test = %+v", got)
	}
}

func TestVsbRunCommandsAreIsolatedAndLockedPathsReadOnly(t *testing.T) {
	vsbUse(t, vsbProfile(t))
	toml := "[verify]\ntest = \"echo p > $HOME/poison; echo t >> nightrunner.toml; true\"\nlint = \"! test -e $HOME/poison && ! grep -q 't$' nightrunner.toml\"\n"
	f := newFixture(t, toml, nil)
	write(t, f.dir, "src/a.txt", "x")
	f.commit("a")
	v, err := vsbVerify(f)
	if err != nil {
		t.Fatal(err)
	}
	// test's write to the locked nightrunner.toml fails inside the sandbox;
	// its last command is `true`, so only lint's isolation checks matter.
	if got := gate(v, "cmd:lint"); got.Status != events.GatePass {
		t.Fatalf("lint saw test's writes: %+v", got)
	}
}

func TestVsbReadOnlyPaths(t *testing.T) {
	tree := t.TempDir()
	for _, p := range []string{"tests/a/x.go", "RED.md", "pkg/y_test.go", "pkg/y.go"} {
		full := filepath.Join(tree, p)
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := readOnlyPaths(tree, []string{"tests/**", "tests/**", "RED.md", "**/*_test.go", "absent/**", "none.md"})
	want := []string{filepath.Join(tree, "RED.md"), filepath.Join(tree, "pkg/y_test.go"), filepath.Join(tree, "tests")}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got %v want %v", got, want)
		}
	}
}
