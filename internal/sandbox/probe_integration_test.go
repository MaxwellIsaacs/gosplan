package sandbox

import (
	"context"
	"os"
	"strings"
	"testing"
)

// TestProbeErrorsAreSingleLine checks the failure contract of Probe: plain,
// one line, no environment values.
func TestProbeErrorsAreSingleLine(t *testing.T) {
	p, claude := probeProfile(t)
	t.Setenv("GOSPLAN_PROBE_SECRET", "s3cr3t-value")
	p.Bwrap = "/nonexistent/bwrap"
	_, err := Probe(context.Background(), p, claude, "none", false)
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.ContainsAny(err.Error(), "\n") || strings.Contains(err.Error(), os.Getenv("GOSPLAN_PROBE_SECRET")) {
		t.Fatalf("bad error %q", err)
	}
}
