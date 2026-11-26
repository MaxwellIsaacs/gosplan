package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// policy: each probe step is bounded to a few seconds; probes run once per run.
const probeStepTimeout = 10 * time.Second

// Caps is what the probe found the host can do.
type Caps struct {
	Net    string
	Claude string
	Scope  bool
	Notes  []string
}

// Probe checks, before a run starts, that the sandbox p describes can run
// claude with the wanted network mode and (wantScope) a systemd scope
// (spec §8, steps 1-3, 5 and 6; the credential step is the caller's).
func Probe(ctx context.Context, p Profile, claude string, wantNet string, wantScope bool) (Caps, error) {
	var caps Caps
	if _, err := exec.LookPath(p.Bwrap); err != nil {
		return caps, fmt.Errorf("bwrap %s not found: %v", p.Bwrap, err)
	}
	truePath, err := probeTrue(p.System)
	if err != nil {
		return caps, err
	}
	base := p
	base.Scope = nil
	if base.Net == "" || base.Net == NetPasta {
		base.Net = NetNone
	}
	if err := probeRun(ctx, base, nil, []string{truePath}); err != nil {
		return caps, fmt.Errorf("user namespaces unavailable: %w", err)
	}

	fi, err := os.Stat(claude)
	if err != nil || fi.IsDir() || fi.Mode()&0o111 == 0 || !filepath.IsAbs(claude) {
		return caps, fmt.Errorf("claude %s does not exist or is not executable", claude)
	}
	if !Inside(claude, allViewMounts(p)) {
		return caps, fmt.Errorf("claude %s is not inside the sandbox view (add its directory with --sandbox-ro)", claude)
	}
	caps.Claude = claude

	viewPath := ViewPath(os.Getenv("PATH"), allViewMounts(p))
	git, ok := lookIn("git", viewPath)
	if !ok {
		return caps, errors.New("git not found on PATH inside the sandbox view")
	}
	if err := probeRun(ctx, base, []string{"PATH=" + viewPath}, []string{git, "--version"}); err != nil {
		return caps, fmt.Errorf("git does not run inside the sandbox: %w", err)
	}

	switch wantNet {
	case "host":
		caps.Net = "host"
		caps.Notes = append(caps.Notes, "sandbox network host: the worker reaches every localhost service and abstract socket of this machine")
	case "none":
		caps.Net = "none"
		np := base
		np.Net = NetNone
		if err := probeRun(ctx, np, nil, []string{truePath}); err != nil {
			return caps, fmt.Errorf("net none: %w", err)
		}
	case "pasta", "auto":
		pp := p
		pp.Net = NetPasta
		pp.Scope = nil
		cctx, cancel := context.WithTimeout(ctx, probeStepTimeout)
		err := probeNet(cctx, pp)
		cancel()
		if err != nil {
			if wantNet == "auto" {
				return caps, fmt.Errorf("net auto: %v; pass --sandbox-net none or host explicitly", err)
			}
			return caps, fmt.Errorf("net pasta: %v", err)
		}
		caps.Net = "pasta"
	default:
		return caps, fmt.Errorf("net %q is not one of auto|pasta|none|host", wantNet)
	}

	if wantScope {
		sp := base
		var run string
		if p.Scope != nil {
			run = p.Scope.SystemdRun
		}
		if run == "" {
			run = "systemd-run"
		}
		sp.Scope = &Scope{SystemdRun: run, Unit: fmt.Sprintf("gosplan-probe-%d", os.Getpid())}
		if err := probeRun(ctx, sp, nil, []string{truePath}); err != nil {
			return caps, fmt.Errorf("limits requested but no systemd user scope (check XDG_RUNTIME_DIR and linger): %w", err)
		}
		caps.Scope = true
	}
	return caps, nil
}

// Probe implements Backend with the package-level Probe.
func (Bwrap) Probe(ctx context.Context, p Profile, claude string, wantNet string, wantScope bool) (Caps, error) {
	return Probe(ctx, p, claude, wantNet, wantScope)
}

// allViewMounts is everything that makes paths visible inside.
func allViewMounts(p Profile) []Mount {
	return append(append([]Mount{}, p.System...), p.Mounts...)
}

// probeTrue finds `true` on the view's PATH (each entry resolved and Inside
// the view, see ViewPath). The name is kept unresolved: multicall binaries
// (coreutils on NixOS) pick the applet from argv[0]. The resolved target
// must be Inside the view too.
func probeTrue(view []Mount) (string, error) {
	t, ok := lookIn("true", ViewPath(os.Getenv("PATH"), view))
	if !ok {
		return "", errors.New("true not found on PATH inside the sandbox view")
	}
	r, err := filepath.EvalSymlinks(t)
	if err != nil || !Inside(r, view) {
		return "", fmt.Errorf("true (%s) is not inside the sandbox view", t)
	}
	return t, nil
}

func lookIn(name, pathEnv string) (string, bool) {
	for _, d := range filepath.SplitList(pathEnv) {
		c := filepath.Join(d, name)
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return c, true
		}
	}
	return "", false
}

// probeRun runs inner inside p with a minimal environment (plus extra, plus
// the user-bus variables when p carries a scope, as a launch does) and
// returns a one-line error carrying the first line of stderr.
func probeRun(ctx context.Context, p Profile, extra []string, inner []string) error {
	argv, err := Argv(p, inner)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, probeStepTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = append([]string{}, extra...)
	if p.Scope != nil {
		for _, n := range scopeUnsetenv[:2] {
			if v := os.Getenv(n); v != "" {
				cmd.Env = append(cmd.Env, n+"="+v)
			}
		}
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if line := firstNonEmptyLine(stderr.String()); line != "" {
			return errors.New(line)
		}
		if ctx.Err() != nil {
			return fmt.Errorf("timed out after %s", probeStepTimeout)
		}
		return fmt.Errorf("%v", err)
	}
	return nil
}

func firstNonEmptyLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}
