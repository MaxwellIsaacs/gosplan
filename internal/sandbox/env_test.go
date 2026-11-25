package sandbox

import (
	"slices"
	"strings"
	"testing"
)

func TestWorkerEnv(t *testing.T) {
	base := []string{
		"LANG=en_US.UTF-8", "LC_ALL=C", "LC_CTYPE=", "TERM=xterm", "TZ=UTC",
		"SSH_AUTH_SOCK=/run/user/1000/ssh", "XDG_RUNTIME_DIR=/run/user/1000", "DISPLAY=:0",
		"GOSPLAN_ATTEST_KEY=/k", "GOSPLAN_SANDBOX=off", "HOME=/home/op", "PATH=/usr/bin",
		"MY_VAR=keep-me", "NOT_KEPT=x", "TERM=dup", "NOEQUALS",
	}
	set := []string{"HOME=/home/worker", "PATH=/nix/store/x/bin", "GOSPLAN_TASK=1.a", "TZ=Europe/Zurich", "HOME=/again"}
	got := WorkerEnv(base, []string{"MY_VAR", "UNSET_VAR"}, set)
	want := []string{
		"HOME=/home/worker", "PATH=/nix/store/x/bin", "GOSPLAN_TASK=1.a", "TZ=Europe/Zurich",
		"LANG=en_US.UTF-8", "LC_ALL=C", "TERM=xterm", "MY_VAR=keep-me",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("WorkerEnv =\n%q\nwant\n%q", got, want)
	}
	seen := map[string]bool{}
	for _, kv := range got {
		name, _, _ := strings.Cut(kv, "=")
		if seen[name] {
			t.Fatalf("%s appears twice in %q", name, got)
		}
		seen[name] = true
	}
	for _, leak := range []string{"SSH_AUTH_SOCK", "XDG_RUNTIME_DIR", "DISPLAY", "GOSPLAN_ATTEST_KEY", "GOSPLAN_SANDBOX", "NOT_KEPT", "LC_CTYPE"} {
		if seen[leak] {
			t.Fatalf("%s leaked into %q", leak, got)
		}
	}
}

func TestWorkerEnvEmpty(t *testing.T) {
	if got := WorkerEnv([]string{"SSH_AUTH_SOCK=x", "DISPLAY=:0"}, nil, nil); len(got) != 0 {
		t.Fatalf("WorkerEnv = %q, want nothing", got)
	}
}
