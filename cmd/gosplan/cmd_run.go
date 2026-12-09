package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/runner"
)

// sizeFlag is a byte count written as 3G, 500M, 1024K or plain bytes.
type sizeFlag int64

func (z *sizeFlag) String() string { return strconv.FormatInt(int64(*z), 10) }
func (z *sizeFlag) Set(s string) error {
	mult := int64(1)
	switch t := strings.ToUpper(strings.TrimSuffix(strings.ToUpper(s), "B")); {
	case strings.HasSuffix(t, "G"):
		mult, s = 1<<30, strings.TrimSuffix(t, "G")
	case strings.HasSuffix(t, "M"):
		mult, s = 1<<20, strings.TrimSuffix(t, "M")
	case strings.HasSuffix(t, "K"):
		mult, s = 1<<10, strings.TrimSuffix(t, "K")
	default:
		s = t
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 {
		return fmt.Errorf("want a size like 3G or 500M")
	}
	*z = sizeFlag(f * float64(mult))
	return nil
}

// onOff is a boolean flag that also accepts on/off (--usage-probe=off).
type onOff bool

func (b *onOff) String() string   { return strconv.FormatBool(bool(*b)) }
func (b *onOff) IsBoolFlag() bool { return true }
func (b *onOff) Set(v string) error {
	switch v {
	case "on":
		*b = true
		return nil
	case "off":
		*b = false
		return nil
	}
	x, err := strconv.ParseBool(v)
	if err != nil {
		return fmt.Errorf("want true|false|on|off, got %q", v)
	}
	*b = onOff(x)
	return nil
}

// cmdRun implements `gosplan run`: exit 0 complete, 1 halted, 2 error or aborted.
func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	var o runner.Options
	fs.StringVar(&o.SpecDir, "spec", "", "spec directory (prompts/sequence.txt, prompts/<id>.md)")
	fs.StringVar(&o.Project, "project", "", "project git repo")
	fs.StringVar(&o.StateDir, "state-dir", "", "state directory (default $XDG_STATE_HOME/gosplan/<project>-<hash>)")
	d := runner.Defaults
	fs.StringVar(&o.BaseRef, "base", d.BaseRef, "base ref of a new run, resolved once to a full SHA; with --continue/--on-run, a descendant of that run's base to build on instead")
	fs.StringVar(&o.RunID, "run", "", "resume this run id")
	fs.IntVar(&o.MaxParallel, "max-parallel", d.MaxParallel, "most tasks running or verifying at once")
	fs.IntVar(&o.MaxAttempts, "max-attempts", d.MaxAttempts, "attempts per task")
	fs.DurationVar(&o.StallTimeout, "stall-timeout", d.StallTimeout, "kill a worker silent for this long")
	fs.DurationVar(&o.RetryBase, "retry-base", d.RetryBase, "retry backoff base: min(base*2^(n-1), 5m)")
	fs.StringVar(&o.Claude, "claude", d.Claude, "claude binary")
	fs.StringVar(&o.Model, "model", d.Model, "model for attempt 1")
	fs.StringVar(&o.RetryModel, "retry-model", d.RetryModel, "model for later attempts")
	fs.IntVar(&o.MaxTurns, "max-turns", d.MaxTurns, "claude --max-turns")
	fs.StringVar(&o.GosplanBin, "gosplan-bin", "", "gosplan binary used for `gosplan verify` (default: this binary)")
	fs.DurationVar(&o.VerifyTimeout, "verify-timeout", d.VerifyTimeout, "stop one `gosplan verify` after this long (could not verify)")
	fs.StringVar(&o.AttestKey, "attest-key", "", "ed25519 private key to sign verdicts (default: unsigned)")
	fs.BoolVar(&o.RequireAttest, "require-attest", false, "fail before any task runs when no key is usable")
	fs.StringVar(&o.Mutation, "mutation", d.Mutation, "advisory|off: gremlins after each pass (never decides)")
	fs.StringVar(&o.Gremlins, "gremlins", d.Gremlins, "gremlins binary")
	probe := onOff(true)
	fs.Var(&probe, "usage-probe", "run the $0 `claude -p /usage` probe when windows are stale (true|false)")
	dry := fs.Bool("dry-run", false, "validate the spec, print tasks and ready order; touch nothing (with --project: also run the preflight)")
	fs.BoolVar(&o.SkipPreflight, "skip-preflight", false, "skip the launch checks (claude flags, gate commands on PATH, free disk)")
	fs.BoolVar(&o.SkipBaseGates, "skip-base-gates", false, "skip the preflight run of every verify gate once at the base commit (a base that already fails a gate, or a timeout below the clean-base runtime, is otherwise refused)")
	minFree := sizeFlag(runner.DefaultMinFreeDisk)
	fs.Var(&minFree, "min-free-disk", "halt disk_low below this much free space (e.g. 3G, 500M); preflight needs max(this, --max-parallel x largest build cache seen) free and warns under twice this ($"+minFreeDiskEnv+" sets the default)")
	fs.StringVar(&o.Continue, "continue", "", "new run of every task that did not pass in this ended run, on its passed work")
	fs.StringVar(&o.OnRun, "on-run", "", "new run on this ended run's passed work (with --only)")
	only := fs.String("only", "", "comma-separated task ids to run (with --on-run)")
	budgetFlags(fs, &o)
	sandboxMode := sandboxFlags(fs, &o)
	resolveGates := gateFlags(fs, &o)
	resolveNight := nightFlags(fs, &o)
	if err := fs.Parse(args); err != nil {
		return exitError
	}
	if err := resolveNight(os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, "gosplan run:", err)
		return exitError
	}
	if err := resolveGates(); err != nil {
		fmt.Fprintln(os.Stderr, "gosplan run:", err)
		return exitError
	}
	if err := resolveSandboxFlags(fs, &o, *sandboxMode, os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, "gosplan run:", err)
		return exitError
	}
	if v := os.Getenv(minFreeDiskEnv); v != "" && !flagWasSet(fs, "min-free-disk") {
		if err := minFree.Set(v); err != nil {
			fmt.Fprintf(os.Stderr, "gosplan run: %s: %v\n", minFreeDiskEnv, err)
			return exitError
		}
	}
	o.MinFreeDisk = int64(minFree)
	if *only != "" {
		for _, id := range strings.Split(*only, ",") {
			if id = strings.TrimSpace(id); id != "" {
				o.Only = append(o.Only, id)
			}
		}
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "claude":
			o.ClaudeExplicit = true
		case "gosplan-bin":
			o.GosplanBinExplicit = true
		case "base":
			o.BaseExplicit = true
		}
	})
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "gosplan run: unexpected arguments %v\n", fs.Args())
		return exitError
	}
	if err := applyRunEnv(fs, &o, os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, "gosplan run:", err)
		return exitError
	}
	if *dry {
		if o.SpecDir == "" {
			fmt.Fprintln(os.Stderr, "gosplan run: --spec is required")
			return exitError
		}
		if err := runner.DryRun(o.SpecDir, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "gosplan run:", err)
			return exitError
		}
		if o.Project != "" && !o.SkipPreflight {
			o.Stderr = os.Stderr
			if err := runner.DryRunPreflight(context.Background(), o, os.Stdout); err != nil {
				fmt.Fprintln(os.Stderr, "gosplan run:", err)
				return exitError
			}
			if o.Sandbox == runner.SandboxOn {
				if err := runner.DryRunSandbox(context.Background(), o, os.Stdout); err != nil {
					fmt.Fprintln(os.Stderr, "gosplan run:", err)
					return exitError
				}
			}
		}
		return exitPass
	}
	o.UsageProbe = bool(probe)
	o.GosplanVersion = version
	o.Stdout, o.Stderr = os.Stdout, os.Stderr

	// The first SIGINT/SIGTERM aborts the run (bounded: workers killed, at
	// most driver.ExitGrace + reconcile.AbortWait of waiting, then the DB
	// writes). After it, signals get their default action again, so a
	// second one ends gosplan run at once.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop)
	out, err := runner.Run(ctx, o)
	var unavailable *runner.SandboxUnavailable
	if errors.As(err, &unavailable) {
		// Refused before anything was written (spec §8): no downgrade.
		fmt.Fprintln(os.Stderr, "gosplan run:", err)
		return exitError
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "gosplan run:", err)
		if out.Status != core.RunHalted {
			return exitError
		}
		// Halted, and then the bookkeeping (log flush, report) failed too,
		// e.g. a read-only state dir: still report the halt, exit 1.
	}
	status := out.Status
	if out.Reason != "" && out.Status == core.RunHalted {
		// The reason can be long (it names every task); the report has it all.
		status += " (" + out.Reason + ")"
	}
	fmt.Fprintf(os.Stderr, "gosplan run: run %s %s; report %s\n", out.Run, status, out.ReportPath)
	switch out.Status {
	case core.RunComplete:
		return exitPass
	case core.RunHalted:
		return exitFail
	}
	return exitError
}

