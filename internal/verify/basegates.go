package verify

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
)

// BaseGateResult is one gate command run once at the base commit.
type BaseGateResult struct {
	Name, Shell string
	Timeout     time.Duration // as configured
	ExitCode    int
	Duration    time.Duration
	TimedOut    bool // hit the measurement cap (MeasureCap), not Timeout
	Log         string
}

// MeasureCap is how long a base gate may run while being measured: past its
// configured timeout, so a suite slower than its timeout is measured instead
// of just killed, but by at most 10 minutes, so a hung gate cannot hold
// preflight for hours.
func MeasureCap(timeout time.Duration) time.Duration {
	return timeout + min(timeout, 10*time.Minute)
}

// RunBaseGates exports commit base into a fresh directory, the way
// runCleanCheckout does (owned repo, verifier-written export, fresh HOME,
// commandEnv), and runs every command once, in order, each capped at
// MeasureCap. It tells whether the base itself passes the gates, before any
// task is blamed for it. Logs go to logDir (created; the caller keeps it on
// failure). ctx cancellation is an error.
func RunBaseGates(ctx context.Context, project gitx.Repo, base string, cmds []Command, logDir string) ([]BaseGateResult, error) {
	if err := gitx.RequireFullSHA(base); err != nil {
		return nil, fmt.Errorf("base gates: %w", err)
	}
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return nil, fmt.Errorf("base gates: log dir: %w", err)
	}
	work, err := os.MkdirTemp("", "gosplan-basegates-*")
	if err != nil {
		return nil, fmt.Errorf("base gates: work dir: %w", err)
	}
	defer os.RemoveAll(work)
	home := filepath.Join(work, "home")
	tree := filepath.Join(work, "export")
	for _, d := range []string{home, tree} {
		if err := os.Mkdir(d, 0o755); err != nil {
			return nil, fmt.Errorf("base gates: %w", err)
		}
	}
	owned, err := gitx.NewOwned(filepath.Join(work, "repo.git"))
	if err != nil {
		return nil, fmt.Errorf("base gates: %w", err)
	}
	if err := owned.FetchFrom(ctx, project.Dir, base, base, home); err != nil {
		return nil, fmt.Errorf("base gates: %w", err)
	}
	if err := owned.Export(base, tree); err != nil {
		return nil, fmt.Errorf("base gates: export of %.12s failed: %w", base, err)
	}
	env := commandEnv(home)
	var out []BaseGateResult
	for _, c := range cmds {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("base gates: interrupted: %w", ctx.Err())
		}
		logPath := logPathFor(logDir, "base", c.Name)
		o := runCommand(ctx, tree, env, c.Shell, MeasureCap(c.Timeout), logPath, nil)
		switch {
		case o.Interrupted:
			return nil, fmt.Errorf("base gates: interrupted while running %s", c.Name)
		case o.SandboxErr != nil:
			return nil, fmt.Errorf("base gates: sandbox for %s did not start: %w", c.Name, o.SandboxErr)
		case o.Err != nil:
			return nil, fmt.Errorf("base gates: %s could not start: %w", c.Name, o.Err)
		}
		out = append(out, BaseGateResult{Name: c.Name, Shell: c.Shell, Timeout: c.Timeout,
			ExitCode: o.ExitCode, Duration: o.Duration, TimedOut: o.TimedOut, Log: logPath})
	}
	return out, nil
}
