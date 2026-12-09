package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/reconcile"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
	"github.com/MaxwellIsaacs/gosplan/internal/verifyexec"
)

func intp(n int) *int { return &n }

// buildConfig wires the merge and tip gates and the verify cache from
// Options (sandbox off).
func TestGatesWiring(t *testing.T) {
	base := Options{Claude: "claude", MaxTurns: 1}
	_, cfg := wireConfig(t, base)
	if _, ok := cfg.Gates.(*gateRunner); !ok || cfg.GateReruns != DefaultMergeGateReruns || !cfg.RunBaseGreen {
		t.Fatalf("default: Gates %T, reruns %d, run base green %v", cfg.Gates, cfg.GateReruns, cfg.RunBaseGreen)
	}
	if cfg.CachedVerifier != nil {
		t.Errorf("the verify cache is on by default with the sandbox off")
	}

	o := base
	o.MergeGates, o.MergeGateReruns = MergeGatesOff, intp(0)
	if _, cfg := wireConfig(t, o); cfg.Gates != nil || cfg.GateReruns != 0 {
		t.Errorf("--merge-gates off --merge-gate-reruns 0: Gates %v, reruns %d", cfg.Gates, cfg.GateReruns)
	}
	o = base
	o.MergeGateReruns = intp(2)
	if _, cfg := wireConfig(t, o); cfg.GateReruns != 2 {
		t.Errorf("--merge-gate-reruns 2: %d", cfg.GateReruns)
	}
	for _, o := range []Options{{SkipBaseGates: true}, {SkipPreflight: true}, {RunID: "R"}} {
		o.Claude, o.MaxTurns = "claude", 1
		if _, cfg := wireConfig(t, o); cfg.RunBaseGreen {
			t.Errorf("%+v: RunBaseGreen without preflight's base gates in this process", o)
		}
	}

	o = base
	o.VerifyCache = VerifyCacheOn
	o.GosplanBin = os.Args[0]
	dir, cfg := wireConfig(t, o)
	cv, ok := cfg.CachedVerifier.(verifyexec.Exec)
	if !ok || !strings.HasPrefix(cv.CacheDir, filepath.Join(dir, "verify-cache")+"/") {
		t.Fatalf("--verify-cache on: CachedVerifier %+v", cfg.CachedVerifier)
	}
	if v := cfg.Verifier.(verifyexec.Exec); v.CacheDir != "" {
		t.Errorf("Verifier has a cache dir %q: resume must re-verify uncached", v.CacheDir)
	}
	if g := cfg.Gates.(*gateRunner); g.cacheDir != cv.CacheDir || g.profilePath != "" {
		t.Errorf("gates: cache %q profile %q", g.cacheDir, g.profilePath)
	}
}

