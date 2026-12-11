package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// cleanFingerprint hashes what `gosplan clean` must never change: every
// file of the state dir outside worktrees/ (gosplan.db, runs/<run>/...:
// verdicts, reports, events), the project's refs, HEAD and status.
func cleanFingerprint(t *testing.T, f *runFix) string {
	t.Helper()
	h := sha256.New()
	_ = filepath.WalkDir(f.state, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(f.state, p)
		if rel == "worktrees" {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() && !strings.HasPrefix(d.Name(), "gosplan.db-") {
			b, _ := os.ReadFile(p)
			h.Write([]byte(rel + "\x00"))
			h.Write(b)
		}
		return nil
	})
	h.Write([]byte(git(t, f.project, "for-each-ref", "--format=%(refname) %(objectname)")))
	h.Write([]byte(git(t, f.project, "rev-parse", "HEAD")))
	h.Write([]byte(git(t, f.project, "status", "--porcelain")))
	return hex.EncodeToString(h.Sum(nil))
}

func cleanExists(p string) bool { _, err := os.Lstat(p); return err == nil }

// TestRunE2EClean: a run with [clean] sweep_caches_on_pass sweeps the
// node_modules/ of a task as it passes and leaves a failed task's. Then
// `gosplan clean` on the halted run: the dry run lists the passed tasks'
// worktrees and deletes nothing; a held run lock makes the run live, so
// --yes deletes nothing; --yes deletes the passed worktrees and keeps the
// failed one, every branch, the project checkout and the run's records;
// --older-than takes the failed one too. replay --check and status still
// work on the cleaned state.
func TestRunE2EClean(t *testing.T) {
	f := runNewFix(t, "e2e-spec")
	write(t, f.project, "nightrunner.toml", "[verify]\ntest = \"sh check.sh\"\n\n[clean]\nsweep_caches_on_pass = true\n")
	git(t, f.project, "commit", "-q", "-am", "clean config")
	deps := func(task, content string) []map[string]any {
		return append([]map[string]any{{"op": "write", "file": "node_modules/dep/index.js", "content": strings.Repeat("x", 4096)}},
			runCommitSteps(task, content)...)
	}
	runScenario(t, f.scn, "1.a", map[string][]map[string]any{"*": deps("1.a", "ok\n")})
	runScenario(t, f.scn, "2.b", map[string][]map[string]any{"*": deps("2.b", "BAD\n")})
	res := f.run("--mutation", "off")
	f.mustExit(res, 1)
	r := f.report()
	if r.Status != "halted" || runTask(t, r, "1.a").Status != "passed" || runTask(t, r, "2.b").Status != "failed" {
		t.Fatalf("run %s, 1.a %s, 2.b %s", r.Status, runTask(t, r, "1.a").Status, runTask(t, r, "2.b").Status)
	}
	wtDir := func(task string) string { return filepath.Join(f.state, "worktrees", r.Run, task) }
	if !strings.Contains(res.stderr, "sweep_caches_on_pass=true") || !strings.Contains(res.stderr, "caches from passed task 1.a") {
		t.Errorf("stderr lacks the clean config / sweep lines:\n%s", res.stderr)
	}
	if cleanExists(filepath.Join(wtDir("1.a"), "node_modules")) || !cleanExists(filepath.Join(wtDir("1.a"), "fake-1.a.txt")) {
		t.Error("1.a: node_modules not swept on pass, or its work went with it")
	}
	if !cleanExists(filepath.Join(wtDir("2.b"), "node_modules/dep/index.js")) {
		t.Error("2.b failed, but its node_modules was swept")
	}

	// clean also sweeps stale exports in the temp dir: give it an empty one,
	// or the host's own /tmp leftovers change its counts (and get deleted).
	tmp := t.TempDir()
	clean := func(args ...string) runResult {
		return f.exec([]string{"TMPDIR=" + tmp}, append([]string{"clean", "--state-dir", f.state}, args...)...)
	}
	before := cleanFingerprint(t, f)
	passed := []string{"1.a", "2.a", "2.c"}

	// Dry run.
	dry := clean()
	if dry.code != exitPass || !strings.Contains(dry.stdout, "Dry run: nothing deleted") || !strings.Contains(dry.stdout, "total reclaimable") {
		t.Fatalf("dry run: exit %d\n%s%s", dry.code, dry.stdout, dry.stderr)
	}
	for _, id := range passed {
		if !strings.Contains(dry.stdout, wtDir(id)+"\n") || !cleanExists(wtDir(id)) {
			t.Errorf("dry run: %s not listed, or deleted", id)
		}
	}
	if strings.Contains(dry.stdout, wtDir("2.b")+"\n") || !strings.Contains(dry.stdout, "task failed") {
		t.Errorf("dry run lists failed 2.b, or does not say it was kept:\n%s", dry.stdout)
	}

	// Live: another process holds the run lock.
	lf, err := os.Open(filepath.Join(f.state, "runs", r.Run, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	live := clean("--yes")
	lf.Close()
	if live.code != exitPass || !strings.Contains(live.stdout, "nothing to clean") || !strings.Contains(live.stdout, "run is live") {
		t.Errorf("clean --yes on a live run:\n%s%s", live.stdout, live.stderr)
	}
	for _, id := range passed {
		if !cleanExists(wtDir(id)) {
			t.Fatalf("clean deleted %s of a live run", id)
		}
	}

	// Delete.
	del := clean("--yes")
	if del.code != exitPass || !strings.Contains(del.stdout, "deleted 3 item(s), skipped 0") {
		t.Fatalf("clean --yes: exit %d\n%s%s", del.code, del.stdout, del.stderr)
	}
	for _, id := range passed {
		if cleanExists(wtDir(id)) {
			t.Errorf("%s worktree still there", id)
		}
	}
	if !cleanExists(filepath.Join(wtDir("2.b"), "fake-2.b.txt")) {
		t.Error("clean deleted the failed task's worktree without --older-than")
	}
	if got := cleanFingerprint(t, f); got != before {
		t.Error("clean changed gosplan.db, the run's records, a ref or the project checkout")
	}
	if wl := git(t, f.project, "worktree", "list", "--porcelain"); strings.Contains(wl, wtDir("1.a")) {
		t.Errorf("1.a still registered:\n%s", wl)
	}
	if code, out := attestCapture(t, func() int {
		return cmdReplay([]string{"--log", filepath.Join(f.state, "runs", r.Run, "events.jsonl"),
			"--state", filepath.Join(f.state, "runs", r.Run, "state.json"), "--check"})
	}); code != 0 {
		t.Fatalf("replay --check after clean: exit %d: %s", code, out)
	}
	if st := f.exec(nil, "status", "--state-dir", f.state, "--run", r.Run); st.code != exitPass {
		t.Fatalf("status after clean: exit %d\n%s", st.code, st.stderr)
	}

	// --older-than takes the failed task of the ended run once it is old enough.
	if res := clean("--yes", "--older-than", "1h"); !cleanExists(wtDir("2.b")) || res.code != exitPass {
		t.Fatalf("--older-than 1h took a run that ended seconds ago:\n%s", res.stdout)
	}
	time.Sleep(1100 * time.Millisecond)
	old := clean("--yes", "--older-than", "1s")
	if old.code != exitPass || cleanExists(wtDir("2.b")) || !strings.Contains(old.stdout, "--older-than 1s") {
		t.Fatalf("--older-than 1s: exit %d\n%s%s", old.code, old.stdout, old.stderr)
	}
	if got := git(t, f.project, "rev-parse", "--verify", "gosplan/"+r.Run+"/2.b"); len(got) != 40 {
		t.Errorf("2.b branch gone: %q", got)
	}

	// Bad flags.
	for name, args := range map[string][]string{
		"bad duration": {"--older-than", "soon"},
		"unknown run":  {"--run", "nope"},
		"stray arg":    {"extra"},
	} {
		if res := clean(args...); res.code != exitError {
			t.Errorf("%s: exit %d, want %d", name, res.code, exitError)
		}
	}
}

func TestParseAge(t *testing.T) {
	for in, want := range map[string]time.Duration{"36h": 36 * time.Hour, "7d": 7 * 24 * time.Hour, "1d12h": 36 * time.Hour, "90m": 90 * time.Minute} {
		if got, err := parseAge(in); err != nil || got != want {
			t.Errorf("parseAge(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "d", "xd", "1dq"} {
		if _, err := parseAge(in); err == nil {
			t.Errorf("parseAge(%q): want error", in)
		}
	}
}
