package reconcile

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/driver"
)

// startHolder starts a `sleep 600` in a process group of its own (as a
// worker's setsid child) with nonce in its environment. It is reaped by a
// goroutine (driver.Alive does not count a zombie) and killed at cleanup.
func startHolder(t *testing.T, nonce string) int {
	t.Helper()
	cmd := exec.Command("sleep", "600")
	cmd.Env = append(os.Environ(), "GOSPLAN_ATTEMPT_NONCE="+nonce)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = cmd.Wait() }()
	pid := cmd.Process.Pid
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	return pid
}

func sweepRun(t *testing.T, end func(t *testing.T, l *liveRun)) {
	h := newHarness(t, task("1.a", 1))
	h.cfg.StallTimeout = time.Minute
	h.l.script = func(string, int) step { return step{hang: true, heartbeat: 100 * time.Millisecond} }
	mine := startHolder(t, testRun+".childofworker")
	other := startHolder(t, "another-run.childofworker")
	waitCond(t, 5*time.Second, "both holders visible", func() bool {
		hs := driver.NonceHolders("")
		return hs[mine] != "" && hs[other] != ""
	})
	l := startLive(t, h.cfg)
	waitCond(t, 20*time.Second, "1.a's worker", func() bool { ls, _ := h.l.snapshot(); return len(ls) == 1 })
	end(t, l)
	l.wait(t, 30*time.Second)
	waitCond(t, 15*time.Second, "the run's nonce holder to die", func() bool { return !driver.Alive(mine) })
	if !driver.Alive(other) {
		t.Fatal("a process holding another run's nonce was killed")
	}
}

// After an abort, a worker's child that left its process group is killed;
// another run's process is not.
func TestAbortSweepKillsNonceHolders(t *testing.T) {
	sweepRun(t, func(t *testing.T, l *liveRun) {
		l.cancel()
	})
}

// The same after a halt.
func TestHaltSweepKillsNonceHolders(t *testing.T) {
	sweepRun(t, func(t *testing.T, l *liveRun) {
		l.r.halt(t.Context(), "no_progress: test halt")
		<-l.done
		if l.status != core.RunHalted {
			t.Fatalf("run = %s, want halted", l.status)
		}
	})
}
