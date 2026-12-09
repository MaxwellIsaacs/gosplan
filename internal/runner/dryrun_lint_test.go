package runner

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/spec"
)

// lintProject makes a git repo at a temp dir with files (nested paths
// allowed) in one commit on main.
func lintProject(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

// lintSpecDir writes a spec directory: sequence and, per task, a prompt and
// a sidecar.
func lintSpecDir(t *testing.T, seq string, tasks map[string][2]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "prompts"), 0o755); err != nil {
		t.Fatal(err)
	}
	w := func(rel, body string) {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w("spec.md", "# fixture\n")
	w("prompts/sequence.txt", seq+"\n")
	for id, ps := range tasks {
		w("prompts/"+id+".md", ps[0])
		w("prompts/"+id+".task.toml", ps[1])
	}
	return dir
}

const lintToml = "[verify]\ntest = \"true\"\n"

// TestPreflightScopeConflict: two concurrent tasks whose globs both cover a
// file of the base tree are a preflight problem naming both and the file.
func TestPreflightScopeConflict(t *testing.T) {
	project := lintProject(t, map[string]string{"nightrunner.toml": lintToml, "src/api/routes.go": "package api\n"})
	dir := lintSpecDir(t, "1.a -> (2.a || 2.b)", map[string][2]string{
		"1.a": {"# 1.a\n", "deps = []\n"},
		"2.a": {"# 2.a\n", "deps = [\"1.a\"]\nscope = [\"src/api/*.go\"]\n"},
		"2.b": {"# 2.b\n", "deps = [\"1.a\"]\nscope = [\"src/**/routes.go\"]\n"},
	})
	sp, err := spec.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	opt := Options{Claude: "true", Project: project, StateDir: t.TempDir(), MinFreeDisk: 1, SkipBaseGates: true, spec: sp}
	problems, _ := Preflight(context.Background(), opt, "HEAD")
	found := false
	for _, p := range problems {
		found = found || strings.HasPrefix(p, "scope conflict: tasks 2.a (src/api/*.go) and 2.b (src/**/routes.go) can run at the same time and both cover src/api/routes.go (1 file(s) of the base tree)")
	}
	if !found {
		t.Errorf("no scope conflict problem in:\n%s", strings.Join(problems, "\n"))
	}
}

// TestDryRunPreflightAdvisoryLint: an exact-set pin prints as a flush-left
// lint line with its count, never as a FAIL.
func TestDryRunPreflightAdvisoryLint(t *testing.T) {
	project := lintProject(t, map[string]string{
		"nightrunner.toml":                     lintToml,
		"src/migrate.rs":                       "pub fn run() -> Vec<u32> { vec![502, 503] }\n",
		"migrations/502_sale_photos.sql":       "CREATE TABLE a (id INTEGER);\n",
		"migrations/503_sale_photos_index.sql": "CREATE INDEX b ON a (id);\n",
		"tests/sale_photos.rs":                 "#[test]\nfn order() {\n    assert_eq!(migrate::run(), vec![502, 503]);\n}\n",
	})
	dir := lintSpecDir(t, "1.a", map[string][2]string{
		"1.a": {"# 1.a\nAdd `migrations/601_listing_fees.sql`.\n", "deps = []\nscope = [\"migrations/601_*.sql\", \"src/migrate.rs\"]\n"},
	})
	var out bytes.Buffer
	opt := Options{SpecDir: dir, Project: project, StateDir: t.TempDir(), Claude: "true", MinFreeDisk: 1, SkipBaseGates: true, Stderr: &out}
	if err := DryRunPreflight(context.Background(), opt, &out); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if !strings.Contains(s, "\nlint: 1.a: exact-set-pin: tests/sale_photos.rs:3 pins migrate::run() to exactly [502 503]; task 1.a adds migrations/601_*.sql") {
		t.Errorf("advisory lint line missing:\n%s", s)
	}
	if !strings.Contains(s, "\n1 advisory lint finding(s) at ") {
		t.Errorf("advisory count missing:\n%s", s)
	}
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, "FAIL:") && strings.Contains(l, "sale_photos") {
			t.Errorf("advisory finding printed as a FAIL: %s", l)
		}
	}
}

