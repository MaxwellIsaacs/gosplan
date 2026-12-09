package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
	"github.com/MaxwellIsaacs/gosplan/internal/verify"
)

// baseGatesCacheVersion bumps when the cache entry's meaning changes.
const baseGatesCacheVersion = "base-gates-v1"

// baseGatesCache is a passing run of the gates at one base tree: durations
// only, so a changed timeout in the key misses and a cached pass is still
// compared against the timeouts in force.
type baseGatesCache struct {
	Key   string           `json:"key"`
	Tree  string           `json:"tree"`
	Gates []baseGateTiming `json:"gates"`
}

type baseGateTiming struct {
	Name       string `json:"name"`
	DurationMS int64  `json:"duration_ms"`
}

// baseGatesKey hashes the base tree and each command's name, shell and
// timeout, and the PATH in force (after [env] pinning; a toolchain change
// invalidates a pass): what decides whether the gates pass at base, and how fast.
func baseGatesKey(tree string, cmds []verify.Command, path string) string {
	return baseGatesKeyOf(tree, cmds, path, nil)
}

// baseGatesSandboxKey is baseGatesKey for a sandboxed preflight: the same
// document plus the mode and the normalised verify profile (scope unit and
// shim cleared, the rules file by its content), so a pass is never shared
// between a sandboxed and an unsandboxed preflight, nor between two verify
// profiles (mounts, verify sockets, net mode, limits). The profile holds the
// --sandbox-verify-env names, never their values.
func baseGatesSandboxKey(tree string, cmds []verify.Command, path string, profile sandbox.Profile) (string, error) {
	np, err := normaliseProfile(profile)
	if err != nil {
		return "", err
	}
	return baseGatesKeyOf(tree, cmds, path, &np), nil
}

// baseGatesKeyOf hashes the key document; profile nil is the unsandboxed
// document, byte for byte the one of before the sandboxed key.
func baseGatesKeyOf(tree string, cmds []verify.Command, path string, profile *sandbox.Profile) string {
	type c struct {
		Name    string `json:"name"`
		Shell   string `json:"shell"`
		Timeout int64  `json:"timeout_s"`
	}
	cs := make([]c, 0, len(cmds))
	for _, x := range cmds {
		cs = append(cs, c{x.Name, x.Shell, int64(x.Timeout.Seconds())})
	}
	type doc struct {
		Version  string `json:"version"`
		Tree     string `json:"tree"`
		Commands []c    `json:"commands"`
		Path     string `json:"path"`
	}
	d := doc{baseGatesCacheVersion, tree, cs, path}
	var blob []byte
	if profile == nil {
		blob, _ = json.Marshal(d)
	} else {
		blob, _ = json.Marshal(struct {
			doc
			Sandbox string          `json:"sandbox"`
			Profile sandbox.Profile `json:"profile"`
		}{d, SandboxOn, *profile})
	}
	sum := sha256.Sum256(blob)
	return hex.EncodeToString(sum[:])
}

// timeoutKey names the [verify.timeouts] key behind a gate, and whether the
// config leaves it at the built-in default.
func timeoutKey(cfg *verify.Config, name string) (key string, isDefault bool) {
	t := cfg.Verify.Timeouts
	switch {
	case name == "test":
		return "test_seconds", t.TestSeconds <= 0
	case name == "lint":
		return "lint_seconds", t.LintSeconds <= 0
	case name == "build":
		return "build_seconds", t.BuildSeconds <= 0
	}
	return "custom_seconds", t.CustomSeconds <= 0
}

// baseGates runs the project's gates once at the base commit, before any
// task, so a base that already fails a gate (every task would fail verify
// for errors it did not cause) or a timeout below the clean-base runtime
// (every task would time out) is refused up front instead of costing hours.
// A pass is cached in <state>/preflight, so resume and relaunch do not rerun
// a long suite; failures are never cached. ctx must not carry Preflight's
// short probe timeout. In a dry run nothing is written under the state dir.
func baseGates(ctx context.Context, opt Options, base string, priorProblems int) (problems, notes []string) {
	if opt.RunID != "" && !opt.SkipBaseGates {
		return nil, []string{fmt.Sprintf("base gates: not re-run on resume (checked when run %s was launched)", opt.RunID)}
	}
	problems, notes = baseGatesRun(ctx, opt, base, priorProblems)
	for i := range problems {
		problems[i] += baseGatesEscape
	}
	return problems, notes
}

