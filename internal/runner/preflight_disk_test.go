package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/spec"
)

// worktreeWithTarget makes <state>/worktrees/r1/t1 holding a Rust target/ of
// about size bytes.
func worktreeWithTarget(t *testing.T, state string, size int) string {
	t.Helper()
	wt := filepath.Join(state, "worktrees", "r1", "t1")
	if err := os.MkdirAll(filepath.Join(wt, "target"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(wt, "Cargo.toml"), []byte("[package]\n"), 0o644)
	os.WriteFile(filepath.Join(wt, "target", "big"), make([]byte, size), 0o644)
	return wt
}

func fakeFree(t *testing.T, free int64) {
	t.Helper()
	old := freeDisk
	freeDisk = func(dir string) (int64, string, error) { return free, dir, nil }
	t.Cleanup(func() { freeDisk = old })
}

func TestDiskNeed(t *testing.T) {
	if got := diskNeed(3<<30, 3, 8<<30); got != 24<<30 {
		t.Errorf("3 x 8G = %d", got)
	}
	if got := diskNeed(30<<30, 3, 8<<30); got != 30<<30 {
		t.Errorf("explicit larger floor should win, got %d", got)
	}
	if got := diskNeed(3<<30, 3, 0); got != 3<<30 {
		t.Errorf("nothing seen should be the floor, got %d", got)
	}
}

func TestDiskCheckScaledRefusal(t *testing.T) {
	state, project := t.TempDir(), t.TempDir()
	worktreeWithTarget(t, state, 4<<20)
	fakeFree(t, 9<<20+1<<19) // 9.5 MiB free: 2 x 4 MiB fit, 3 do not
	opt := Options{StateDir: state, Project: project, MinFreeDisk: 1 << 20, MaxParallel: 3}
	problems, _ := diskCheck(opt)
	all := strings.Join(problems, "\n")
	for _, want := range []string{"3 concurrent tasks x", "largest build cache seen in a task worktree: " + filepath.Join(state, "worktrees", "r1", "t1", "target"),
		"gosplan clean --yes --caches-only", "lower --max-parallel to 2", "sweep_caches_on_pass = true", "--skip-preflight, which skips every check", "grow"} {
		if !strings.Contains(all, want) {
			t.Errorf("problems lack %q:\n%s", want, all)
		}
	}
}

func TestDiskCheckNoFitOmitsParallelClause(t *testing.T) {
	state, project := t.TempDir(), t.TempDir()
	worktreeWithTarget(t, state, 4<<20)
	fakeFree(t, 2<<20)
	problems, _ := diskCheck(Options{StateDir: state, Project: project, MinFreeDisk: 1 << 20, MaxParallel: 3})
	if all := strings.Join(problems, "\n"); !strings.Contains(all, "needs about") || strings.Contains(all, "lower --max-parallel") {
		t.Errorf("want refusal without parallel clause:\n%s", all)
	}
}

func TestDiskCheckFits(t *testing.T) {
	state, project := t.TempDir(), t.TempDir()
	worktreeWithTarget(t, state, 4<<20)
	fakeFree(t, 1<<30)
	problems, notes := diskCheck(Options{StateDir: state, Project: project, MinFreeDisk: 1 << 20, MaxParallel: 3})
	if len(problems) != 0 || !strings.Contains(strings.Join(notes, "\n"), "needs about") {
		t.Errorf("problems=%v notes=%v", problems, notes)
	}
}

func TestDiskCheckNothingSeenUsesFloor(t *testing.T) {
	fakeFree(t, 1<<30)
	problems, notes := diskCheck(Options{StateDir: t.TempDir(), Project: t.TempDir(), MinFreeDisk: 1 << 20, MaxParallel: 3})
	if len(problems) != 0 || !strings.Contains(strings.Join(notes, "\n"), "no build cache seen yet") {
		t.Errorf("problems=%v notes=%v", problems, notes)
	}
	fakeFree(t, 1<<19)
	problems, _ = diskCheck(Options{StateDir: t.TempDir(), Project: t.TempDir(), MinFreeDisk: 1 << 20, MaxParallel: 3})
	if !strings.Contains(strings.Join(problems, "\n"), "under --min-free-disk") {
		t.Errorf("fixed-floor refusal lost: %v", problems)
	}
}

func TestDiskCheckExplicitFloorWins(t *testing.T) {
	state, project := t.TempDir(), t.TempDir()
	worktreeWithTarget(t, state, 1<<20)
	fakeFree(t, 20<<20)
	// scaled need is about 3 MiB, the explicit floor 50 MiB: the floor decides.
	problems, _ := diskCheck(Options{StateDir: state, Project: project, MinFreeDisk: 50 << 20, MaxParallel: 3})
	if all := strings.Join(problems, "\n"); !strings.Contains(all, "under --min-free-disk") || strings.Contains(all, "concurrent tasks") {
		t.Errorf("want fixed-floor refusal:\n%s", all)
	}
}

func TestDiskCheckResumeUsesFloor(t *testing.T) {
	state := t.TempDir()
	worktreeWithTarget(t, state, 4<<20)
	fakeFree(t, 5<<20)
	problems, notes := diskCheck(Options{StateDir: state, Project: t.TempDir(), MinFreeDisk: 1 << 20, MaxParallel: 3, RunID: "r1"})
	if len(problems) != 0 || !strings.Contains(strings.Join(notes, "\n"), "resuming") {
		t.Errorf("problems=%v notes=%v", problems, notes)
	}
}

func TestDiskCheckProjectTreeOnlyAsFallback(t *testing.T) {
	state, project := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(project, "node_modules"), 0o755)
	os.WriteFile(filepath.Join(project, "node_modules", "big"), make([]byte, 4<<20), 0o644)
	fakeFree(t, 1<<20+1<<19)
	opt := Options{StateDir: state, Project: project, MinFreeDisk: 1 << 20, MaxParallel: 3}
	if all := strings.Join(func() []string { p, _ := diskCheck(opt); return p }(), "\n"); !strings.Contains(all, "seen in the project tree: ") {
		t.Errorf("want project-tree fallback:\n%s", all)
	}
	// a worktree cache, however small, takes precedence over the project's.
	wt := filepath.Join(state, "worktrees", "r1", "t1")
	os.MkdirAll(filepath.Join(wt, "node_modules"), 0o755)
	os.WriteFile(filepath.Join(wt, "node_modules", "small"), make([]byte, 1<<10), 0o644)
	_, n, inWT, _ := largestCacheSeen(state, project)
	if !inWT || n >= 4<<20 {
		t.Errorf("worktree should win: inWT=%v n=%d", inWT, n)
	}
}

func TestRunConcurrencyCapsAtTaskCount(t *testing.T) {
	if got := runConcurrency(Options{MaxParallel: 3}); got != 3 {
		t.Errorf("no spec: %d", got)
	}
	sp := &spec.Spec{Tasks: []spec.Task{{ID: "a"}, {ID: "b"}}}
	if got := runConcurrency(Options{MaxParallel: 3, spec: sp}); got != 2 {
		t.Errorf("2 tasks: %d", got)
	}
}

func TestDiskCheckSweepOnPassOmitsGrowthNote(t *testing.T) {
	state := t.TempDir()
	worktreeWithTarget(t, state, 4<<20)
	fakeFree(t, 2<<20)
	opt := Options{StateDir: state, Project: t.TempDir(), MinFreeDisk: 1 << 20, MaxParallel: 3}
	opt.cleanCfg.SweepCachesOnPass = true
	problems, _ := diskCheck(opt)
	if all := strings.Join(problems, "\n"); strings.Contains(all, "grow") || !strings.Contains(all, "needs about") {
		t.Errorf("%s", all)
	}
}