// budgetHelp is the claim every budget flag's help carries (spec §3, §13.1).
const budgetHelp = "--max-budget-usd is a client-side list-price estimate; it does not cap plan usage. " +
	"Token and USD numbers are estimates and every budget default is policy, not measurement."

// budgetFlags registers the OPERATION_VITTLES flags of gosplan run on fs.
func budgetFlags(fs *flag.FlagSet, o *runner.Options) {
	d := runner.Defaults
	fs.Func("budget", "budget gate mode off|observe|enforce (default: budget.mode of the config file; observe when there is none). "+budgetHelp,
		func(v string) error {
			switch v {
			case "off", "observe", "enforce":
				o.Budget = v
				return nil
			}
			return fmt.Errorf("want off, observe or enforce, got %q", v)
		})
	fs.StringVar(&o.BudgetConfig, "budget-config", "", "budget config TOML (default <state>/budget.toml); a file must set budget.mode. Budget defaults are policy")
	fs.Func("deadline", "no attempt starts after TIME and live workers stop at it (RFC 3339, or HH:MM = the next such local time); enforced in observe mode too",
		func(v string) error {
			t, err := parseDeadline(v, time.Now())
			if err != nil {
				return err
			}
			o.Deadline = &t
			return nil
		})
	fs.Func("cap-window", "POOL=FRACTION: this run may use at most FRACTION (0,1] of the pool's window (repeatable; attributable use is an estimate); reaching it drains the run",
		func(v string) error {
			pool, frac, ok := strings.Cut(v, "=")
			if !ok || strings.TrimSpace(pool) == "" {
				return fmt.Errorf("want POOL=FRACTION, got %q", v)
			}
			f, err := strconv.ParseFloat(frac, 64)
			if err != nil || !(f > 0 && f <= 1) {
				return fmt.Errorf("%s: the fraction must be a number in (0,1], got %q", pool, frac)
			}
			if o.CapWindow == nil {
				o.CapWindow = map[string]float64{}
			}
			o.CapWindow[strings.TrimSpace(pool)] = f
			return nil
		})
	fs.Func("cap-usd-estimate", "drain the run once its client-side USD estimate (settled cost estimates + open belts) reaches X; an estimate, not plan usage",
		func(v string) error {
			x, err := strconv.ParseFloat(v, 64)
			if err != nil || !(x > 0) {
				return fmt.Errorf("want a number > 0, got %q", v)
			}
			o.CapUSD = &x
			return nil
		})
	fs.IntVar(&o.MaxVerifyErrors, "max-verify-errors", d.MaxVerifyErrors, "halt the run verifier_error after N consecutive could-not-verify results (policy; every mode)")
	fs.DurationVar(&o.StallQuietMax, "stall-quiet-max", d.StallQuietMax, "cap on the silence one api_retry line may buy beyond --stall-timeout (policy; every mode)")
}