// baseGatesEscape ends every base-gate problem: the fix comes first, this is
// the way out when the base is meant to fail.
const baseGatesEscape = "; if the base is expected to fail its gates (greenfield: the first task creates the project), relaunch with --skip-base-gates"

// inVerifySandbox ends every base-gate problem of a sandboxed preflight.
const inVerifySandbox = " (in the verify sandbox)"

func baseGatesRun(ctx context.Context, opt Options, base string, priorProblems int) (problems, notes []string) {
	if opt.sandboxMode() == SandboxOn {
		defer func() {
			for i := range problems {
				problems[i] += inVerifySandbox
			}
		}()
	}
	if opt.SkipBaseGates {
		return nil, []string{"base gates skipped (--skip-base-gates)"}
	}
	repo := gitx.Repo{Dir: opt.Project}
	cfg, err := verify.LoadConfig(repo, base)
	if err != nil {
		return nil, nil // the gate-command check reports the config
	}
	cmds := cfg.Commands()
	if len(cmds) == 0 {
		return nil, nil // reported by the verifier's commands_present
	}
	if priorProblems > 0 {
		return nil, []string{"base gates not run: fix the problems above first"}
	}
	tree, err := repo.TreeSHA(base)
	if err != nil {
		return []string{fmt.Sprintf("base gates: tree of %s: %v", short(base), err)}, nil
	}
	// With the sandbox on the gates run in the verify profile the run's
	// verifies use, and the pass is keyed on it.
	var profile *sandbox.Profile
	key := ""
	if opt.sandboxMode() == SandboxOn {
		p, cleanup, err := baseGatesProfile(ctx, opt)
		if err != nil {
			return []string{"base gates: " + err.Error()}, nil
		}
		defer cleanup()
		if key, err = baseGatesSandboxKey(tree, cmds, os.Getenv("PATH"), p); err != nil {
			return []string{"base gates: " + err.Error()}, nil
		}
		profile = &p
	} else {
		key = baseGatesKey(tree, cmds, os.Getenv("PATH"))
	}
	cacheDir := filepath.Join(opt.StateDir, "preflight")
	cachePath := filepath.Join(cacheDir, "base-gates-"+key+".json")

	type timing struct {
		name     string
		shell    string
		timeout  time.Duration
		dur      time.Duration
		exit     int
		capped   bool
		capLimit time.Duration
	}
	var ts []timing
	cached := false
	if b, err := os.ReadFile(cachePath); err == nil {
		var e baseGatesCache
		if json.Unmarshal(b, &e) == nil && e.Key == key && e.Tree == tree && len(e.Gates) == len(cmds) {
			ok := true
			for i, c := range cmds {
				ok = ok && e.Gates[i].Name == c.Name
				ts = append(ts, timing{name: c.Name, timeout: c.Timeout, dur: time.Duration(e.Gates[i].DurationMS) * time.Millisecond})
			}
			if ok {
				cached = true
			} else {
				ts = nil
			}
		}
	}

	var logDir string
	keepLogs := false
	if !cached {
		if opt.dryRun {
			logDir, err = os.MkdirTemp("", "gosplan-basegates-logs-*")
		} else {
			// unique per preflight: a concurrent one must not delete these logs
			if err = os.MkdirAll(cacheDir, 0o755); err == nil {
				logDir, err = os.MkdirTemp(cacheDir, "base-gates-logs-")
			}
		}
		if err != nil {
			return []string{"base gates: " + err.Error()}, nil
		}
		defer func() {
			if !keepLogs {
				os.RemoveAll(logDir)
			}
		}()
		var res []verify.BaseGateResult
		if profile != nil {
			res, err = verify.RunGates(ctx, repo, base, cmds, logDir, verify.GateOptions{Sandbox: profile})
		} else {
			res, err = verify.RunBaseGates(ctx, repo, base, cmds, logDir)
		}
		if err != nil {
			keepLogs = true
			return []string{fmt.Sprintf("%v (log dir: %s)", err, logDir)}, nil
		}
		for _, r := range res {
			t := timing{name: r.Name, shell: r.Shell, timeout: r.Timeout, dur: r.Duration, exit: r.ExitCode,
				capped: r.TimedOut, capLimit: verify.MeasureCap(r.Timeout)}
			if r.TimedOut {
				t.exit = 0
			}
			ts = append(ts, t)
			if r.ExitCode != 0 && !r.TimedOut {
				keepLogs = true
				problems = append(problems, fmt.Sprintf("base gate %s: exit %d at base %s before any task ran (log: %s): every task would fail verify for it. Fix the base (commit the fix, then relaunch), or correct [verify] %s in nightrunner.toml",
					r.Name, r.ExitCode, short(base), r.Log, verifyKey(r.Name)))
			}
		}
	}

	var parts []string
	for _, t := range ts {
		if t.exit != 0 {
			continue // already reported as a failure
		}
		secs := int(math.Round(t.dur.Seconds()))
		tk, def := timeoutKey(cfg, t.name)
		cur := fmt.Sprintf("%s = %d", tk, int(t.timeout.Seconds()))
		if def {
			cur += " (built-in default)"
		}
		suggest := int(math.Ceil(1.5 * t.dur.Seconds()))
		switch {
		case t.capped:
			keepLogs = true
			problems = append(problems, fmt.Sprintf("base gate %s: did not finish in %ds at base (measurement cap) but [verify.timeouts] %s: every task would time out. Set %s to at least %d, or fix the gate",
				t.name, int(t.capLimit.Seconds()), cur, tk, int(1.5*t.capLimit.Seconds())))
		case t.dur > t.timeout:
			problems = append(problems, fmt.Sprintf("base gate %s: took %ds at base but [verify.timeouts] %s: every task would time out. Set %s to at least %d (1.5x the measured time)",
				t.name, secs, cur, tk, suggest))
		case t.dur*3 > t.timeout*2:
			notes = append(notes, fmt.Sprintf("base gate %s: WARNING took %ds of its %ds timeout; verifies run while other workers load the machine, so it may time out. Consider %s = %d",
				t.name, secs, int(t.timeout.Seconds()), tk, suggest))
		}
		parts = append(parts, fmt.Sprintf("%s %.1fs/%ds", t.name, t.dur.Seconds(), int(t.timeout.Seconds())))
	}
	if len(problems) > 0 {
		return problems, notes
	}
	tag := ""
	if cached {
		tag = " (cached)"
	}
	notes = append(notes, fmt.Sprintf("base gates at %s%s: %s", short(base), tag, strings.Join(parts, ", ")))

	if !cached && !opt.dryRun {
		e := baseGatesCache{Key: key, Tree: tree}
		for _, t := range ts {
			e.Gates = append(e.Gates, baseGateTiming{Name: t.name, DurationMS: t.dur.Milliseconds()})
		}
		if b, err := json.Marshal(e); err == nil {
			tmp := cachePath + ".tmp"
			if os.WriteFile(tmp, b, 0o644) == nil {
				os.Rename(tmp, cachePath)
			}
		}
	}
	return nil, notes
}

