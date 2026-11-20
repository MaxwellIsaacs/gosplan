package main

import (
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/runner"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

func TestResolveClaude(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k != "GOSPLAN_CLAUDE" {
				t.Fatalf("read %s", k)
			}
			return v
		}
	}
	for _, c := range []struct {
		name      string
		flag      string
		set       bool
		env       string
		path, src string
	}{
		{"flag beats env", "/f/claude", true, "/e/claude", "/f/claude", "flag"},
		{"flag beats default", "/f/claude", true, "", "/f/claude", "flag"},
		{"env beats default", "claude", false, "/e/claude", "/e/claude", "env"},
		{"empty env is unset", "claude", false, "", "claude", "default"},
		{"empty flag value still counts as given", "", true, "/e/claude", "", "flag"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, s := resolveClaude(c.flag, c.set, env(c.env))
			if p != c.path || s != c.src {
				t.Fatalf("got (%q, %q), want (%q, %q)", p, s, c.path, c.src)
			}
		})
	}
}

func versionJSON(t *testing.T, env ...string) map[string]string {
	t.Helper()
	cmd := exec.Command(runBinaries(t).gosplan, "version", "--json")
	cmd.Env = append(os.Environ(), "GOSPLAN_CLAUDE=") // cleared unless env overrides
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(out), "\n") != 1 {
		t.Fatalf("want exactly one line, got %q", out)
	}
	var m map[string]string
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("%v: %q", err, out)
	}
	return m
}

func TestVersionJSON(t *testing.T) {
	m := versionJSON(t, "GOSPLAN_CLAUDE=/x/claude")
	want := map[string]string{"schema": "gosplan.version/v1", "version": "0.2.0-dev", "claude": "/x/claude", "claude_source": "env"}
	if len(m) != 4 || m["schema"] != want["schema"] || m["version"] != want["version"] || m["claude"] != want["claude"] || m["claude_source"] != want["claude_source"] {
		t.Fatalf("got %v, want %v", m, want)
	}
	m = versionJSON(t)
	if m["claude"] != "claude" || m["claude_source"] != "default" || m["version"] != "0.2.0-dev" || m["schema"] != "gosplan.version/v1" {
		t.Fatalf("no env: %v", m)
	}
}

func TestVersionPlainAndUnknownFlag(t *testing.T) {
	bin := runBinaries(t).gosplan
	out, err := exec.Command(bin, "version").Output()
	if err != nil || string(out) != "0.2.0-dev\n" {
		t.Fatalf("plain version: %q %v", out, err)
	}
	err = exec.Command(bin, "version", "--bogus").Run()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 2 {
		t.Fatalf("unknown flag: want exit 2, got %v", err)
	}
}

// `gosplan run --dry-run` never launches claude, so it cannot show which
// binary is used. These tests run a real (fake-claude) run instead: if the
// wrong binary were used the run would not complete.
func TestRunClaudeFromEnvAndFlagPrecedence(t *testing.T) {
	for _, c := range []struct {
		name     string
		useFlag  bool
		envValue func(f *runFix) string
	}{
		{"env used when no flag", false, func(f *runFix) string { return f.bins.fake }},
		{"flag wins over a bad env", true, func(f *runFix) string { return "/nonexistent/claude" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := runNewFix(t, "e2e-spec")
			runScenario(t, f.scn, "1.a", map[string][]map[string]any{"*": runCommitSteps("1.a", "ok\n")})
			runScenario(t, f.scn, "2.a", map[string][]map[string]any{"*": runCommitSteps("2.a", "ok\n")})
			var args []string
			a := f.args("--usage-probe=false")
			for i := 0; i < len(a); i++ {
				if a[i] == "--claude" {
					if c.useFlag {
						args = append(args, a[i], a[i+1])
					}
					i++
					continue
				}
				args = append(args, a[i])
			}
			res := f.exec([]string{"GOSPLAN_CLAUDE=" + c.envValue(f)}, args...)
			f.mustExit(res, 0)
		})
	}
}