// With the sandbox on, the cached verifier and the gates use the run's
// verify profile; auto turns the cache on.
func TestGatesWiringSandbox(t *testing.T) {
	opt, sb := sbflagSetup(t, false)
	opt.Sandbox, opt.sb = SandboxOn, sb
	opt.Claude, opt.MaxTurns = "claude", 1
	opt.GosplanBin = os.Args[0]
	opt.Stderr = os.Stderr
	dir := t.TempDir()
	opt.StateDir = dir
	if _, err := prepareSandboxRun(&opt, "run", dir); err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(filepath.Join(dir, "gosplan.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := buildConfig(opt, budgetTestSpec(t, nil), st, "run", dir, nil, nil, nil)
	profile := filepath.Join(dir, verifyProfileFile)
	cv, ok := cfg.CachedVerifier.(verifyexec.Exec)
	if !ok || cv.SandboxProfile != profile || !strings.HasPrefix(cv.CacheDir, filepath.Join(dir, "verify-cache")+"/") {
		t.Fatalf("CachedVerifier = %+v", cfg.CachedVerifier)
	}
	if v := cfg.Verifier.(verifyexec.Exec); v.CacheDir != "" || v.SandboxProfile != profile {
		t.Errorf("Verifier = %+v", v)
	}
	if g, ok := cfg.Gates.(*gateRunner); !ok || g.profilePath != profile || g.cacheDir != cv.CacheDir {
		t.Errorf("Gates = %+v", cfg.Gates)
	}
	opt.VerifyCache = VerifyCacheOff
	if cfg := buildConfig(opt, budgetTestSpec(t, nil), st, "run", dir, nil, nil, nil); cfg.CachedVerifier != nil {
		t.Errorf("--verify-cache off with the sandbox on: %+v", cfg.CachedVerifier)
	}
}

// Options refuses bad --merge-gates and --merge-gate-reruns values.
func TestGatesOptionsValidate(t *testing.T) {
	for _, o := range []Options{{MergeGates: "maybe"}, {MergeGateReruns: intp(-1)}} {
		if _, err := o.withDefaults(); err == nil || !strings.Contains(err.Error(), "merge-gate") {
			t.Errorf("%+v: err = %v", o, err)
		}
	}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// The real gateRunner: the commands of nightrunner.toml at the run base,
// red on a non-zero exit or on hitting the configured timeout.
func TestGateRunnerRun(t *testing.T) {
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("nightrunner.toml", "[verify]\ntest = \"test -f ok.txt\"\nlint = \"if [ -f slow ]; then sleep 5; fi\"\n[verify.timeouts]\nlint_seconds = 1\n")
	write("ok.txt", "x")
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "base")
	base := gitIn(t, dir, "rev-parse", "HEAD")
	g := &gateRunner{project: dir, runBase: func(context.Context) (string, error) { return base, nil }}
	ctx := context.Background()
	res, err := g.Run(ctx, base, "t-1", t.TempDir(), false)
	if err != nil || len(res.Failed) != 0 || len(res.Details) != 2 {
		t.Fatalf("green base: %+v %v", res, err)
	}
	gitIn(t, dir, "rm", "-q", "ok.txt")
	write("slow", "")
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "red")
	red := gitIn(t, dir, "rev-parse", "HEAD")
	res, err = g.Run(ctx, red, "t-2", t.TempDir(), false)
	if err != nil || strings.Join(res.Failed, ",") != "cmd:test,cmd:lint" || !res.Details[1].TimedOut {
		t.Fatalf("red commit: %+v %v", res, err)
	}
	tree, err := g.Tree(ctx, red)
	if want := gitIn(t, dir, "rev-parse", red+"^{tree}"); err != nil || tree != want {
		t.Errorf("Tree = %q %v, want %q", tree, err, want)
	}
	var _ reconcile.GateRunner = g
}

// A green gate run writes a verify-cache entry only on its first run: a
// green rerun after a red one is not a single clean pass.
func TestGateRunnerRerunNotCached(t *testing.T) {
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "nightrunner.toml"), []byte("[verify]\ntest = \"true\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "base")
	base := gitIn(t, dir, "rev-parse", "HEAD")
	cache := t.TempDir()
	g := &gateRunner{project: dir, runBase: func(context.Context) (string, error) { return base, nil }, cacheDir: cache}
	entries := func() int {
		t.Helper()
		ents, err := os.ReadDir(cache)
		if err != nil {
			t.Fatal(err)
		}
		return len(ents)
	}
	if res, err := g.Run(context.Background(), base, "t-1", t.TempDir(), true); err != nil || len(res.Failed) != 0 {
		t.Fatalf("rerun: %+v %v", res, err)
	}
	if n := entries(); n != 0 {
		t.Fatalf("a green rerun wrote %d cache entr(ies)", n)
	}
	if res, err := g.Run(context.Background(), base, "t-2", t.TempDir(), false); err != nil || len(res.Failed) != 0 {
		t.Fatalf("first run: %+v %v", res, err)
	}
	if n := entries(); n == 0 {
		t.Fatal("a green first run wrote no cache entry")
	}
}
