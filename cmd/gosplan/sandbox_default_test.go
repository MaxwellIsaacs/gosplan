package main

import (
	"os"
	"testing"
)

// TestMain turns the sandbox off for the whole package: its run tests
// exercise the orchestrator, not the sandbox, and start the built binary
// with os.Environ(). The sandbox has its own tests.
func TestMain(m *testing.M) {
	os.Setenv("GOSPLAN_SANDBOX", "off")
	os.Exit(m.Run())
}
