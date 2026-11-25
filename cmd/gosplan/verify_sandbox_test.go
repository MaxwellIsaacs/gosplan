package main

import (
	"path/filepath"
	"testing"
)

func TestVsbVerifyBadSandboxProfileExits2(t *testing.T) {
	dir, base, head := project(t, "src/feature.txt")
	bad := filepath.Join(t.TempDir(), "no-such-profile.json")
	if code := cmdVerify(verifyArgs(t, dir, base, head, "--sandbox-profile", bad)); code != exitError {
		t.Fatalf("exit %d, want %d", code, exitError)
	}
}
