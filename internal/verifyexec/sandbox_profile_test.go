package verifyexec

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"context"
)

func TestVsbVerifyPassesSandboxProfile(t *testing.T) {
	bin, argvFile := fakeNR(t)
	t.Setenv("FAKE_STDOUT", passJSON)
	out, err := Exec{GosplanBin: bin, OutDir: t.TempDir(), Timeout: time.Minute,
		SandboxProfile: "/run/verify-profile.json"}.Verify(context.Background(), req())
	if err != nil || out.Exit != 0 {
		t.Fatalf("%v %+v", err, out)
	}
	b, _ := os.ReadFile(argvFile)
	got := strings.Split(strings.TrimSpace(string(b)), "\n")
	i := slices.Index(got, "--sandbox-profile")
	if i < 0 || i+1 >= len(got) || got[i+1] != "/run/verify-profile.json" {
		t.Fatalf("argv lacks --sandbox-profile <path>: %q", got)
	}

	// Unset: the flag is absent.
	run(t, bin, req())
	b, _ = os.ReadFile(argvFile)
	if strings.Contains(string(b), "--sandbox-profile") {
		t.Errorf("flag present without SandboxProfile:\n%s", b)
	}
}
