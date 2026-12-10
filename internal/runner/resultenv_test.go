package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// resultNext is a fake launcher that notes whether the result directory of
// the request existed, empty, when the process would have started.
type resultNext struct {
	sbflagNext
	atLaunch string // the request's GOSPLAN_RESULT_FILE, "" when it has none
	exists   bool   // its directory existed when the process would have started
	empty    bool   // ... and held nothing
}

func (n *resultNext) Launch(ctx context.Context, req core.LaunchRequest) (core.Handle, error) {
	n.calls++
	r := req
	n.got = &r
	n.atLaunch, n.exists, n.empty = "", false, false
	if v, ok := envValue(req.Env, resultFileEnv); ok {
		n.atLaunch = v
		entries, err := os.ReadDir(filepath.Dir(v))
		n.exists = err == nil
		n.empty = n.exists && len(entries) == 0
	}
	return sbflagHandle{}, nil
}

// resultMode is the permission bits of path.
func resultMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// resultEntries names the entries of dir.
func resultEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// TestResultFileEnvPath: the environment BuildLaunch returns holds one
// GOSPLAN_RESULT_FILE, <runDir>/results/<task>.<n>/result.json, absolute
// and outside the worktree; one inherited from the orchestrator's own
// environment is dropped, so the attempt's own path is the only one.
func TestResultFileEnvPath(t *testing.T) {
	t.Setenv("GOSPLAN_RESULT_FILE", "/inherited/by/a/worker/started/gosplan/result.json") // base := os.Environ()
	sp := budgetTestSpec(t, nil)
	stateDir := t.TempDir()
	st, err := state.Open(filepath.Join(stateDir, "gosplan.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	runDir := filepath.Join(stateDir, "runs", "run1")
	work := t.TempDir()
	cfg := buildConfig(Options{Claude: "claude", StateDir: stateDir}, sp, st, "run1", runDir, nil, nil, nil)
	envOf := func(task string, attempt int) []string {
		req := cfg.BuildLaunch(state.TaskRow{ID: task}, core.AttemptRef{Run: "run1", Task: task, Attempt: attempt}, "prompt", "sid", "sonnet", core.Prepared{Dir: work})
		if req.Dir != work {
			t.Fatalf("request dir %s, want the worktree %s", req.Dir, work)
		}
		return req.Env
	}
	for _, c := range []struct {
		task    string
		attempt int
	}{
		{"1.a", 1}, {"1.a", 2}, {"1.b", 3},
	} {
		env := envOf(c.task, c.attempt)
		want := filepath.Join(runDir, "results", c.task+"."+strconv.Itoa(c.attempt), "result.json")
		var got []string
		for _, kv := range env {
			if name, _, _ := strings.Cut(kv, "="); name == resultFileEnv {
				got = append(got, kv)
			}
		}
		if len(got) != 1 || got[0] != resultFileEnv+"="+want {
			t.Fatalf("%s attempt %d: GOSPLAN_RESULT_FILE entries %q, want exactly %q", c.task, c.attempt, got, resultFileEnv+"="+want)
		}
		if !filepath.IsAbs(want) {
			t.Fatalf("%s attempt %d: %q is not absolute", c.task, c.attempt, want)
		}
		if underPath(want, work) || underPath(work, want) {
			t.Fatalf("%s attempt %d: the result file %s is inside the worktree %s", c.task, c.attempt, want, work)
		}
		if !underPath(want, filepath.Join(runDir, "results")) {
			t.Fatalf("%s attempt %d: %s is not under <runDir>/results", c.task, c.attempt, want)
		}
		if slices.Contains(env, "GOSPLAN_RESULT_FILE=/inherited/by/a/worker/started/gosplan/result.json") {
			t.Fatalf("%s attempt %d: the inherited GOSPLAN_RESULT_FILE reached the worker: %q", c.task, c.attempt, env)
		}
		// Built again (the reconciler's preview and launch): the same.
		if again := envOf(c.task, c.attempt); !slices.Equal(again, env) {
			t.Fatalf("%s attempt %d: two BuildLaunch calls differ:\n%q\n%q", c.task, c.attempt, env, again)
		}
	}
	// The per-attempt values are the last four entries.
	env := envOf("1.a", 2)
	if !slices.Equal(env[len(env)-4:], []string{"GOSPLAN_RUN=run1", "GOSPLAN_TASK=1.a", "GOSPLAN_ATTEMPT=2",
		resultFileEnv + "=" + filepath.Join(runDir, "results", "1.a.2", "result.json")}) {
		t.Fatalf("the per-attempt values are not the last four: %q", env)
	}
	if !secretEnv(resultFileEnv) {
		t.Fatal("secretEnv does not list GOSPLAN_RESULT_FILE")
	}
	if got := filterEnv([]string{"HOME=/h", "GOSPLAN_RESULT_FILE=/stale", "GOSPLAN_OTHER=keep"}); !slices.Equal(got, []string{"HOME=/h", "GOSPLAN_OTHER=keep"}) {
		t.Fatalf("filterEnv kept the inherited GOSPLAN_RESULT_FILE: %q", got)
	}
	if got := workerEnv([]string{"GOSPLAN_RESULT_FILE=/stale"}, "r1", "1.a", 1); len(got) != 3 || slices.Contains(got, "GOSPLAN_RESULT_FILE=/stale") {
		t.Fatalf("workerEnv kept the inherited GOSPLAN_RESULT_FILE: %q", got)
	}
	if got := sandbox.WorkerEnv([]string{"GOSPLAN_RESULT_FILE=/stale"}, nil, []string{"HOME=/home/worker"}); slices.Contains(got, "GOSPLAN_RESULT_FILE=/stale") {
		t.Fatalf("a sandboxed worker's environment kept it from the orchestrator's: %q", got)
	}
}

// resultLaunch is attemptLauncher over next, with GOSPLAN_RESULT_FILE = path
// ("" = a request without the variable).
func resultLaunch(t *testing.T, next *resultNext, path string) error {
	t.Helper()
	env := []string{"PATH=/bin"}
	if path != "" {
		env = append(env, resultFileEnv+"="+path)
	}
	_, err := attemptLauncher{next: next}.Launch(context.Background(), core.LaunchRequest{
		Ref: core.AttemptRef{Run: "R1", Task: "1.a", Attempt: 1}, Argv: []string{"claude", "-p", "x"},
		Env: env, StreamPath: filepath.Join(t.TempDir(), "1.a.1.stream.jsonl")})
	return err
}

// TestResultDirCreated: attemptLauncher.Launch makes the directory of the
// attempt's result file empty and 0700 (parents 0700) before the process
// starts; a leftover is replaced by an empty one; attempts get their own;
// a request without the variable makes nothing; a directory that cannot
// be made fails the launch with that error and launches nothing.
func TestResultDirCreated(t *testing.T) {
	runDir := t.TempDir()
	result := func(attempt int) string { return resultFilePath(runDir, "1.a", attempt) }
	dir := filepath.Dir(result(1))

	next := &resultNext{}
	if err := resultLaunch(t, next, result(1)); err != nil {
		t.Fatalf("first launch: %v", err)
	}
	if next.calls != 1 || !next.exists || !next.empty || next.atLaunch != result(1) {
		t.Fatalf("at launch: launched %d, result directory exists %v, empty %v, path %q; want 1, true, true, %q", next.calls, next.exists, next.empty, next.atLaunch, result(1))
	}
	if got := resultEntries(t, dir); len(got) != 0 {
		t.Fatalf("the result directory holds %q at launch, want nothing", got)
	}
	for _, d := range []struct {
		path string
		want os.FileMode
	}{{dir, 0o700}, {filepath.Join(runDir, "results"), 0o700}} {
		if got := resultMode(t, d.path); got != d.want {
			t.Errorf("%s has mode %o, want %o", d.path, got, d.want)
		}
	}

	// A leftover: an orchestrator that died after making the directory,
	// with what a worker may have left (a file, a link, a read-only
	// directory).
	leftover := filepath.Join(dir, "result.json")
	if err := os.WriteFile(leftover, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("host"), 0o600); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(dir, "nested", "deeper")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "nested"), 0o500); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := resultLaunch(t, next, result(1)); err != nil {
		t.Fatalf("launch over a leftover: %v", err)
	}
	if next.calls != 2 || !next.exists || !next.empty {
		t.Fatalf("at the second launch: launched %d, exists %v, empty %v; want 2, true, true", next.calls, next.exists, next.empty)
	}
	if got := resultEntries(t, dir); len(got) != 0 {
		t.Fatalf("the leftover is still there: %q", got)
	}
	if got := resultMode(t, dir); got != 0o700 {
		t.Fatalf("the replaced directory has mode %o, want 700", got)
	}
	// The removal did not follow the link out of the leftover.
	if b, err := os.ReadFile(target); err != nil || string(b) != "host" {
		t.Fatalf("the link's host target was changed: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(runDir, "results", "1.a.1", "result.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a result file survived the relaunch: %v", err)
	}

	// Attempts get their own directory; the first one is left as it is.
	if err := resultLaunch(t, next, result(2)); err != nil {
		t.Fatalf("attempt 2: %v", err)
	}
	if result(2) == result(1) || filepath.Dir(result(2)) == dir {
		t.Fatalf("attempts 1 and 2 share a result path: %q", result(1))
	}
	if next.atLaunch != result(2) || !next.exists || !next.empty {
		t.Fatalf("attempt 2 at launch: path %q, exists %v, empty %v", next.atLaunch, next.exists, next.empty)
	}
	if got := resultMode(t, filepath.Dir(result(2))); got != 0o700 {
		t.Errorf("attempt 2's result directory has mode %o, want 700", got)
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		t.Errorf("attempt 1's result directory is gone after attempt 2: %v", err)
	}

	// Without the variable nothing is made.
	fresh := t.TempDir()
	if err := resultLaunch(t, next, ""); err != nil {
		t.Fatalf("a request without the variable: %v", err)
	}
	if next.atLaunch != "" {
		t.Fatalf("a request without the variable reached the launcher with %q", next.atLaunch)
	}
	if _, err := os.Lstat(filepath.Join(fresh, "results")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a request without the variable made a results directory: %v", err)
	}

	// What cannot be made fails the launch, and nothing is launched.
	calls := next.calls
	if err := resultLaunch(t, next, "relative/result.json"); err == nil || err.Error() != `result file path "relative/result.json" is not an absolute path` {
		t.Errorf("a relative path: want the absolute-path error, got %v", err)
	}
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := resultLaunch(t, next, filepath.Join(blocker, "results", "result.json"))
	if err == nil || !strings.HasPrefix(err.Error(), "result directory "+blocker+"/results: ") || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("a directory under a file: want the error of the directory that cannot be made, got %v", err)
	}
	if next.calls != calls {
		t.Errorf("a launch that could not make the result directory launched a worker (%d more calls)", next.calls-calls)
	}
}

