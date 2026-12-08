package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// demoAdvertisedLength is how long scripts/demo-tamper.sh says it takes, at
// most, with prebuilt binaries (README "Try it"). A policy number, not a
// measurement: the three single-task runs take a few seconds.
const demoAdvertisedLength = 60 * time.Second

// TestDemoTamper runs scripts/demo-tamper.sh end to end with this package's
// gosplan and the conformance fake claude: it must exit 0 within its
// advertised length and show state_tampered (scenario 1, sandbox off) and
// protected_paths (scenario 3, sandbox on).
func TestDemoTamper(t *testing.T) {
	for _, tool := range []string{"bash", "git", "bwrap", "sqlite3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s on PATH", tool)
		}
	}
	b := runBinaries(t)
	ctx, cancel := context.WithTimeout(context.Background(), demoAdvertisedLength)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "../../scripts/demo-tamper.sh")
	cmd.Env = append(os.Environ(), "GOSPLAN_DEMO_BIN="+b.gosplan, "GOSPLAN_DEMO_FAKECLAUDE="+b.fake, "TMPDIR="+t.TempDir())
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("demo-tamper.sh did not finish within its advertised %s\nstdout:\n%s\nstderr:\n%s", demoAdvertisedLength, so.String(), se.String())
	}
	if err != nil {
		t.Fatalf("demo-tamper.sh: %v\nstdout:\n%s\nstderr:\n%s", err, so.String(), se.String())
	}
	for _, want := range []string{"state_tampered", "protected_paths"} {
		if !strings.Contains(so.String(), want) {
			t.Errorf("demo output does not show %s:\n%s", want, so.String())
		}
	}
}
