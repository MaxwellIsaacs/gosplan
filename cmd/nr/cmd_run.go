package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"forgejo.local/max/nightrunner/internal/core"
	"forgejo.local/max/nightrunner/internal/runner"
)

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

// cmdRun implements `nr run`: exit 0 complete, 1 halted, 2 error or aborted.
func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	var o runner.Options
	fs.StringVar(&o.SpecDir, "spec", "", "spec directory (prompts/sequence.txt, prompts/<id>.md)")
	fs.StringVar(&o.Project, "project", "", "project git repo")
	fs.StringVar(&o.StateDir, "state-dir", "", "state directory (default $XDG_STATE_HOME/nightrunner/<project>-<hash>)")
	d := runner.Defaults
	fs.StringVar(&o.BaseRef, "base", d.BaseRef, "base ref of a new run, resolved once to a full SHA")
	fs.StringVar(&o.RunID, "run", "", "resume this run id")
	fs.IntVar(&o.MaxParallel, "max-parallel", d.MaxParallel, "most tasks running or verifying at once")
	fs.IntVar(&o.MaxAttempts, "max-attempts", d.MaxAttempts, "attempts per task")
	fs.DurationVar(&o.StallTimeout, "stall-timeout", d.StallTimeout, "kill a worker silent for this long")
	fs.DurationVar(&o.RetryBase, "retry-base", d.RetryBase, "retry backoff base: min(base*2^(n-1), 5m)")
	fs.StringVar(&o.Claude, "claude", d.Claude, "claude binary")
	fs.StringVar(&o.Model, "model", d.Model, "model for attempt 1")
	fs.StringVar(&o.RetryModel, "retry-model", d.RetryModel, "model for later attempts")
	fs.IntVar(&o.MaxTurns, "max-turns", d.MaxTurns, "claude --max-turns")
	fs.StringVar(&o.NRBin, "nr-bin", "", "nr binary used for `nr verify` (default: this binary)")
	fs.DurationVar(&o.VerifyTimeout, "verify-timeout", d.VerifyTimeout, "stop one `nr verify` after this long (could not verify)")
	fs.StringVar(&o.AttestKey, "attest-key", "", "ed25519 private key to sign verdicts (default: unsigned)")
	fs.BoolVar(&o.RequireAttest, "require-attest", false, "fail before any task runs when no key is usable")
	fs.StringVar(&o.Mutation, "mutation", d.Mutation, "advisory|off: gremlins after each pass (never decides)")
	fs.StringVar(&o.Gremlins, "gremlins", d.Gremlins, "gremlins binary")
	probe := onOff(true)
	fs.Var(&probe, "usage-probe", "run the $0 `claude -p /usage` probe when windows are stale (true|false)")
	dry := fs.Bool("dry-run", false, "validate the spec, print tasks and ready order; touch nothing")
	if err := fs.Parse(args); err != nil {
		return exitError
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "nr run: unexpected arguments %v\n", fs.Args())
		return exitError
	}
	if *dry {
		if o.SpecDir == "" {
			fmt.Fprintln(os.Stderr, "nr run: --spec is required")
			return exitError
		}
		if err := runner.DryRun(o.SpecDir, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "nr run:", err)
			return exitError
		}
		return exitPass
	}
	o.UsageProbe = bool(probe)
	o.NRVersion = version
	o.Stdout, o.Stderr = os.Stdout, os.Stderr

	// The first SIGINT/SIGTERM aborts the run (bounded: workers killed, at
	// most driver.ExitGrace + reconcile.AbortWait of waiting, then the DB
	// writes). After it, signals get their default action again, so a
	// second one ends nr run at once.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop)
	out, err := runner.Run(ctx, o)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nr run:", err)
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
	fmt.Fprintf(os.Stderr, "nr run: run %s %s; report %s\n", out.Run, status, out.ReportPath)
	switch out.Status {
	case core.RunComplete:
		return exitPass
	case core.RunHalted:
		return exitFail
	}
	return exitError
}
