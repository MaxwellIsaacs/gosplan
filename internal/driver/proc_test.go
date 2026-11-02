package driver

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
)

func TestProcStartTimeAndOwns(t *testing.T) {
	c := exec.Command("sleep", "30")
	c.Env = append(os.Environ(), EnvNonce+"=run.abc")
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Process.Kill(); _ = c.Wait() }()
	pid := c.Process.Pid
	st, err := ProcStartTime(pid)
	if err != nil || st == 0 {
		t.Fatalf("ProcStartTime = %d, %v", st, err)
	}
	if self, _ := ProcStartTime(os.Getpid()); self > st {
		t.Errorf("child started at %d, before this test process (%d)", st, self)
	}
	for _, c := range []struct {
		start uint64
		nonce string
		want  bool
	}{
		{st, "", true},            // start time matches
		{st + 1, "run.abc", true}, // nonce matches
		{st + 1, "run.abd", false},
		{0, "", false},
	} {
		if got := Owns(pid, c.start, c.nonce); got != c.want {
			t.Errorf("Owns(%d, %d, %q) = %v, want %v", pid, c.start, c.nonce, got, c.want)
		}
	}
	if Owns(1, 0, "x") {
		t.Error("Owns(1) = true")
	}
	if h := NonceHolders("run."); h[pid] != "run.abc" {
		t.Errorf("NonceHolders = %v, want pid %d", h, pid)
	}
}