// parseDeadline reads --deadline: RFC 3339, or HH:MM meaning the next such
// local time after now (today if still ahead, else tomorrow).
func parseDeadline(v string, now time.Time) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	h, m, ok := strings.Cut(v, ":")
	if ok && len(h) == 2 && len(m) == 2 {
		hh, err1 := strconv.Atoi(h)
		mm, err2 := strconv.Atoi(m)
		if err1 == nil && err2 == nil && hh >= 0 && hh <= 23 && mm >= 0 && mm <= 59 {
			now = now.Local()
			t := time.Date(now.Year(), now.Month(), now.Day(), hh, mm, 0, 0, time.Local)
			if !t.After(now) {
				t = t.AddDate(0, 0, 1)
			}
			return t, nil
		}
	}
	return time.Time{}, errors.New("want RFC 3339 (2026-11-05T23:00:00Z) or HH:MM (00:00-23:59), got " + strconv.Quote(v))
}

// defaultSandbox is the built-in default of --sandbox when neither the flag
// nor GOSPLAN_SANDBOX is given. OPERATION_IRONCLAD task 3.a flips it to
// runner.SandboxOn; the -sandbox help shows it as the flag's default.
const defaultSandbox = runner.SandboxOn

// envSandbox sets the --sandbox default when the flag is absent.
const envSandbox = "GOSPLAN_SANDBOX"