// runApply parses args with the two flags applyRunEnv resolves, registered
// the way cmdRun registers them, and returns the resolved values.
func runApply(t *testing.T, args []string) (claude, budgetCfg string, err error) {
	t.Helper()
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	var o runner.Options
	fs.StringVar(&o.Claude, "claude", runner.Defaults.Claude, "")
	fs.StringVar(&o.BudgetConfig, "budget-config", "", "")
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	err = applyRunEnv(fs, &o, os.Getenv)
	return o.Claude, o.BudgetConfig, err
}

func writeBudgetCfg(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestApplyRunEnv(t *testing.T) {
	cfg := writeBudgetCfg(t, "b.toml", "[budget]\nmode = \"observe\"\n")
	t.Setenv("GOSPLAN_CLAUDE", "/e/claude")
	t.Setenv("GOSPLAN_BUDGET_CONFIG", cfg)
	if c, b, err := runApply(t, nil); err != nil || c != "/e/claude" || b != cfg {
		t.Fatalf("env only: %q %q %v", c, b, err)
	}
	if c, b, err := runApply(t, []string{"--claude", "/f/claude", "--budget-config", "/f/b.toml"}); err != nil || c != "/f/claude" || b != "/f/b.toml" {
		t.Fatalf("flags win: %q %q %v", c, b, err)
	}
	t.Setenv("GOSPLAN_BUDGET_CONFIG", filepath.Join(t.TempDir(), "missing.toml"))
	if _, _, err := runApply(t, nil); err == nil || !strings.Contains(err.Error(), "GOSPLAN_BUDGET_CONFIG") {
		t.Fatalf("missing env file: %v", err)
	}
	t.Setenv("GOSPLAN_BUDGET_CONFIG", writeBudgetCfg(t, "nomode.toml", "[budget]\n"))
	if _, _, err := runApply(t, nil); err == nil || !strings.Contains(err.Error(), "GOSPLAN_BUDGET_CONFIG") || !strings.Contains(err.Error(), "budget.mode") {
		t.Fatalf("env file without budget.mode: %v", err)
	}
}

// `gosplan run --dry-run` is the lightest path that reaches the resolution
// (cmdRun resolves before the dry-run branch): a bad env file fails it, and
// a --budget-config flag means the env is not consulted.
func TestRunDryRunBudgetConfigEnv(t *testing.T) {
	spec := filepath.Join("testdata", "tiers-only")
	dry := func(extra ...string) (int, string) {
		code, out, errs := budgetCLICapture(t, func() int {
			return cmdRun(append([]string{"--dry-run", "--spec", spec, "--project", t.TempDir(), "--state-dir", t.TempDir()}, extra...))
		})
		return code, out + errs
	}
	t.Setenv("GOSPLAN_BUDGET_CONFIG", filepath.Join(t.TempDir(), "missing.toml"))
	if code, out := dry(); code != exitError || !strings.Contains(out, "GOSPLAN_BUDGET_CONFIG") {
		t.Fatalf("missing env file: exit %d\n%s", code, out)
	}
	good := writeBudgetCfg(t, "b.toml", "[budget]\nmode = \"observe\"\n")
	if code, out := dry("--budget-config", good); code != exitPass {
		t.Fatalf("flag must win over a bad env: exit %d\n%s", code, out)
	}
}

// budgetEnvFixture returns a state dir (seeded run r1) and two config files
// of different modes: "off" (to be named by the flag) and "observe" (env).
func budgetEnvFixture(t *testing.T) (state, flagCfg, envCfg string) {
	t.Helper()
	return budgetSeed(t),
		writeBudgetCfg(t, "flag.toml", "[budget]\nmode = \"off\"\n"),
		writeBudgetCfg(t, "env.toml", "[budget]\nmode = \"enforce\"\ncold.unit_fraction = 0.05\n")
}

// Covered: `gosplan budget` (show), `budget explain`, `budget calibrate`
// (and `run`, above). `replay` takes no --budget-config.
func TestBudgetShowConfigEnv(t *testing.T) {
	dir, flagCfg, envCfg := budgetEnvFixture(t)
	t.Setenv("GOSPLAN_BUDGET_CONFIG", envCfg)
	if m := budgetJSON(t, "--state-dir", dir, "--json"); m["mode"] != "enforce" {
		t.Fatalf("env not used: mode %v", m["mode"])
	}
	if m := budgetJSON(t, "--state-dir", dir, "--json", "--budget-config", flagCfg); m["mode"] != "off" {
		t.Fatalf("flag must win: mode %v", m["mode"])
	}
	t.Setenv("GOSPLAN_BUDGET_CONFIG", filepath.Join(t.TempDir(), "missing.toml"))
	code, _, errs := budgetRun(t, "--state-dir", dir, "--json")
	if code != exitError || !strings.Contains(errs, "GOSPLAN_BUDGET_CONFIG") {
		t.Fatalf("missing env file: exit %d stderr %q", code, errs)
	}
}

func TestBudgetExplainConfigEnv(t *testing.T) {
	dir, flagCfg, envCfg := budgetEnvFixture(t)
	// Baseline: no override, the run's recorded observe config decides.
	if got := envExplainText(t, dir); !strings.Contains(got, "observe mode") {
		t.Fatalf("baseline should be an observe-mode refusal:\n%s", got)
	}
	t.Setenv("GOSPLAN_BUDGET_CONFIG", envCfg)
	// An env config overrides the recorded one just as --budget-config does:
	// the decision is made in the file's mode (enforce: no observe-mode line).
	envOut := envExplainText(t, dir)
	if strings.Contains(envOut, "observe mode") {
		t.Fatalf("env config not used:\n%s", envOut)
	}
	flagOut := envExplainText(t, dir, "--budget-config", flagCfg)
	if flagOut == envOut {
		t.Fatalf("flag (mode off) must win over env (mode enforce); both gave:\n%s", flagOut)
	}
	t.Setenv("GOSPLAN_BUDGET_CONFIG", filepath.Join(t.TempDir(), "missing.toml"))
	code, _, errs := budgetRun(t, "explain", "2.a", "--state-dir", dir)
	if code != exitError || !strings.Contains(errs, "GOSPLAN_BUDGET_CONFIG") {
		t.Fatalf("missing env file: exit %d stderr %q", code, errs)
	}
}

func envExplainText(t *testing.T, dir string, extra ...string) string {
	t.Helper()
	code, out, errs := budgetRun(t, append([]string{"explain", "2.a", "--state-dir", dir}, extra...)...)
	if code != exitPass {
		t.Fatalf("explain exit %d: %s", code, errs)
	}
	return out
}

func TestBudgetCalibrateConfigEnv(t *testing.T) {
	dir, flagCfg, envCfg := budgetEnvFixture(t)
	t.Setenv("GOSPLAN_BUDGET_CONFIG", envCfg)
	cfg := func(flagPath string) string {
		s, err := state.OpenReadOnly(filepath.Join(dir, "gosplan.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		c, err := calibrateConfig(s, flagPath)
		if err != nil {
			t.Fatal(err)
		}
		return c.Mode
	}
	if got := cfg(""); got != "enforce" {
		t.Fatalf("env not used: mode %q", got)
	}
	if got := cfg(flagCfg); got != "off" {
		t.Fatalf("flag must win: mode %q", got)
	}
	t.Setenv("GOSPLAN_BUDGET_CONFIG", filepath.Join(t.TempDir(), "missing.toml"))
	old := calibrateNow
	defer func() { calibrateNow = old }()
	code, _, errs := budgetCLICapture(t, func() int { return dispatch([]string{"budget", "calibrate", "--state-dir", dir}) })
	if code != exitError || !strings.Contains(errs, "GOSPLAN_BUDGET_CONFIG") {
		t.Fatalf("missing env file: exit %d stderr %q", code, errs)
	}
}