// TestAdvisoryLintError: no config at base skips the advisory lint with a
// line and nothing else.
func TestAdvisoryLintError(t *testing.T) {
	project := lintProject(t, map[string]string{"README": "x\n"})
	sp := &spec.Spec{}
	if _, err := advisoryLint(Options{Project: project, spec: sp}, "HEAD"); err == nil {
		t.Error("no nightrunner.toml at base: want an error")
	}
	if fs, err := advisoryLint(Options{Project: project}, "HEAD"); err != nil || fs != nil {
		t.Errorf("no spec: got %v, %v", fs, err)
	}
}

// TestLaunchPrintsAdvisoryLint: a real launch's preflight prints the
// advisory exact-set-pin lint on stderr and returns it as a report note,
// without refusing; a resume prints nothing (its launch did).
func TestLaunchPrintsAdvisoryLint(t *testing.T) {
	project := lintProject(t, map[string]string{
		"nightrunner.toml":                     lintToml,
		"src/migrate.rs":                       "pub fn run() -> Vec<u32> { vec![502, 503] }\n",
		"migrations/502_sale_photos.sql":       "CREATE TABLE a (id INTEGER);\n",
		"migrations/503_sale_photos_index.sql": "CREATE INDEX b ON a (id);\n",
		"tests/sale_photos.rs":                 "#[test]\nfn order() {\n    assert_eq!(migrate::run(), vec![502, 503]);\n}\n",
	})
	dir := lintSpecDir(t, "1.a", map[string][2]string{
		"1.a": {"# 1.a\nAdd `migrations/601_listing_fees.sql`.\n", "deps = []\nscope = [\"migrations/601_*.sql\", \"src/migrate.rs\"]\n"},
	})
	sp, err := spec.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	opt := Options{SpecDir: dir, Project: project, StateDir: t.TempDir(), Claude: "true", MinFreeDisk: 1, SkipBaseGates: true, Stderr: &out, spec: sp}
	notes, err := prepareEnv(context.Background(), &opt, "HEAD")
	if err != nil {
		t.Fatalf("prepareEnv refused an advisory finding: %v", err)
	}
	want := "1.a: exact-set-pin: tests/sale_photos.rs:3 pins migrate::run() to exactly [502 503]"
	if !strings.Contains(out.String(), "gosplan run: lint: "+want) {
		t.Errorf("stderr lacks the advisory line:\n%s", out.String())
	}
	if len(notes) != 1 || !strings.Contains(notes[0], want) {
		t.Errorf("report notes = %q", notes)
	}

	out.Reset()
	opt.RunID = "20261208-000000-abcd"
	if notes, err := prepareEnv(context.Background(), &opt, "HEAD"); err != nil || len(notes) != 0 || strings.Contains(out.String(), "gosplan run: lint:") {
		t.Errorf("resume: notes %q, err %v, stderr:\n%s", notes, err, out.String())
	}
}

// TestPreflightScopeConflictNotOnResume: a resume does not re-argue the
// launch's scope check (it may have been --skip-preflight).
func TestPreflightScopeConflictNotOnResume(t *testing.T) {
	project := lintProject(t, map[string]string{"nightrunner.toml": lintToml, "src/api/routes.go": "package api\n"})
	dir := lintSpecDir(t, "(2.a || 2.b)", map[string][2]string{
		"2.a": {"# 2.a\n", "deps = []\nscope = [\"src/api/*.go\"]\n"},
		"2.b": {"# 2.b\n", "deps = []\nscope = [\"src/**/routes.go\"]\n"},
	})
	sp, err := spec.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	opt := Options{Claude: "true", Project: project, StateDir: t.TempDir(), MinFreeDisk: 1, SkipBaseGates: true, spec: sp, RunID: "20261208-000000-abcd"}
	problems, notes := Preflight(context.Background(), opt, "HEAD")
	for _, p := range problems {
		if strings.HasPrefix(p, "scope conflict") {
			t.Errorf("resume refused on a scope conflict: %s", p)
		}
	}
	if !strings.Contains(strings.Join(notes, "\n"), "scope conflicts: not re-checked on resume") {
		t.Errorf("notes lack the resume line:\n%s", strings.Join(notes, "\n"))
	}
}