// baseGatesProfile is the verify profile a sandboxed preflight runs the base
// gates in: verifyProfileTemplate of the run's sandbox decision (opt.sb; a
// dry run, which has not decided yet, decides on its own copy). No run
// directory exists yet, so the scope unit is named from the pid (as the
// probe's) and, with the pasta verify net, the ruleset prepareSandboxRun
// would write goes to a private temporary file outside the state directory,
// set on this copy only. cleanup removes it.
func baseGatesProfile(ctx context.Context, opt Options) (sandbox.Profile, func(), error) {
	nop := func() {}
	sb := opt.sb
	if sb == nil {
		o := opt
		if err := decideSandbox(ctx, &o); err != nil {
			return sandbox.Profile{}, nop, err
		}
		opt, sb = o, o.sb
	}
	p := verifyProfileTemplate(opt, sb, "basegates", strconv.Itoa(os.Getpid()), 0)
	if p.Scope != nil {
		sc := *p.Scope
		sc.Unit = "gosplan-basegates-" + strconv.Itoa(os.Getpid())
		p.Scope = &sc
	}
	if p.Net != sandbox.NetPasta {
		return p, nop, nil
	}
	rules, err := sandboxRuleset(opt.SandboxOpts)
	if err != nil {
		return sandbox.Profile{}, nop, err
	}
	dir, err := os.MkdirTemp("", "gosplan-basegates-rules-*") // 0700
	if err != nil {
		return sandbox.Profile{}, nop, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	p.RulesFile = filepath.Join(dir, sandboxRulesFile)
	if err := writePrivate(p.RulesFile, []byte(rules)); err != nil {
		cleanup()
		return sandbox.Profile{}, nop, err
	}
	return p, cleanup, nil
}

// verifyKey is the [verify] key behind a gate name.
func verifyKey(name string) string {
	if strings.HasPrefix(name, "custom") {
		return "custom"
	}
	return name
}
