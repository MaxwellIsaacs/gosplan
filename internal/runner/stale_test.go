package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A free lock (or none, with nobody holding it open) is a dead orchestrator;
// a flock held on it, or an fd still open on the removed file, is alive.
// The read-only probe never leaves the lock taken.
func TestOrchestratorAlive(t *testing.T) {
	runDir := t.TempDir()
	lock := filepath.Join(runDir, "lock")
	if orchestratorAlive(runDir) {
		t.Fatal("no lock file, nobody holding: want dead")
	}
	f, err := os.OpenFile(lock, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if orchestratorAlive(runDir) {
		t.Fatal("free lock file: want dead")
	}
	g, err := os.OpenFile(lock, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(g.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("the probe left the lock taken: %v", err)
	}
	if !orchestratorAlive(runDir) {
		t.Error("lock held: want alive")
	}
	g.Close()
}

// An orchestrator whose run directory was deleted keeps its flock on the
// unlinked inode: still alive while a process holds the file open.
func TestOrchestratorAliveAfterRunDirRemoved(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), "run")
	if err := os.Mkdir(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(runDir, "lock")
	cmd := exec.Command("sh", "-c", `exec 3>"$1"; echo up; exec sleep 60`, "sh", lock)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	if _, err := out.Read(make([]byte, 3)); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(runDir); err != nil {
		t.Fatal(err)
	}
	if !orchestratorAlive(runDir) {
		t.Error("fd still open on the removed lock: want alive")
	}
	if dead, _, _, err := tryRunLock(runDir); err != nil || dead {
		t.Errorf("tryRunLock: dead=%v err=%v, want alive", dead, err)
	}
	cmd.Process.Kill()
	cmd.Wait()
	deadline := time.Now().Add(5 * time.Second)
	for orchestratorAlive(runDir) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if orchestratorAlive(runDir) {
		t.Error("holder gone: want dead")
	}
}
