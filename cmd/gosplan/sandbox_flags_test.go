package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSbflagResolveSandbox: the flag wins, then GOSPLAN_SANDBOX, then
// defaultSandbox; any other value is an error naming its source.
func TestSbflagResolveSandbox(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == envSandbox {
				return v
			}
			return ""
		}
	}
	for _, c := range []struct {
		flag    string
		flagSet bool
		env     string
		want    string
		errHas  string
	}{
		{want: defaultSandbox},
		{env: "on", want: "on"},
		{env: "off", want: "off"},
		{flag: "on", flagSet: true, env: "off", want: "on"},
		{flag: "off", flagSet: true, env: "on", want: "off"},
		{flag: "off", flagSet: true, env: "bogus", want: "off"},
		{env: "yes", errHas: envSandbox},
		{flag: "maybe", flagSet: true, errHas: "--sandbox"},
	} {
		got, err := resolveSandbox(c.flag, c.flagSet, env(c.env))
		if c.errHas != "" {
			if err == nil || !strings.Contains(err.Error(), c.errHas) {
				t.Errorf("%+v: want an error naming %s, got %q, %v", c, c.errHas, got, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%+v: got %q, %v; want %q", c, got, err, c.want)
		}
	}
}

// sbflagNoDB fails when f's state directory holds a gosplan.db.
func sbflagNoDB(t *testing.T, f *runFix) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(f.state, "gosplan.db")); err == nil {
		t.Fatalf("gosplan.db was created in %s", f.state)
	}
}

// TestSbflagCLI: the built binary's sandbox flags: the help default, a bogus
// GOSPLAN_SANDBOX, --sandbox-* with the mode off, and a refused sandboxed
// run (exit 2, sandbox unavailable, nothing written) in a real run and a
// dry run.
func TestSbflagCLI(t *testing.T) {
	f := runNewFix(t, "tiers-only")
	help := f.exec([]string{"GOSPLAN_SANDBOX="}, "run", "-h")
	if !strings.Contains(help.stderr+help.stdout, `(default "`+defaultSandbox+`")`) {
		t.Fatalf("run -h does not show the --sandbox default:\n%s", help.stderr)
	}
	missing := filepath.Join(t.TempDir(), "no-such-bwrap")
	for _, c := range []struct {
		env  []string
		args []string
		want string
	}{
		{[]string{"GOSPLAN_SANDBOX=sometimes"}, nil, "GOSPLAN_SANDBOX must be on or off"},
		{[]string{"GOSPLAN_SANDBOX=on"}, []string{"--sandbox", "nope"}, "--sandbox must be on or off"},
		{[]string{"GOSPLAN_SANDBOX=off"}, []string{"--sandbox-bwrap", missing}, "gosplan run: --sandbox-bwrap needs --sandbox on"},
		{[]string{"GOSPLAN_SANDBOX=on"}, []string{"--sandbox", "off", "--sandbox-ro", "/usr"}, "gosplan run: --sandbox-ro needs --sandbox on"},
		{[]string{"GOSPLAN_SANDBOX="}, []string{"--sandbox-net", "host"}, "--sandbox-net needs --sandbox on"},
		{[]string{"GOSPLAN_SANDBOX=off"}, []string{"--sandbox", "on", "--sandbox-credential", "none", "--sandbox-bwrap", missing}, "gosplan run: sandbox unavailable: "},
		{[]string{"GOSPLAN_SANDBOX=on"}, []string{"--sandbox-credential", "none", "--sandbox-bwrap", missing}, "gosplan run: sandbox unavailable: "},
		{[]string{"GOSPLAN_SANDBOX=off"}, []string{"--sandbox", "on", "--sandbox-credential", "none", "--sandbox-ro", f.state}, "sandbox unavailable: --sandbox-ro"},
	} {
		res := f.exec(c.env, f.args(c.args...)...)
		if res.code != exitError || !strings.Contains(res.stderr, c.want) {
			t.Fatalf("env %q args %q: want exit 2 with %q, got %d\n%s", c.env, c.args, c.want, res.code, res.stderr)
		}
		if strings.Contains(res.stderr, "unsandboxed") {
			t.Fatalf("env %q args %q: the refused run printed the unsandboxed line:\n%s", c.env, c.args, res.stderr)
		}
		sbflagNoDB(t, f)
		if _, err := os.Stat(filepath.Join(f.state, "runs")); err == nil {
			t.Fatalf("env %q args %q: a run directory was created", c.env, c.args)
		}
	}

	// A dry run with the sandbox on runs the probe and prints its refusal;
	// --skip-preflight skips it. Neither writes anything.
	dry := f.exec([]string{"GOSPLAN_SANDBOX=on"}, f.args("--dry-run", "--sandbox-credential", "none", "--sandbox-bwrap", missing)...)
	if dry.code != exitPass || !strings.Contains(dry.stdout, "sandbox: on: sandbox unavailable: bwrap") {
		t.Fatalf("dry run: want exit 0 printing the refusal, got %d\nstdout:\n%s\nstderr:\n%s", dry.code, dry.stdout, dry.stderr)
	}
	skip := f.exec([]string{"GOSPLAN_SANDBOX=on"}, f.args("--dry-run", "--skip-preflight", "--sandbox-bwrap", missing)...)
	if skip.code != exitPass || strings.Contains(skip.stdout, "sandbox:") {
		t.Fatalf("dry run --skip-preflight: want exit 0 without the probe, got %d\n%s", skip.code, skip.stdout)
	}
	sbflagNoDB(t, f)
}
