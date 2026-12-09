package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/MaxwellIsaacs/gosplan/internal/budget"
	"github.com/MaxwellIsaacs/gosplan/internal/runner"
)

// Environment variables that supply operator defaults. Neither reaches a
// worker (internal/runner secretEnv drops both).
const (
	envClaude       = "GOSPLAN_CLAUDE"
	envBudgetConfig = "GOSPLAN_BUDGET_CONFIG"
)

// Sources reported by resolveClaude.
const (
	sourceFlag    = "flag"
	sourceEnv     = "env"
	sourceDefault = "default"
)

// resolveClaude picks the claude binary: --claude when the flag was given,
// else $GOSPLAN_CLAUDE when set and non-empty, else "claude". It does not
// execute or stat the path.
func resolveClaude(flagValue string, flagSet bool, getenv func(string) string) (path, source string) {
	if flagSet {
		return flagValue, sourceFlag
	}
	if v := getenv(envClaude); v != "" {
		return v, sourceEnv
	}
	return "claude", sourceDefault
}

// flagWasSet reports whether name was given on the command line of fs.
func flagWasSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

// resolveBudgetConfig picks the budget config file: --budget-config when
// non-empty, else $GOSPLAN_BUDGET_CONFIG when set and non-empty, else "" (the
// caller's own default, <state>/budget.toml). fromEnv reports the variable
// as the source.
func resolveBudgetConfig(flagValue string, getenv func(string) string) (path string, fromEnv bool) {
	if flagValue != "" {
		return flagValue, false
	}
	if v := getenv(envBudgetConfig); v != "" {
		return v, true
	}
	return "", false
}

// envBudgetErr names GOSPLAN_BUDGET_CONFIG in err when the path came from it.
func envBudgetErr(err error, fromEnv bool) error {
	if err == nil || !fromEnv {
		return err
	}
	return fmt.Errorf("%s: %w", envBudgetConfig, err)
}

// preflightBudgetEnv checks a file named by GOSPLAN_BUDGET_CONFIG the way a
// --budget-config file is checked (it exists and parses, so it sets
// budget.mode), so internal/runner, which never reads the environment, can
// be handed the path and the error still names the variable.
func preflightBudgetEnv(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return envBudgetErr(fmt.Errorf("budget config: %w", err), true)
	}
	if _, _, err := budget.ParseConfig(b); err != nil {
		return envBudgetErr(fmt.Errorf("%s: %w", path, err), true)
	}
	return nil
}

// minFreeDiskEnv sets --min-free-disk's default when the flag is absent, as
// GOSPLAN_ANSWER_WAIT does for --answer-wait. Test suites set it low: their
// state dirs are small and often live on a tmpfs (the verify sandbox's /tmp is
// one, about half of RAM), where the default floor, and the disk soft floor of
// twice it (OPERATION_STAMINA), would park or halt runs that need megabytes.
const minFreeDiskEnv = "GOSPLAN_MIN_FREE_DISK"

// applyRunEnv resolves --claude and --budget-config of `gosplan run` into o
// after fs.Parse, using the environment for what the flags left unset. A
// bad file named by GOSPLAN_BUDGET_CONFIG is an error naming the variable.
func applyRunEnv(fs *flag.FlagSet, o *runner.Options, getenv func(string) string) error {
	o.Claude, _ = resolveClaude(o.Claude, flagWasSet(fs, "claude"), getenv)
	path, fromEnv := resolveBudgetConfig(o.BudgetConfig, getenv)
	if fromEnv {
		if err := preflightBudgetEnv(path); err != nil {
			return err
		}
	}
	o.BudgetConfig = path
	return nil
}
