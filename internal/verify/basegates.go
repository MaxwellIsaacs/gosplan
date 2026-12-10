package verify

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/events"
	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
)

// BaseGateResult is one gate command run once at the base commit.
type BaseGateResult struct {
	Name, Shell string
	Timeout     time.Duration // as configured
	ExitCode    int
	Duration    time.Duration
	TimedOut    bool // hit the time limit it ran under (GateOptions.Cap; MeasureCap by default), not necessarily Timeout
	Log         string
	// Cached is set when RunGates ran nothing: the verify cache holds a
	// pass of these commands on this tree (GateOptions.CacheDir). ExitCode
	// is then 0 and Log is empty.
	Cached bool
}

// MeasureCap is how long a base gate may run while being measured: past its
// configured timeout, so a suite slower than its timeout is measured instead
// of just killed, but by at most 10 minutes, so a hung gate cannot hold
// preflight for hours.
func MeasureCap(timeout time.Duration) time.Duration {
	return timeout + min(timeout, 10*time.Minute)
}

// CommandPath is the PATH gate commands run with (commandEnv): the
// absolute entries of this process's PATH. The verify cache partition is
// keyed on it.
func CommandPath() string { return absolutePath(os.Getenv("PATH")) }

// GateOptions configure RunGates.
type GateOptions struct {
	// Sandbox, when non-nil, is a profile template like UseSandbox's: every
	// command then runs as a sandboxed `gosplan verify` command does, with an
	// export and home of its own and the locked and protected paths of the
	// commit's nightrunner.toml bound read-only. nil: one unsandboxed export.
	Sandbox *sandbox.Profile
	// Cap is the time limit of a command given its configured timeout.
	// nil: MeasureCap.
	Cap func(timeout time.Duration) time.Duration
	// LogTag names the log files (<tag>.<gate>.log) and so the systemd scope
	// units of sandboxed commands; two gate runs that may overlap need
	// different tags. "" = "base".
	LogTag string
	// CacheDir is a verify cache partition (the directory `gosplan verify
	// --cache` reads and writes). When set, a valid pass entry for the
	// commit's tree under verify's key with no scope (the same commands,
	// protected and locked globs) is green without running anything, and an
	// all-green run, every command within its configured timeout, is written
	// there. Only passes are cached. "" = no cache. Like verify's, it must
	// live where no command can write (see the package doc).
	CacheDir string
}

// RunBaseGates exports commit base into a fresh directory, the way
// runCleanCheckout does (owned repo, verifier-written export, fresh HOME,
// commandEnv), and runs every command once, in order, each capped at
// MeasureCap. It tells whether the base itself passes the gates, before any
// task is blamed for it. Logs go to logDir (created; the caller keeps it on
// failure). ctx cancellation is an error.
func RunBaseGates(ctx context.Context, project gitx.Repo, base string, cmds []Command, logDir string) ([]BaseGateResult, error) {
	return RunGates(ctx, project, base, cmds, logDir, GateOptions{})
}

