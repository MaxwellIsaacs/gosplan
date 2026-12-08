package verifyexec

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// Exec{CacheDir} passes --cache <dir> after Args; Args itself never has it,
// and an Exec without a cache dir passes none.
func TestVerifyExecCacheDir(t *testing.T) {
	bin, argvFile := fakeNR(t)
	t.Setenv("FAKE_STDOUT", passJSON)
	out, err := Exec{GosplanBin: bin, OutDir: t.TempDir(), Timeout: time.Minute,
		CacheDir: "/state/verify-cache/abc"}.Verify(context.Background(), req())
	if err != nil || out.Exit != 0 {
		t.Fatalf("%v %+v", err, out)
	}
	b, _ := os.ReadFile(argvFile)
	got := strings.Split(strings.TrimSpace(string(b)), "\n")
	i := slices.Index(got, "--cache")
	if i < 0 || i+1 >= len(got) || got[i+1] != "/state/verify-cache/abc" {
		t.Fatalf("argv lacks --cache <dir>: %q", got)
	}
	if a := Args(req()); slices.Contains(a, "--cache") || !slices.Equal(got[:len(a)], a) {
		t.Fatalf("--cache must come after Args, and Args must not have it: argv %q, Args %q", got, a)
	}

	run(t, bin, req())
	b, _ = os.ReadFile(argvFile)
	if strings.Contains(string(b), "--cache") {
		t.Errorf("--cache passed without CacheDir:\n%s", b)
	}
}