// sandboxFlagPrefix names every flag that needs --sandbox on.
const sandboxFlagPrefix = "sandbox-"

// sandboxMulti is a repeatable string flag.
type sandboxMulti []string

func (m *sandboxMulti) String() string { return strings.Join(*m, ",") }
func (m *sandboxMulti) Set(v string) error {
	*m = append(*m, v)
	return nil
}

// sandboxFlags registers the OPERATION_IRONCLAD flags of gosplan run on fs
// (spec §8) and returns the --sandbox value.
func sandboxFlags(fs *flag.FlagSet, o *runner.Options) *string {
	d := runner.SandboxDefaults
	s := &o.SandboxOpts
	mode := fs.String("sandbox", defaultSandbox, "on|off: run every worker, verify command and mutation run in a bubblewrap sandbox; "+
		"when the flag is absent "+envSandbox+"=on|off sets it")
	fs.StringVar(&s.Bwrap, "sandbox-bwrap", d.Bwrap, "bubblewrap binary")
	fs.Var((*sandboxMulti)(&s.RO), "sandbox-ro", "PATH: also visible read-only inside the sandbox, at its host path (repeatable)")
	fs.Var((*sandboxMulti)(&s.RW), "sandbox-rw", "PATH: also visible read-write inside the sandbox, at its host path (repeatable)")
	fs.Var((*sandboxMulti)(&s.Env), "sandbox-env", "NAME: pass this variable of gosplan's environment to workers, when set (repeatable)")
	fs.Var((*sandboxMulti)(&s.VerifySockets), "sandbox-verify-socket", "PATH of a unix socket bound read-write into the verify sandbox only, never a worker's (repeatable)")
	fs.Var((*sandboxMulti)(&s.VerifyEnv), "sandbox-verify-env", "NAME: pass this variable of gosplan's environment to sandboxed verify commands only, when set (repeatable)")
	fs.StringVar(&s.Credential, "sandbox-credential", d.Credential, "token|none: the one inference credential a worker gets")
	fs.DurationVar(&s.TokenMinLife, "sandbox-token-min-life", d.TokenMinLife, "a credentials-file token must be valid this long at launch (policy)")
	fs.DurationVar(&s.CredentialRecheck, "sandbox-credential-recheck", d.CredentialRecheck, "how often a run waiting for a credential with enough life re-reads the credential source; "+
		"while it waits no attempt is spent (policy)")
	fs.StringVar(&s.Net, "sandbox-net", d.Net, "auto|pasta|none|host: worker network (auto never falls back to host)")
	fs.StringVar(&s.VerifyNet, "sandbox-verify-net", d.VerifyNet, "same|pasta|none|host: network of verify commands and mutation runs")
	fs.Var((*sandboxMulti)(&s.NetDeny), "sandbox-net-deny", "CIDR: also unreachable from the sandbox network (repeatable)")
	fs.StringVar(&s.Pasta, "sandbox-pasta", d.Pasta, "pasta binary")
	fs.StringVar(&s.Nft, "sandbox-nft", d.Nft, "nft binary")
	fs.StringVar(&s.SystemdRun, "sandbox-systemd-run", d.SystemdRun, "systemd-run binary (with limits)")
	fs.StringVar(&s.MemoryMax, "sandbox-memory-max", "", "SIZE: MemoryMax of each sandboxed launch's systemd scope (systemd syntax, e.g. 3G; default unset)")
	fs.StringVar(&s.TasksMax, "sandbox-tasks-max", "", "N: TasksMax of each sandboxed launch's systemd scope (default unset)")
	fs.DurationVar(&s.ExtractTimeout, "sandbox-extract-timeout", 0, "bound on extracting a worker's commits (default: the --stall-timeout value)")
	return mode
}