// bindSources returns the source paths of every --bind and --ro-bind of argv
// that lie under root.
func bindSources(argv []string, root string) []string {
	var out []string
	for i := 0; i+2 < len(argv); i++ {
		if (argv[i] == "--bind" || argv[i] == "--ro-bind") && underPath(argv[i+1], root) && !slices.Contains(out, argv[i+1]) {
			out = append(out, argv[i+1])
		}
	}
	return out
}

// TestResultDirMountSandboxed: the sandbox launcher's profile has the
// read-write mount of exactly the attempt's result directory, at its host
// path, passes the variable to the worker, and adds no other path under
// the state dir: not the database, not another attempt's directory.
func TestResultDirMountSandboxed(t *testing.T) {
	opt, sb := sbflagSetup(t, false)
	runDir := filepath.Join(opt.StateDir, "runs", "R1")
	ws := t.TempDir()
	next := &resultNext{}
	l := newSandboxLauncher(opt, sb, "R1", runDir, attemptLauncher{next: next}, nil)
	l.cred = func(context.Context) (sandbox.Credential, error) { return sandbox.Credential{}, nil }
	var p sandbox.Profile
	l.argv = func(got sandbox.Profile, inner []string) ([]string, error) {
		p = got
		return sandbox.Argv(got, inner)
	}
	// An inherited value: the set entries win in WorkerEnv.
	l.environ = func() []string { return []string{"PATH=/usr/bin", "GOSPLAN_RESULT_FILE=/inherited/result.json"} }

	for _, attempt := range []int{1, 2} {
		result := resultFilePath(runDir, "1.a", attempt)
		dir := filepath.Dir(result)
		h, err := l.Launch(context.Background(), core.LaunchRequest{
			Ref: core.AttemptRef{Run: "R1", Task: "1.a", Attempt: attempt}, Argv: []string{"claude", "-p", "prompt"}, Dir: ws,
			Env:        []string{"PATH=/x", "GOSPLAN_RUN=R1", "GOSPLAN_TASK=1.a", "GOSPLAN_ATTEMPT=" + strconv.Itoa(attempt), resultFileEnv + "=" + result},
			StreamPath: filepath.Join(t.TempDir(), "stream.jsonl"),
		})
		if err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		// The mount: exactly this attempt's result directory, read-write at
		// its host path, the last of the profile's mounts.
		mounts := slices.Clone(p.Mounts)
		if len(mounts) == 0 || mounts[len(mounts)-1] != (sandbox.Mount{Src: dir, Dst: dir, RW: true}) {
			t.Errorf("attempt %d: mounts %+v do not end with the read-write bind of %s at its host path", attempt, mounts, dir)
		}
		for _, m := range append(append([]sandbox.Mount(nil), p.System...), mounts...) {
			if (underPath(m.Src, opt.StateDir) || underPath(m.Dst, opt.StateDir)) && m.Src != dir && m.Dst != dir {
				t.Errorf("attempt %d: a mount of the state dir other than the result directory: %+v", attempt, m)
			}
		}
		if p.Workdir != ws || p.WorkdirRO {
			t.Errorf("attempt %d: the result mount changed the workspace: workdir %s, read-only %v", attempt, p.Workdir, p.WorkdirRO)
		}
		// In the argv the result directory is the only bind of the run
		// directory beside the attempt's home.
		if want := []string{filepath.Join(runDir, "home", "1.a", strconv.Itoa(attempt)), dir}; !slices.Equal(bindSources(next.got.Argv, runDir), want) {
			t.Errorf("attempt %d: binds under the run directory are %q, want %q", attempt, bindSources(next.got.Argv, runDir), want)
		}
		for _, path := range []string{filepath.Join(opt.StateDir, "gosplan.db"), filepath.Join(opt.StateDir, "runs", "R2"), filepath.Dir(resultFilePath(runDir, "1.a", 3-attempt))} {
			if slices.Contains(next.got.Argv, path) {
				t.Errorf("attempt %d: %s is in the argv: %q", attempt, path, next.got.Argv)
			}
		}
		// The variable reaches the worker with this attempt's path, once.
		var got []string
		for _, kv := range next.got.Env {
			if name, _, _ := strings.Cut(kv, "="); name == resultFileEnv {
				got = append(got, kv)
			}
		}
		if len(got) != 1 || got[0] != resultFileEnv+"="+result {
			t.Errorf("attempt %d: GOSPLAN_RESULT_FILE entries %q, want exactly %q", attempt, got, resultFileEnv+"="+result)
		}
		// The directory is there, empty, when the process starts, and stays
		// after the worker was waited for.
		if !next.exists || !next.empty {
			t.Errorf("attempt %d: at launch the result directory exists %v, empty %v", attempt, next.exists, next.empty)
		}
		h.Wait()
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
			t.Errorf("attempt %d: the result directory is gone after Wait: %v", attempt, err)
		}
	}
}
