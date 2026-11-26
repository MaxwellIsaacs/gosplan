package lint

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/spec"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@x", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// project commits files and returns the repo dir and base SHA.
func project(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	for p, c := range files {
		write(t, dir, p, c)
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "base")
	return dir, git(t, dir, "rev-parse", "HEAD")
}

// specDir writes a two-task spec; sidecars maps task id to sidecar text.
func specDir(t *testing.T, prompts, sidecars map[string]string) *spec.Spec {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "prompts/sequence.txt", "1.a -> 2.a\n")
	for id, text := range prompts {
		write(t, dir, "prompts/"+id+".md", text)
	}
	for id, text := range sidecars {
		write(t, dir, "prompts/"+id+".task.toml", text)
	}
	sp, err := spec.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return sp
}

const toml = "[verify]\ntest = \"true\"\n[verify.locked]\npaths = [\"conformance/**\"]\n"

func TestLintFindsMarkersAndWaivers(t *testing.T) {
	proj, base := project(t, map[string]string{
		"nightrunner.toml":            toml,
		"cmd/dispatch_test.go":        "package cmd\n\nfunc TestFndDispatch(t *testing.T) {\n\twant := \"not built yet\"\n}\n",
		"tests/test_migrations.py":    "def test_tables():\n    assert tables() == {\"users\", \"plates\"}\n",
		"conformance/fixture_test.go": "package c\n// the stub route answers 501\n",
		"src/main.go":                 "package main // not built yet, but not a test\n",
		"testdata/blob.bin":           "\x00\x01\x02 stub",
	})
	sp := specDir(t,
		map[string]string{"1.a": "# 1.a\nBuild the dispatch skeleton.\n", "2.a": "# 2.a\nAdd the plates table in migrations.\n"},
		map[string]string{"2.a": "supersedes_tests = [\"tests/test_migrations.py\"]\n"})

	rep, err := Run(context.Background(), proj, base, sp)
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]Finding{}
	for _, f := range rep.Findings {
		byPath[f.Path] = f
	}
	if len(rep.Findings) != 3 {
		t.Fatalf("findings = %d: %+v", len(rep.Findings), rep.Findings)
	}
	// Source files are not scanned; binary fixtures are skipped.
	if _, ok := byPath["src/main.go"]; ok {
		t.Error("src/main.go is not protected and must not be scanned")
	}
	if len(rep.Skipped) != 1 || !strings.Contains(rep.Skipped[0], "testdata/blob.bin: binary") {
		t.Errorf("skipped = %v", rep.Skipped)
	}

	f := byPath["cmd/dispatch_test.go"]
	if f.Line != 4 || f.Kind != "stub_marker" || f.Marker != "not built yet" || f.Protection != "protected" || f.Waived() {
		t.Errorf("dispatch finding = %+v", f)
	}
	if strings.Join(f.Relevant, " ") != "1.a" {
		t.Errorf("dispatch relevant = %v (1.a's prompt says dispatch)", f.Relevant)
	}

	f = byPath["tests/test_migrations.py"]
	if f.Kind != "exact_set" || !f.Waived() || strings.Join(f.SupersededBy, " ") != "2.a" {
		t.Errorf("migrations finding = %+v", f)
	}
	if strings.Join(f.Relevant, " ") != "2.a" {
		t.Errorf("migrations relevant = %v", f.Relevant)
	}

	f = byPath["conformance/fixture_test.go"]
	if f.Protection != "locked" || f.Marker != "501" || f.Waived() {
		t.Errorf("locked finding = %+v", f)
	}

	un := rep.Unwaived()
	if len(un) != 2 {
		t.Fatalf("unwaived = %d, want 2 (dispatch + locked)", len(un))
	}
	text := rep.Text()
	for _, want := range []string{"cmd/dispatch_test.go:4", "no task may modify this file", "waived: supersedes_tests of 2.a", "locked: no task can change", "2 unwaived"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
}

// A locked file is never waived, even when a sidecar names it.
func TestLintLockedIsNeverWaived(t *testing.T) {
	proj, base := project(t, map[string]string{
		"nightrunner.toml":            toml,
		"conformance/fixture_test.go": "package c\n// want \"not built yet\"\n",
	})
	sp := specDir(t, map[string]string{"1.a": "x", "2.a": "y"},
		map[string]string{"2.a": "supersedes_tests = [\"conformance/**\"]\n"})
	rep, err := Run(context.Background(), proj, base, sp)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Unwaived()) != 1 {
		t.Fatalf("locked finding must stay unwaived: %+v", rep.Findings)
	}
}

func TestLintCleanTree(t *testing.T) {
	proj, base := project(t, map[string]string{
		"nightrunner.toml": toml,
		"pkg/real_test.go": "package pkg\n\nfunc TestReal(t *testing.T) { if got := f(); got != 3 { t.Fatal(got) } }\n",
	})
	sp := specDir(t, map[string]string{"1.a": "x", "2.a": "y"}, nil)
	rep, err := Run(context.Background(), proj, base, sp)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Findings) != 0 || len(rep.Scanned) != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if _, err := Run(context.Background(), proj, "main", sp); err == nil {
		t.Fatal("a ref instead of a full SHA must be refused")
	}
}