// RunGates runs every command once, in order, on commit, each in a fresh
// export made from a verifier-owned repository (as runCleanCheckout does)
// with a fresh HOME and commandEnv, capped at o.Cap. With o.Sandbox every
// command gets its own export and home and runs inside the sandbox with the
// commit's locked and protected paths read-only, exactly as a sandboxed
// `gosplan verify` runs it. Logs go to logDir/<tag>.<gate>.log (created).
//
// The error is an infrastructure failure, never a gate result: the export
// failed, the sandbox did not start a command, a command could not start,
// or ctx was cancelled.
func RunGates(ctx context.Context, project gitx.Repo, commit string, cmds []Command, logDir string, o GateOptions) ([]BaseGateResult, error) {
	what := "gates"
	tag := o.LogTag
	if tag == "" {
		what, tag = "base gates", "base"
	}
	capOf := o.Cap
	if capOf == nil {
		capOf = MeasureCap
	}
	if err := gitx.RequireFullSHA(commit); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return nil, fmt.Errorf("%s: log dir: %w", what, err)
	}
	work, err := os.MkdirTemp("", "gosplan-basegates-*")
	if err != nil {
		return nil, fmt.Errorf("%s: work dir: %w", what, err)
	}
	defer os.RemoveAll(work)
	home := filepath.Join(work, "home")
	tree := filepath.Join(work, "export")
	for _, d := range []string{home, tree} {
		if err := os.Mkdir(d, 0o755); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
	}
	owned, err := gitx.NewOwned(filepath.Join(work, "repo.git"))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if err := owned.FetchFrom(ctx, project.Dir, commit, commit, home); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}

	// The template is copied: the caller's profile is never written to.
	var tmpl *sandbox.Profile
	if o.Sandbox != nil {
		cp := *o.Sandbox
		if cp.Shim == "" {
			// As UseSandbox: the running gosplan binary. If it cannot be
			// found every command reports a SandboxErr (an error here).
			if exe, err := os.Executable(); err == nil {
				if r, err := filepath.EvalSymlinks(exe); err == nil {
					cp.Shim = r
				}
			}
		}
		tmpl = &cp
	}
	var roGlobs []string
	var cacheKeyOf, treeSHA string
	if tmpl != nil || o.CacheDir != "" {
		// The locked and protected globs of the commit's own config, read
		// through the owned repo (as verify reads the base's).
		cfg, err := LoadConfig(owned.Repo, commit)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		roGlobs = append(append([]string{}, cfg.Protected()...), cfg.LockedPaths()...)
		if o.CacheDir != "" && len(cmds) > 0 {
			if treeSHA, err = owned.TreeSHA(commit); err != nil {
				return nil, fmt.Errorf("%s: tree of %.12s: %w", what, commit, err)
			}
			cacheKeyOf = cacheKey(treeSHA, cmds, cfg.Protected(), cfg.LockedPaths(), nil)
			if e, ok := readCache(o.CacheDir, cacheKeyOf); ok && validCache(e, cacheKeyOf, treeSHA, cmds) {
				out := make([]BaseGateResult, 0, len(cmds))
				for _, c := range cmds {
					out = append(out, BaseGateResult{Name: c.Name, Shell: c.Shell, Timeout: c.Timeout, Cached: true})
				}
				return out, nil
			}
		}
	}

	env := commandEnv(home)
	if tmpl == nil {
		if err := owned.Export(commit, tree); err != nil {
			return nil, fmt.Errorf("%s: export of %.12s failed: %w", what, commit, err)
		}
	}
	var out []BaseGateResult
	for _, c := range cmds {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%s: interrupted: %w", what, ctx.Err())
		}
		logPath := logPathFor(logDir, tag, c.Name)
		dir := tree
		var roBinds []string
		cleanup := func() {}
		if tmpl != nil {
			t, h, exportErr, infra := freshExport(ctx, owned, commit, work)
			if infra != nil {
				return nil, fmt.Errorf("%s: %w", what, infra)
			}
			if exportErr != nil {
				return nil, fmt.Errorf("%s: export of %.12s failed: %w", what, commit, exportErr)
			}
			cleanup = func() { os.RemoveAll(t); os.RemoveAll(h) }
			dir, env = t, commandEnv(h)
			roBinds = readOnlyPaths(t, roGlobs)
		}
		r := runCommandGate(ctx, tmpl, "cmd:"+c.Name, dir, env, c.Shell, capOf(c.Timeout), logPath, roBinds)
		cleanup()
		switch {
		case r.Interrupted:
			return nil, fmt.Errorf("%s: interrupted while running %s", what, c.Name)
		case r.SandboxErr != nil:
			return nil, fmt.Errorf("%s: sandbox for %s did not start: %w", what, c.Name, r.SandboxErr)
		case r.Err != nil:
			return nil, fmt.Errorf("%s: %s could not start: %w", what, c.Name, r.Err)
		}
		out = append(out, BaseGateResult{Name: c.Name, Shell: c.Shell, Timeout: c.Timeout,
			ExitCode: r.ExitCode, Duration: r.Duration, TimedOut: r.TimedOut, Log: logPath})
	}

	if cacheKeyOf != "" && passedWithinTimeout(out) {
		e := cacheEntry{Key: cacheKeyOf, TreeSHA: treeSHA,
			Gates: []events.GateData{{Name: GateCleanCheckout, Status: events.GatePass}}}
		for _, r := range out {
			e.Gates = append(e.Gates, events.GateData{Name: "cmd:" + r.Name, Status: events.GatePass, DurationMS: r.Duration.Milliseconds()})
			e.Commands = append(e.Commands, events.CommandResult{Name: r.Name, Argv: []string{"bash", "-c", r.Shell},
				ExitCode: 0, DurationMS: r.Duration.Milliseconds()})
		}
		if err := writeCache(o.CacheDir, cacheKeyOf, e); err != nil {
			return nil, fmt.Errorf("%s: write cache: %w", what, err)
		}
	}
	return out, nil
}

// passedWithinTimeout reports whether every command exited 0 within its
// configured timeout: what a verify would record as a pass, so only such a
// run may be written to the verify cache (a run under MeasureCap may pass
// past its timeout).
func passedWithinTimeout(rs []BaseGateResult) bool {
	for _, r := range rs {
		if r.ExitCode != 0 || r.TimedOut || r.Duration > r.Timeout {
			return false
		}
	}
	return true
}
