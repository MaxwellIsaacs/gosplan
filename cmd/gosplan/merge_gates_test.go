package main

import (
	"flag"
	"io"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/runner"
)

func parseGateFlags(args ...string) (runner.Options, error) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var o runner.Options
	resolve := gateFlags(fs, &o)
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	return o, resolve()
}

// The flags parse into Options (the config buildConfig reads), with the
// defaults on, 1 and auto.
func TestMergeGatesFlagsParse(t *testing.T) {
	o, err := parseGateFlags()
	if err != nil || o.MergeGates != runner.MergeGatesOn || o.MergeGateReruns == nil || *o.MergeGateReruns != 1 || o.VerifyCache != runner.VerifyCacheAuto {
		t.Fatalf("defaults: %+v %v", o, err)
	}
	o, err = parseGateFlags("--merge-gates", "off", "--merge-gate-reruns", "0", "--verify-cache", "on")
	if err != nil || o.MergeGates != runner.MergeGatesOff || *o.MergeGateReruns != 0 || o.VerifyCache != runner.VerifyCacheOn {
		t.Fatalf("set: %+v %v", o, err)
	}
	o, err = parseGateFlags("--merge-gate-reruns", "3", "--verify-cache", "off")
	if err != nil || *o.MergeGateReruns != 3 || o.VerifyCache != runner.VerifyCacheOff {
		t.Fatalf("set: %+v %v", o, err)
	}
}

// Bad values are refused.
func TestMergeGatesFlagsReject(t *testing.T) {
	for _, args := range [][]string{
		{"--merge-gates", "maybe"}, {"--merge-gates", "true"}, {"--merge-gate-reruns", "-1"},
		{"--merge-gate-reruns", "x"}, {"--verify-cache", "yes"},
	} {
		if _, err := parseGateFlags(args...); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

// gosplan run: bad values exit 2 before anything runs; the help says the
// rerun default is policy.
func TestMergeGatesFlagsCLI(t *testing.T) {
	f := &runFix{t: t, bins: runBinaries(t)}
	for _, args := range [][]string{
		{"--merge-gates", "maybe"}, {"--merge-gate-reruns", "-1"}, {"--verify-cache", "sometimes"},
	} {
		res := f.exec(nil, append([]string{"run", "--spec", t.TempDir(), "--project", t.TempDir()}, args...)...)
		if res.code != 2 || !strings.Contains(res.stderr, strings.TrimPrefix(args[0], "--")) {
			t.Errorf("gosplan run %v: exit %d, want 2 naming the flag\n%s", args, res.code, res.stderr)
		}
	}
	res := f.exec(nil, "run", "-h")
	out := res.stdout + res.stderr
	for _, s := range []string{"-merge-gates", "-merge-gate-reruns", "-verify-cache", "policy", "(default 1)"} {
		if !strings.Contains(out, s) {
			t.Errorf("gosplan run -h lacks %q", s)
		}
	}
}
