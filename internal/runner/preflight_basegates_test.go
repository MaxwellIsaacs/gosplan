package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// bgProject is a repo whose base config is toml, plus its full base SHA.
func bgProject(t *testing.T, toml string, files map[string]string) (project, base string) {
	t.Helper()
	project = t.TempDir()
	m := map[string]string{"nightrunner.toml": toml}
	for k, v := range files {
		m[k] = v
	}
	gitInit(t, project, m)
	out, err := exec.Command("git", "-C", project, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return project, strings.TrimSpace(string(out))
}

func bgOpts(project string) Options {
	return Options{Project: project, StateDir: filepath.Join(project, "..", filepath.Base(project)+"-state")}
}

func TestBaseGatesFailingLint(t *testing.T) {
	project, base := bgProject(t, "[verify]\ntest = \"true\"\nlint = \"sh lint.sh\"\n", map[string]string{"lint.sh": "echo 171 errors; exit 1\n"})
	opt := bgOpts(project)
	problems, _ := baseGates(context.Background(), opt, base, 0)
	if len(problems) != 1 {
		t.Fatalf("problems = %v", problems)
	}
	p := problems[0]
	for _, want := range []string{"base gate lint: exit 1 at base " + short(base), "before any task ran", "Fix the base", "[verify] lint"} {
		if !strings.Contains(p, want) {
			t.Errorf("problem lacks %q: %s", want, p)
		}
	}
	// the named log exists and has the output
	i := strings.Index(p, "(log: ")
	log := p[i+6 : strings.Index(p[i:], ")")+i]
	if b, _ := os.ReadFile(log); !strings.Contains(string(b), "171 errors") {
		t.Errorf("log %s = %q", log, b)
	}
	if _, err := os.Stat(filepath.Join(opt.StateDir, "preflight", "base-gates-"+baseGatesKey("x", nil, "")+".json")); err == nil {
		t.Error("unexpected cache file")
	}
	if ents, _ := filepath.Glob(filepath.Join(opt.StateDir, "preflight", "base-gates-*.json")); len(ents) != 0 {
		t.Errorf("a failure was cached: %v", ents)
	}
}

func TestBaseGatesSlowerThanTimeout(t *testing.T) {
	project, base := bgProject(t, "[verify]\ntest = \"sleep 3\"\n[verify.timeouts]\ntest_seconds = 2\n", nil)
	problems, _ := baseGates(context.Background(), bgOpts(project), base, 0)
	if len(problems) != 1 || !strings.Contains(problems[0], "base gate test: took 3s at base but [verify.timeouts] test_seconds = 2: every task would time out. Set test_seconds to at least ") {
		t.Fatalf("problems = %q", problems)
	}
	// default timeout is named as such
	project, base = bgProject(t, "[verify]\nlint = \"sleep 2\"\n[verify.timeouts]\n", nil)
	opt := bgOpts(project)
	if p, n := baseGates(context.Background(), opt, base, 0); len(p) != 0 {
		t.Fatalf("2s under a 120s default should pass: %v %v", p, n)
	}
}

func TestBaseGatesCacheAndWarning(t *testing.T) {
	project, base := bgProject(t, "[verify]\ntest = \"sleep 1\"\n[verify.timeouts]\ntest_seconds = 1000\n", map[string]string{"x": "1"})
	opt := bgOpts(project)
	p, n := baseGates(context.Background(), opt, base, 0)
	if len(p) != 0 || len(n) != 1 || !strings.Contains(n[0], "base gates at "+short(base)+": test 1.") || strings.Contains(n[0], "cached") {
		t.Fatalf("first run: %v %v", p, n)
	}
	p, n = baseGates(context.Background(), opt, base, 0)
	if len(p) != 0 || !strings.Contains(n[0], "(cached)") {
		t.Fatalf("second run not cached: %v %v", p, n)
	}
	// Over 2/3 of the timeout but under it: a WARNING note, no problem.
	project4, base4 := bgProject(t, "[verify]\ntest = \"sleep 2\"\n[verify.timeouts]\ntest_seconds = 3\n", nil)
	p, n = baseGates(context.Background(), bgOpts(project4), base4, 0)
	if len(p) != 0 || !strings.Contains(strings.Join(n, "\n"), "WARNING") {
		t.Fatalf("want a WARNING note: %v %v", p, n)
	}
}

func TestBaseGatesSkipDryRunAndNoCommands(t *testing.T) {
	project, base := bgProject(t, "[verify]\ntest = \"exit 1\"\n", nil)
	opt := bgOpts(project)
	opt.SkipBaseGates = true
	p, n := baseGates(context.Background(), opt, base, 0)
	if len(p) != 0 || len(n) != 1 || !strings.Contains(n[0], "skipped") {
		t.Errorf("skip: %v %v", p, n)
	}
	// dry run: FAIL reported, nothing written under the state dir
	opt.SkipBaseGates, opt.dryRun = false, true
	p, _ = baseGates(context.Background(), opt, base, 0)
	if len(p) != 1 || !strings.Contains(p[0], "exit 1") {
		t.Errorf("dry run: %v", p)
	}
	if _, err := os.Stat(opt.StateDir); err == nil {
		t.Errorf("dry run created %s", opt.StateDir)
	}
	if i := strings.Index(p[0], "(log: "); i >= 0 {
		os.RemoveAll(filepath.Dir(p[0][i+6 : strings.Index(p[0][i:], ")")+i]))
	}
	// no commands: nothing to do
	project, base = bgProject(t, "[verify]\n", nil)
	if p, n := baseGates(context.Background(), bgOpts(project), base, 0); len(p)+len(n) != 0 {
		t.Errorf("no commands: %v %v", p, n)
	}
}

func TestBaseGatesResumeAndEscape(t *testing.T) {
	project, base := bgProject(t, "[verify]\ntest = \"exit 1\"\n", nil)
	opt := bgOpts(project)
	p, n := baseGates(context.Background(), opt, base, 0)
	if len(p) != 1 || !strings.Contains(p[0], "Fix the base") || !strings.HasSuffix(p[0], "relaunch with --skip-base-gates") {
		t.Errorf("escape missing: %v", p)
	}
	opt = bgOpts(bgProjectDir(t))
	opt.RunID = "R1"
	p, n = baseGates(context.Background(), opt, base, 0)
	if len(p) != 0 || len(n) != 1 || !strings.Contains(n[0], "not re-run on resume (checked when run R1 was launched)") {
		t.Errorf("resume: %v %v", p, n)
	}
	if _, err := os.Stat(opt.StateDir); err == nil {
		t.Error("resume wrote the state dir")
	}
}

func TestBaseGatesKeyHasPath(t *testing.T) {
	if baseGatesKey("t", nil, "/a") == baseGatesKey("t", nil, "/b") {
		t.Error("PATH not in the cache key")
	}
}

func bgProjectDir(t *testing.T) string {
	p, _ := bgProject(t, "[verify]\ntest = \"exit 1\"\n", nil)
	return p
}