// resolveSandbox picks the mode: the flag when given, else GOSPLAN_SANDBOX
// when non-empty (on|off, anything else is an error), else defaultSandbox.
func resolveSandbox(flagValue string, flagSet bool, getenv func(string) string) (string, error) {
	v, from := flagValue, "--sandbox"
	if !flagSet {
		v, from = getenv(envSandbox), envSandbox
		if v == "" {
			return defaultSandbox, nil
		}
	}
	switch v {
	case runner.SandboxOn, runner.SandboxOff:
		return v, nil
	}
	return "", fmt.Errorf("%s must be on or off, got %q", from, v)
}

// resolveSandboxFlags sets o.Sandbox and refuses --sandbox-* flags with the
// sandbox off.
func resolveSandboxFlags(fs *flag.FlagSet, o *runner.Options, flagValue string, getenv func(string) string) error {
	mode, err := resolveSandbox(flagValue, flagWasSet(fs, "sandbox"), getenv)
	if err != nil {
		return err
	}
	o.Sandbox = mode
	if mode == runner.SandboxOn {
		return nil
	}
	var bad []string
	fs.Visit(func(f *flag.Flag) {
		if strings.HasPrefix(f.Name, sandboxFlagPrefix) {
			bad = append(bad, f.Name)
		}
	})
	if len(bad) > 0 {
		return fmt.Errorf("--%s needs --sandbox on", bad[0])
	}
	return nil
}

// gateFlags registers the OPERATION_TOUCHSTONE flags of gosplan run on fs:
// --merge-gates, --merge-gate-reruns and --verify-cache. The returned
// function, called after Parse, refuses bad values and sets o.
func gateFlags(fs *flag.FlagSet, o *runner.Options) func() error {
	gates := fs.String("merge-gates", runner.MergeGatesOn, "on|off: run the [verify] gate commands on the merged base of a task with two or more deps "+
		"before it is dispatched (red: the task is blocked, no attempt), and on the integration tip after the merges (red: the merge sequence is bisected, "+
		"the first merge that turns it red is blocked and the run halts tip_gate)")
	reruns := fs.Int("merge-gate-reruns", runner.DefaultMergeGateReruns, "N: how many times a red merge or tip gate is rerun before it counts as red "+
		"(policy, not a measurement: there is no flake-rate data behind the default)")
	// What a cache hit trusts (internal/runner/verifycache.go): an entry
	// written by a verify of that tree under the same commands, globs,
	// binary, PATH and sandbox profile, and nothing writing the cache dir
	// since. With the sandbox off every worker can write it (it runs as the
	// operator's uid), so auto is off then; a toolchain a gate fetches at run
	// time is not in the key.
	cache := fs.String("verify-cache", runner.VerifyCacheAuto, "auto|on|off: reuse passing verify and gate results across runs from <state>/verify-cache, "+
		"keyed on the tree, the gate commands, the locked and protected globs, the gosplan binary, PATH and the sandbox profile; "+
		"auto = on with --sandbox on, off with it off (without the sandbox a worker could write the cache). A resume's re-verification never uses it")
	return func() error {
		switch *gates {
		case runner.MergeGatesOn, runner.MergeGatesOff:
		default:
			return fmt.Errorf("--merge-gates must be on or off, got %q", *gates)
		}
		if *reruns < 0 {
			return fmt.Errorf("--merge-gate-reruns must be 0 or more, got %d", *reruns)
		}
		switch *cache {
		case runner.VerifyCacheAuto, runner.VerifyCacheOn, runner.VerifyCacheOff:
		default:
			return fmt.Errorf("--verify-cache must be auto, on or off, got %q", *cache)
		}
		n := *reruns
		o.MergeGates, o.MergeGateReruns, o.VerifyCache = *gates, &n, *cache
		return nil
	}
}
