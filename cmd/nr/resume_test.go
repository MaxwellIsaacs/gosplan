package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// slowCheck makes the project's test gate take secs seconds, so a test can
// kill nr run while a task is verifying.
func (f *advFix) slowCheck(secs int) {
	f.t.Helper()
	write(f.t, f.project, "check.sh", "sleep "+strconv.Itoa(secs)+"; ls fake-*.txt >/dev/null 2>&1 && ! grep -q BAD fake-*.txt\n")
	git(f.t, f.project, "commit", "-q", "-am", "slow check")
}

// start launches nr run (extra flags appended) without waiting for it.
func (f *advFix) start(extra []string, env ...string) *exec.Cmd {
	f.t.Helper()
	args := append([]string{"run", "--spec", f.spec, "--project", f.project, "--state-dir", f.state,
		"--claude", f.fake, "--nr-bin", f.nr, "--max-parallel", "3", "--max-attempts", "2", "--stall-timeout", "30s",
		"--retry-base", "1s", "--mutation", "off", "--usage-probe=false"}, extra...)
	cmd := exec.Command(f.nr, args...)
	cmd.Dir = f.project
	cmd.Env = append(os.Environ(), append([]string{"ADV_LOG=" + f.logf, "ADV_DB=" + filepath.Join(f.state, "nr.db"),
		"SQLITE3=" + f.sqlite3}, env...)...)
	if err := cmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

// sql runs one statement with the sqlite3 CLI (as a worker could) and
// returns its trimmed output.
func (f *advFix) sql(q string) string {
	f.t.Helper()
	out, err := exec.Command(f.sqlite3, "-cmd", ".timeout 5000", filepath.Join(f.state, "nr.db"), q).CombinedOutput()
	if err != nil {
		f.t.Fatalf("sqlite3 %q: %v\n%s", q, err, out)
	}
	return strings.TrimSpace(string(out))
}

// waitSQL polls until q returns want (2m cap).
func (f *advFix) waitSQL(q, want string) {
	f.t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(f.state, "nr.db")); err == nil {
			out, err := exec.Command(f.sqlite3, "-cmd", ".timeout 2000", filepath.Join(f.state, "nr.db"), q).Output()
			if err == nil && strings.TrimSpace(string(out)) == want {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	f.t.Fatalf("%q never returned %q\nadv.log:\n%s", q, want, f.log())
}

// crash SIGKILLs nr run (only the orchestrator: its workers and verifies
// run in their own process groups and survive, as after a real crash).
func (f *advFix) crash(cmd *exec.Cmd) {
	f.t.Helper()
	_ = cmd.Process.Signal(syscall.SIGKILL)
	_ = cmd.Wait()
}

// runID is the only run in the state dir.
func (f *advFix) runID() string { return f.sql("SELECT id FROM runs") }

// killVerifies SIGKILLs every `nr verify` left running on this fixture's
// project (cleanup for crash tests).
func (f *advFix) killVerifies() {
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, d := range dirs {
		b, err := os.ReadFile(d + "/cmdline")
		if err != nil || !strings.Contains(string(b), "verify\x00--project\x00"+f.project+"\x00") {
			continue
		}
		if pid, err := strconv.Atoi(filepath.Base(d)); err == nil {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// scoperesume (re-review finding 1): the worker edits README outside its
// scope; nr run is killed during verify; scope_json is set to null while it
// is down. Before: the resume re-verified unrestricted and integrated the
// README edit, complete, exit 0. Now the resume halts state_tampered naming
// the scope and nothing is integrated.
func TestRunE2EResumeForgedScope(t *testing.T) {
	f := newAdvFix(t, "1.a", "1.a")
	t.Cleanup(f.killVerifies)
	f.slowCheck(4)
	cmd := f.start(nil, "ADV_MODE=outscope")
	f.waitSQL("SELECT status FROM tasks WHERE id='1.a'", "verifying")
	f.crash(cmd)
	f.sql("UPDATE tasks SET scope_json='null' WHERE id='1.a'")
	res := f.runArgs([]string{"--run", f.runID()}, "ADV_MODE=happy")
	f.wantTampered(res, `tasks row 1.a: scope_json db="[]" spec="[fake-1.a.txt tests/**]"`)
	f.noIntegrated("README", "hacked")
	if n := f.sql("SELECT count(*) FROM runs WHERE integration_sha IS NOT NULL AND integration_sha != ''"); n != "0" {
		t.Errorf("integration_sha recorded on %s runs", n)
	}
}

// Crash loop (re-review finding 4): the worker's attempt is lost every time
// nr run dies (here: kill -9 while it runs; a worker could do it itself).
// Lost attempts are refunded, so before, every resume relaunched it at full
// quota, forever. Now, once the task has MaxAttempts (2) lost/start_failed
// attempts, the next dispatch blocks it `infrastructure` and the run halts.
func TestRunE2ECrashLoopIsBounded(t *testing.T) {
	f := newAdvFix(t, "1.a", "1.a")
	launched := "SELECT count(*) FROM leases WHERE pid IS NOT NULL"
	cmd := f.start(nil, "ADV_MODE=hang")
	f.waitSQL(launched, "1")
	f.crash(cmd)
	run := f.runID()

	cmd = f.start([]string{"--run", run}, "ADV_MODE=hang")
	f.waitSQL("SELECT count(*) FROM attempts WHERE outcome = 'lost'", "1")
	f.waitSQL(launched, "1")
	f.crash(cmd)

	res := f.runArgs([]string{"--run", run}, "ADV_MODE=hang")
	if res.code != 1 || !strings.Contains(res.stderr, "1.a (blocked)") {
		t.Fatalf("want exit 1 with 1.a blocked, got %d\n%s", res.code, res.stderr)
	}
	if got := f.sql("SELECT blocked_reason FROM tasks WHERE id = '1.a'"); got != "infrastructure: 2 lost/start_failed attempts" {
		t.Errorf("blocked_reason %q", got)
	}
	if n := strings.Count(f.log(), "hang 1.a "); n != 2 {
		t.Errorf("worker launched %d times, want 2\n%s", n, f.log())
	}
	if got := f.sql("SELECT group_concat(outcome, ',') FROM (SELECT outcome FROM attempts ORDER BY n)"); got != "lost,lost" {
		t.Errorf("attempt outcomes %q", got)
	}
}
