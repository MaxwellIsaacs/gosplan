package clean

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
	"github.com/MaxwellIsaacs/gosplan/internal/wt"
)

// fix is a project repo on master, a state dir with gosplan.db, and task
// worktrees made by wt.Prepare, so they are real linked worktrees on
// gosplan/<run>/<task> branches. Run and task rows are seeded with SQL.
type fix struct {
	t                     *testing.T
	project, stateDir     string
	base                  string
	now                   time.Time
	s                     *state.Store
	seededSpec, seededRun map[string]bool
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newFix(t *testing.T) *fix {
	t.Helper()
	f := &fix{t: t, project: t.TempDir(), stateDir: t.TempDir(), now: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC),
		seededSpec: map[string]bool{}, seededRun: map[string]bool{}}
	git(t, f.project, "init", "-q", "-b", "master")
	writeFile(t, filepath.Join(f.project, "README"), "fixture\n")
	git(t, f.project, "add", "-A")
	git(t, f.project, "commit", "-q", "-m", "base")
	f.base = git(t, f.project, "rev-parse", "HEAD")
	s, err := state.Open(filepath.Join(f.stateDir, "gosplan.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	f.s = s
	return f
}

func (f *fix) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.s.DB().Exec(q, args...); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

// run seeds a run row. finished is how long before f.now it ended (0 for
// a running run).
func (f *fix) run(id, status string, finished time.Duration) {
	f.t.Helper()
	if !f.seededSpec["x"] {
		f.exec(`INSERT INTO specs (dir, content_sha256, imported_at) VALUES ('/seed/spec', 'seed', '2026-01-01T00:00:00Z')`)
		f.seededSpec["x"] = true
	}
	var fin any
	if status != core.RunRunning {
		fin = f.now.Add(-finished).Format(time.RFC3339Nano)
	}
	f.exec(`INSERT INTO runs (id, spec_id, project, base_sha, status, started_at, finished_at)
		VALUES (?, (SELECT id FROM specs LIMIT 1), ?, ?, ?, ?, ?)`,
		id, f.project, f.base, status, f.now.Add(-finished-time.Hour).Format(time.RFC3339Nano), fin)
}

// task seeds a task with a real worktree. commit makes a commit on its
// branch (so it has work of its own); the worktree also gets the files in
// extra (untracked).
func (f *fix) task(run, id, status string, commit bool, extra map[string]string) string {
	f.t.Helper()
	p, err := wt.Git{}.Prepare(context.Background(), core.PrepareRequest{
		Project: f.project, Run: run, Task: id, BaseSHA: f.base, Root: filepath.Join(f.stateDir, "worktrees"),
	})
	if err != nil {
		f.t.Fatal(err)
	}
	head := f.base
	if commit {
		writeFile(f.t, filepath.Join(p.Dir, "work-"+id+".txt"), "work\n")
		git(f.t, p.Dir, "add", "-A")
		git(f.t, p.Dir, "commit", "-q", "-m", "work "+id)
		head = git(f.t, p.Dir, "rev-parse", "HEAD")
	}
	for name, content := range extra {
		writeFile(f.t, filepath.Join(p.Dir, name), content)
	}
	f.exec(`INSERT INTO tasks (run_id, id, tier, prompt_path, status, deps_source, base_sha, branch, worktree, head_sha)
		VALUES (?, ?, 1, '/seed/spec/prompts/x.md', ?, 'tiers', ?, ?, ?, ?)`, run, id, status, f.base, p.Branch, p.Dir, head)
	return p.Dir
}

func (f *fix) opts() Options {
	return Options{StateDir: f.stateDir, Project: f.project, Now: func() time.Time { return f.now }, TempDir: "-"}
}

func (f *fix) scan(o Options) Plan {
	f.t.Helper()
	p, err := Scan(context.Background(), o)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

func paths(p Plan) []string {
	var out []string
	for _, c := range p.Candidates {
		out = append(out, c.Path)
	}
	sort.Strings(out)
	return out
}

func keptReason(p Plan, path string) string {
	for _, k := range p.Kept {
		if k.Path == path {
			return k.Reason
		}
	}
	return ""
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

// fingerprint hashes every file under the state dir except worktrees/,
// plus the project's refs and HEAD: what clean must never change.
func (f *fix) fingerprint() string {
	f.t.Helper()
	h := sha256.New()
	_ = filepath.WalkDir(f.stateDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(f.stateDir, p)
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
	h.Write([]byte(git(f.t, f.project, "for-each-ref", "--format=%(refname) %(objectname)")))
	h.Write([]byte(git(f.t, f.project, "rev-parse", "HEAD")))
	h.Write([]byte(git(f.t, f.project, "status", "--porcelain")))
	return hex.EncodeToString(h.Sum(nil))
}

// TestCleanDryRunDeletesNothing: the plan lists passed tasks of an ended
// run with sizes and reasons; Scan deletes nothing.
func TestCleanDryRunDeletesNothing(t *testing.T) {
	f := newFix(t)
	f.run("r1", core.RunComplete, time.Hour)
	d := f.task("r1", "1.a", core.StatusPassed, true, map[string]string{"node_modules/x/index.js": strings.Repeat("x", 9000)})
	before := f.fingerprint()
	p := f.scan(f.opts())
	if got := paths(p); len(got) != 1 || got[0] != d {
		t.Fatalf("candidates = %v, want [%s]", got, d)
	}
	c := p.Candidates[0]
	if c.Kind != KindWorktree || c.Bytes < 9000 || !strings.Contains(c.Reason, "task passed") || p.Total != c.Bytes {
		t.Errorf("candidate = %+v total %d", c, p.Total)
	}
	if !exists(filepath.Join(d, "node_modules/x/index.js")) || f.fingerprint() != before {
		t.Error("Scan changed something")
	}
}

// TestCleanNotPassedNeedsOlderThan: a failed or blocked task of an ended
// run stays without --older-than, and with it only once the run finished
// longer ago than DUR.
func TestCleanNotPassedNeedsOlderThan(t *testing.T) {
	f := newFix(t)
	f.run("old", core.RunHalted, 72*time.Hour)
	f.run("new", core.RunHalted, 2*time.Hour)
	oldFail := f.task("old", "2.b", core.StatusFailed, true, nil)
	oldPass := f.task("old", "1.a", core.StatusPassed, true, nil)
	newBlocked := f.task("new", "2.b", core.StatusBlocked, false, nil)

	p := f.scan(f.opts())
	if got := paths(p); len(got) != 1 || got[0] != oldPass {
		t.Fatalf("without --older-than: candidates %v, want only %s", got, oldPass)
	}
	if r := keptReason(p, oldFail); !strings.Contains(r, "--older-than") {
		t.Errorf("failed task kept for %q", r)
	}

	o := f.opts()
	o.OlderThan = 24 * time.Hour
	p = f.scan(o)
	if got := paths(p); len(got) != 2 || got[0] != oldPass || got[1] != oldFail {
		t.Fatalf("--older-than 24h: candidates %v, want %s and %s", got, oldPass, oldFail)
	}
	if r := keptReason(p, newBlocked); !strings.Contains(r, "newer than --older-than") {
		t.Errorf("blocked task of a 2h-old run kept for %q", r)
	}
}

// TestCleanAbortedNotPassedSaysResumeCannotRedo: a not-passed task of an
// aborted (resumable) run is only taken with --older-than, and the reason
// says a resume cannot redo it.
func TestCleanAbortedNotPassedSaysResumeCannotRedo(t *testing.T) {
	f := newFix(t)
	f.run("r1", core.RunAborted, 72*time.Hour)
	d := f.task("r1", "1.a", core.StatusPending, false, nil)
	if p := f.scan(f.opts()); len(p.Candidates) != 0 {
		t.Fatalf("pending task of an aborted run is a candidate without --older-than: %v", paths(p))
	}
	o := f.opts()
	o.OlderThan = time.Hour
	p := f.scan(o)
	if len(p.Candidates) != 1 || p.Candidates[0].Path != d || !strings.Contains(p.Candidates[0].Reason, "--continue") {
		t.Fatalf("candidates = %+v", p.Candidates)
	}
}

// TestCleanMergedTask: a passed task of a run that is not terminal (and
// not live) goes once its branch is merged into master, and not before. A
// task whose tip is its base has no work and is not "merged". A not-passed
// task of a non-terminal run stays even when merged.
func TestCleanMergedTask(t *testing.T) {
	f := newFix(t)
	f.run("r1", core.RunRunning, 0)
	passed := f.task("r1", "1.a", core.StatusPassed, true, nil)
	pending := f.task("r1", "1.b", core.StatusPending, true, nil)
	empty := f.task("r1", "1.c", core.StatusPassed, false, nil)
	if p := f.scan(f.opts()); len(p.Candidates) != 0 {
		t.Fatalf("unmerged tasks of a running run are candidates: %v", paths(p))
	}
	git(t, f.project, "merge", "-q", "--no-edit", "gosplan/r1/1.a", "gosplan/r1/1.b")
	p := f.scan(f.opts())
	if got := paths(p); len(got) != 1 || got[0] != passed {
		t.Fatalf("after merge: candidates %v, want [%s]", got, passed)
	}
	if !strings.Contains(p.Candidates[0].Reason, "merged into") {
		t.Errorf("reason %q", p.Candidates[0].Reason)
	}
	if r := keptReason(p, pending); r == "" {
		t.Error("merged pending task of a running run not kept")
	}
	if r := keptReason(p, empty); r == "" {
		t.Error("task with no commits counted as merged")
	}

	// --into: a ref other than HEAD/main/master counts when named.
	f.run("r2", core.RunRunning, 0)
	other := f.task("r2", "1.d", core.StatusPassed, true, nil)
	git(t, f.project, "branch", "release", "gosplan/r2/1.d")
	o := f.opts()
	o.Run = "r2"
	if p := f.scan(o); len(p.Candidates) != 0 {
		t.Fatalf("merged into an unnamed ref counts: %v", paths(p))
	}
	o.Into = []string{"release"}
	if got := paths(f.scan(o)); len(got) != 1 || got[0] != other {
		t.Fatalf("--into release: %v", got)
	}
}

// TestCleanSkipsLiveRunLock: while a process holds the run lock, nothing of
// that run is a candidate, and Apply re-checks: a run that goes live after
// Scan is skipped.
func TestCleanSkipsLiveRunLock(t *testing.T) {
	f := newFix(t)
	f.run("r1", core.RunComplete, time.Hour)
	d := f.task("r1", "1.a", core.StatusPassed, true, nil)
	lock := filepath.Join(f.stateDir, "runs", "r1", "lock")
	writeFile(t, lock, "")

	held := func() func() {
		fh, err := os.Open(lock)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Flock(int(fh.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		return func() { fh.Close() }
	}
	release := held()
	p := f.scan(f.opts())
	if len(p.Candidates) != 0 || !strings.Contains(keptReason(p, d), "run is live: run lock held") {
		t.Fatalf("live run: candidates %v, kept %q", paths(p), keptReason(p, d))
	}
	release()

	p = f.scan(f.opts())
	if len(p.Candidates) != 1 {
		t.Fatalf("unlocked run: candidates %v", paths(p))
	}
	release = held()
	res := Apply(context.Background(), f.opts(), p)
	release()
	if len(res.Removed) != 0 || len(res.Skipped) != 1 || !exists(d) {
		t.Fatalf("Apply on a run that went live: %+v", res)
	}
}

// TestCleanSkipsLiveWorkerPID: a lease naming a living process makes the
// run live even without the lock (a crashed orchestrator's worker); a dead
// pid does not.
func TestCleanSkipsLiveWorkerPID(t *testing.T) {
	f := newFix(t)
	f.run("r1", core.RunRunning, 0)
	d := f.task("r1", "1.a", core.StatusPassed, true, nil)
	git(t, f.project, "merge", "-q", "--no-edit", "gosplan/r1/1.a")
	f.exec(`INSERT INTO attempts (id, run_id, task_id, n, session_id, model, started_at) VALUES (1, 'r1', '1.a', 1, 's', 'm', '2026-01-01T00:00:00Z')`)
	f.exec(`INSERT INTO leases (run_id, task_id, attempt_id, owner, pid, acquired_at, heartbeat_at) VALUES ('r1', '1.a', 1, 'o', ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, os.Getpid())
	p := f.scan(f.opts())
	if len(p.Candidates) != 0 || !strings.Contains(keptReason(p, d), "alive") {
		t.Fatalf("live worker: candidates %v, kept %q", paths(p), keptReason(p, d))
	}
	// A pid that has exited.
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE leases SET pid = ?`, cmd.Process.Pid)
	if p := f.scan(f.opts()); len(p.Candidates) != 1 {
		t.Fatalf("dead worker pid: candidates %v, kept %+v", paths(p), p.Kept)
	}
}

// TestCleanApplyKeepsBranchesAndRecords: deleting removes the worktree and
// its registration, and nothing else: the branch, every ref, the project
// checkout, gosplan.db and runs/<run>/ (verdicts, report, events) stay
// byte for byte.
func TestCleanApplyKeepsBranchesAndRecords(t *testing.T) {
	f := newFix(t)
	f.run("r1", core.RunComplete, time.Hour)
	d := f.task("r1", "1.a", core.StatusPassed, true, map[string]string{"target/debug/app": "bin", "Cargo.toml": "[package]\n"})
	for _, name := range []string{"events.jsonl", "report.json", "state.json", "verify/1.a.1.1/verdict.json"} {
		writeFile(t, filepath.Join(f.stateDir, "runs", "r1", name), name+"\n")
	}
	tip := git(t, f.project, "rev-parse", "gosplan/r1/1.a")
	before := f.fingerprint()
	p := f.scan(f.opts())
	res := Apply(context.Background(), f.opts(), p)
	if len(res.Removed) != 1 || len(res.Skipped) != 0 || res.Freed != p.Total {
		t.Fatalf("Apply = %+v", res)
	}
	if exists(d) || exists(filepath.Dir(d)) {
		t.Error("worktree (or its empty run dir) still there")
	}
	if strings.Contains(git(t, f.project, "worktree", "list", "--porcelain"), d) {
		t.Error("worktree still registered")
	}
	if got := git(t, f.project, "rev-parse", "gosplan/r1/1.a"); got != tip {
		t.Errorf("branch moved or deleted: %s", got)
	}
	if f.fingerprint() != before {
		t.Error("clean changed the state records, refs or the project checkout")
	}
}

// TestCleanRefusesNonTaskDirs: a dir under worktrees/ that is a symlink to
// the project, or holds a .git directory (a main checkout), is never a
// candidate, even for a passed task of an ended run.
func TestCleanRefusesNonTaskDirs(t *testing.T) {
	f := newFix(t)
	f.run("r1", core.RunComplete, time.Hour)
	f.exec(`INSERT INTO tasks (run_id, id, tier, prompt_path, status, deps_source) VALUES ('r1', 'link', 1, 'x', 'passed', 'tiers')`)
	f.exec(`INSERT INTO tasks (run_id, id, tier, prompt_path, status, deps_source) VALUES ('r1', 'repo', 1, 'x', 'passed', 'tiers')`)
	root := filepath.Join(f.stateDir, "worktrees", "r1")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.project, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	o := f.opts()
	o.OlderThan = time.Minute
	p := f.scan(o)
	if len(p.Candidates) != 0 {
		t.Fatalf("candidates %v", paths(p))
	}
	if r := keptReason(p, repo); !strings.Contains(r, ".git directory") {
		t.Errorf("repo dir kept for %q", r)
	}
	// The symlink is not a dir to Lstat, so it is not even looked at; the
	// direct guard refuses it too.
	if err := insideWorktrees(f.stateDir, filepath.Join(root, "link"), f.project); err == nil {
		t.Error("insideWorktrees accepted a symlink to the project")
	}
	if err := insideWorktrees(f.stateDir, f.project, f.project); err == nil {
		t.Error("insideWorktrees accepted the project checkout")
	}
	if !exists(filepath.Join(f.project, "README")) || !exists(repo) {
		t.Error("something was deleted")
	}
}

// TestCleanCachesOnly: only regenerable dirs of passed tasks; target/ only
// beside a Cargo.toml; a dir with a git-tracked file stays; the worktree
// and its source stay.
func TestCleanCachesOnly(t *testing.T) {
	f := newFix(t)
	f.run("r1", core.RunHalted, time.Hour)
	d := f.task("r1", "1.a", core.StatusPassed, true, map[string]string{
		"Cargo.toml":                      "[package]\n",
		"target/debug/app":                "bin",
		"web/node_modules/a/index.js":     "x",
		"web/node_modules/a/.git/HEAD":    "x", // nested .git inside a cache: still the cache
		"py/__pycache__/m.pyc":            "x",
		"docs/target/keep.md":             "no Cargo.toml beside me",
		"src/main.rs":                     "fn main() {}\n",
		"vendored/node_modules/README":    "tracked below",
		"vendored/node_modules/x/y.js":    "tracked below",
		"untracked-but-not-a-cache/a.txt": "x",
	})
	git(t, d, "add", "-f", "vendored/node_modules")
	git(t, d, "commit", "-q", "-m", "vendor")
	failed := f.task("r1", "2.a", core.StatusFailed, true, map[string]string{"node_modules/a.js": "x"})

	o := f.opts()
	o.CachesOnly = true
	o.OlderThan = time.Minute // never widens caches-only to not-passed tasks
	p := f.scan(o)
	want := []string{filepath.Join(d, "py/__pycache__"), filepath.Join(d, "target"), filepath.Join(d, "web/node_modules")}
	sort.Strings(want)
	if got := paths(p); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("caches:\n got %v\nwant %v", got, want)
	}
	if r := keptReason(p, failed); !strings.Contains(r, "only for passed") {
		t.Errorf("failed task kept for %q", r)
	}
	res := Apply(context.Background(), o, p)
	if len(res.Removed) != 3 {
		t.Fatalf("Apply = %+v", res)
	}
	for _, w := range want {
		if exists(w) {
			t.Errorf("%s not removed", w)
		}
	}
	for _, keep := range []string{"src/main.rs", "docs/target/keep.md", "vendored/node_modules/x/y.js", "work-1.a.txt", "untracked-but-not-a-cache/a.txt"} {
		if !exists(filepath.Join(d, keep)) {
			t.Errorf("%s removed", keep)
		}
	}
	if !exists(filepath.Join(failed, "node_modules/a.js")) {
		t.Error("failed task's cache removed")
	}
}

// TestSweepTask: the sweep run after a pass removes caches and refuses a
// dir outside <state>/worktrees.
func TestSweepTask(t *testing.T) {
	f := newFix(t)
	f.run("r1", core.RunRunning, 0)
	d := f.task("r1", "1.a", core.StatusPassed, true, map[string]string{"node_modules/a.js": strings.Repeat("x", 5000)})
	freed, err := SweepTask(context.Background(), f.stateDir, f.project, d)
	if err != nil || freed < 5000 || exists(filepath.Join(d, "node_modules")) || !exists(filepath.Join(d, "work-1.a.txt")) {
		t.Fatalf("SweepTask = %d, %v", freed, err)
	}
	writeFile(t, filepath.Join(f.project, "node_modules/b.js"), "x")
	if _, err := SweepTask(context.Background(), f.stateDir, f.project, f.project); err == nil || !exists(filepath.Join(f.project, "node_modules/b.js")) {
		t.Fatalf("SweepTask on the project checkout: %v", err)
	}
}

// TestCleanExports: leftover gosplan exports in the temp dir go once older
// than DefaultExportAge; a mutation-* dir only when it is gosplan's (has
// gremlins.yaml); young ones stay.
func TestCleanExports(t *testing.T) {
	f := newFix(t)
	tmp := t.TempDir()
	old := time.Now().Add(-7 * time.Hour)
	mk := func(name string, files ...string) string {
		p := filepath.Join(tmp, name)
		for _, x := range files {
			writeFile(t, filepath.Join(p, x), "x")
		}
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	exp := mk("gosplan-export-1", "a.txt")
	mut := mk("mutation-2", "gremlins.yaml")
	foreign := mk("mutation-3", "other.txt")
	young := mk("gosplan-export-4")
	for _, p := range []string{exp, mut, foreign} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if !exists(young) {
		t.Fatal("fixture")
	}
	o := f.opts()
	o.TempDir = tmp
	o.Now = time.Now
	got := paths(f.scan(o))
	if len(got) != 2 || got[0] != exp || got[1] != mut {
		t.Fatalf("exports: %v", got)
	}
}

func TestHumanBytes(t *testing.T) {
	if HumanBytes(3<<30) != "3.0 GB" || HumanBytes(5<<20) != "5 MB" {
		t.Error(HumanBytes(3<<30), HumanBytes(5<<20))
	}
}
