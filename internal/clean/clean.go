// Package clean is gosplan's disk hygiene: it finds task worktrees, build
// caches inside them and leftover verify/mutation exports that can go, and
// deletes them when asked.
//
// Safety rules, enforced here and tested in clean_test.go:
//
//   - A live run is never touched: its run lock (<state>/runs/<run>/lock)
//     is held, or a lease names a process that is still alive. The lock is
//     taken by clean itself while it deletes from a run, so a `gosplan run`
//     cannot start on that run halfway through.
//   - A task that neither passed nor is merged keeps its worktree, unless
//     its run is terminal (complete, aborted, halted) and --older-than was
//     given and the run finished longer ago than that.
//   - Nothing outside <state>/worktrees/<run>/<task>/ (and stale exports in
//     the temp dir) is deleted: never the project checkout, never a git
//     branch or ref, never gosplan.db, runs/<run>/ (verdicts, reports,
//     events, attempts) or budget files.
package clean

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
	"github.com/MaxwellIsaacs/gosplan/internal/wt"
)

// Kinds of candidate.
const (
	KindWorktree = "worktree" // a whole task worktree (git worktree remove; the branch is kept)
	KindCache    = "cache"    // a regenerable build dir inside a task worktree
	KindExport   = "export"   // a leftover verify export or mutation tree in the temp dir
)

// DefaultExportAge is how old a temp-dir export must be before clean treats
// it as left over by a crashed verify or mutation run (they normally remove
// their own within the verify timeout).
const DefaultExportAge = 6 * time.Hour

// Options say what to look for.
type Options struct {
	StateDir string
	// Project is the fallback project checkout; each run's recorded project
	// is used for git when it exists.
	Project string
	// Run limits the search to one run ("" = every run).
	Run string
	// OlderThan, when > 0, limits terminal-run candidates to runs that
	// finished longer ago, and lets their not-passed tasks go too.
	OlderThan time.Duration
	// CachesOnly: only regenerable build dirs of passed tasks.
	CachesOnly bool
	// Into are extra refs a task branch counts as merged into. The
	// project's HEAD, main and master always count.
	Into []string
	// SelfRun is the run of the calling `gosplan run` (whose lock this
	// process already holds); it is not treated as live. "" = none.
	SelfRun string
	// TempDir holds verify/mutation exports ("" = os.TempDir(); "-" = skip).
	TempDir string
	Now     func() time.Time
}

// Candidate is one thing clean would delete.
type Candidate struct {
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	Reason string `json:"reason"`
	Run    string `json:"run,omitempty"`
	Task   string `json:"task,omitempty"`
	// project is the repo the worktree belongs to (for git worktree remove).
	project string
}

// Kept is a worktree clean looked at and left, with why.
type Kept struct {
	Path   string `json:"path"`
	Run    string `json:"run,omitempty"`
	Task   string `json:"task,omitempty"`
	Reason string `json:"reason"`
}

// Plan is the result of a dry run.
type Plan struct {
	Candidates []Candidate `json:"candidates"`
	Kept       []Kept      `json:"kept"`
	Total      int64       `json:"total_bytes"`
}

// cacheDirs are regenerable build/dependency dirs, by base name. A dir is
// only taken when git tracks no file inside it; target/ needs a sibling
// Cargo.toml (so an unrelated "target" dir stays).
var cacheDirs = map[string]bool{
	"node_modules": true, "target": true,
	".next": true, ".nuxt": true, ".svelte-kit": true, ".turbo": true, ".parcel-cache": true, ".vite": true,
	"__pycache__": true, ".pytest_cache": true, ".mypy_cache": true, ".ruff_cache": true,
	".gradle": true, ".zig-cache": true, "zig-cache": true, "zig-out": true,
}

func (o Options) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// Scan builds the plan. It opens gosplan.db read-only and writes nothing.
func Scan(ctx context.Context, opt Options) (Plan, error) {
	var p Plan
	stateDir, err := filepath.Abs(opt.StateDir)
	if err != nil {
		return p, err
	}
	opt.StateDir = stateDir
	db := filepath.Join(stateDir, "gosplan.db")
	if _, err := os.Stat(db); err != nil {
		return p, fmt.Errorf("no state database at %s", db)
	}
	s, err := state.OpenReadOnly(db)
	if err != nil {
		return p, err
	}
	defer s.Close()
	runs, err := s.ListRuns(ctx)
	if err != nil {
		return p, err
	}
	if opt.Run != "" {
		if !contains(runs, opt.Run) {
			return p, fmt.Errorf("no run %s in %s", opt.Run, db)
		}
		runs = []string{opt.Run}
	}
	for _, run := range runs {
		if err := scanRun(ctx, opt, s, run, &p); err != nil {
			return p, fmt.Errorf("run %s: %w", run, err)
		}
	}
	if !opt.CachesOnly && opt.Run == "" && opt.TempDir != "-" {
		scanExports(opt, &p)
	}
	for _, c := range p.Candidates {
		p.Total += c.Bytes
	}
	return p, nil
}

func scanRun(ctx context.Context, opt Options, s *state.Store, run string, p *Plan) error {
	rr, err := s.GetRun(ctx, run)
	if err != nil {
		return err
	}
	tasks, err := s.ListTasks(ctx, run)
	if err != nil {
		return err
	}
	runRoot := filepath.Join(opt.StateDir, "worktrees", run)
	var dirs []taskDir
	for _, t := range tasks {
		dir := filepath.Join(runRoot, t.ID)
		if fi, err := os.Lstat(dir); err == nil && fi.IsDir() {
			dirs = append(dirs, taskDir{t, dir})
		}
	}
	if len(dirs) == 0 {
		return nil
	}
	if why := liveness(ctx, opt, s, run); why != "" {
		for _, d := range dirs {
			p.Kept = append(p.Kept, Kept{Path: d.dir, Run: run, Task: d.t.ID, Reason: "run is live: " + why})
		}
		return nil
	}
	project := rr.Project
	if fi, err := os.Stat(project); err != nil || !fi.IsDir() {
		project = opt.Project
	}
	targets := mergeTargets(ctx, project, opt.Into)
	terminal := rr.Status == core.RunComplete || rr.Status == core.RunAborted || rr.Status == core.RunHalted
	age := time.Duration(0)
	if rr.FinishedAt != nil {
		age = opt.now().Sub(*rr.FinishedAt)
	}
	oldEnough := terminal && (opt.OlderThan <= 0 || (rr.FinishedAt != nil && age >= opt.OlderThan))

	for _, d := range dirs {
		t := d.t
		keep := func(why string) { p.Kept = append(p.Kept, Kept{Path: d.dir, Run: run, Task: t.ID, Reason: why}) }
		if err := insideWorktrees(opt.StateDir, d.dir, project); err != nil {
			keep(err.Error())
			continue
		}
		passed := t.Status == core.StatusPassed
		if opt.CachesOnly {
			if !passed {
				keep("task " + t.Status + " (caches are swept only for passed tasks)")
				continue
			}
			cs, err := FindCaches(ctx, project, d.dir)
			if err != nil {
				keep("caches: " + err.Error())
				continue
			}
			for _, c := range cs {
				c.Run, c.Task, c.Reason = run, t.ID, "task passed; regenerable "+filepath.Base(c.Path)+"/"
				p.Candidates = append(p.Candidates, c)
			}
			continue
		}
		if terminal && !oldEnough {
			keep(fmt.Sprintf("run %s %s, newer than --older-than %s", rr.Status, ago(age, rr.FinishedAt), opt.OlderThan))
			continue
		}
		var reason string
		into := mergedInto(ctx, project, t, targets)
		switch {
		case into != "" && (passed || terminal):
			reason = fmt.Sprintf("task %s, branch merged into %s", t.Status, into)
		case terminal && passed:
			reason = fmt.Sprintf("run %s %s, task passed", rr.Status, ago(age, rr.FinishedAt))
		case terminal && opt.OlderThan > 0:
			reason = fmt.Sprintf("run %s %s (--older-than %s), task %s", rr.Status, ago(age, rr.FinishedAt), opt.OlderThan, t.Status)
		case !terminal:
			keep("run " + rr.Status + " (not live, may be resumed); task " + t.Status + ", not merged")
			continue
		default:
			keep("task " + t.Status + ", not merged (pass --older-than DUR to include tasks of ended runs)")
			continue
		}
		if rr.Status == core.RunAborted && !passed {
			// wt.Prepare refuses a kept branch whose worktree is gone.
			reason += "; resuming run " + run + " can no longer redo it (--continue can)"
		}
		p.Candidates = append(p.Candidates, Candidate{
			Kind: KindWorktree, Path: d.dir, Bytes: DiskUsage(d.dir), Reason: reason, Run: run, Task: t.ID, project: project,
		})
	}
	return nil
}

type taskDir struct {
	t   state.TaskRow
	dir string
}

func ago(d time.Duration, finished *time.Time) string {
	if finished == nil {
		return "(no finish time)"
	}
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	case d >= time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	}
}

// liveness says why run is live, or "". A run is live while its run lock
// is held or a lease names a living process.
func liveness(ctx context.Context, opt Options, s *state.Store, run string) string {
	if run == opt.SelfRun {
		return ""
	}
	if lockHeld(filepath.Join(opt.StateDir, "runs", run, "lock")) {
		return "run lock held"
	}
	return leaseLive(ctx, s, run)
}

// leaseLive says which lease of run names a living process, or "".
func leaseLive(ctx context.Context, s *state.Store, run string) string {
	leases, err := s.Leases(ctx, run)
	if err != nil {
		return "leases unreadable: " + err.Error()
	}
	for _, l := range leases {
		if l.PID > 0 && pidAlive(l.PID) {
			return fmt.Sprintf("task %s worker pid %d alive", l.Task, l.PID)
		}
	}
	return ""
}

// lockHeld probes the run lock without creating it.
func lockHeld(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true // held (or unlockable: treat as live)
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// lockRun takes the run lock for the duration of a delete, if the lock file
// exists. ok is false when another process holds it.
func lockRun(path string) (unlock func(), ok bool) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return func() {}, true
	}
	if err != nil {
		return nil, false
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, false
	}
	return func() { f.Close() }, true
}

func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// mergeTargets resolves HEAD, main, master and extra refs in project to
// SHAs, labelled by name. Unresolvable refs are dropped.
func mergeTargets(ctx context.Context, project string, extra []string) map[string]string {
	out := map[string]string{}
	g := wt.Git{}
	for _, ref := range append([]string{"HEAD", "refs/heads/main", "refs/heads/master"}, extra...) {
		sha, err := g.ResolveCommit(ctx, project, ref)
		if err != nil {
			continue
		}
		out[strings.TrimPrefix(ref, "refs/heads/")] = sha
	}
	return out
}

// mergedInto returns the name of a target that contains the task's branch
// tip, or "". A tip equal to the task's base is not "merged": it has no
// work of its own.
func mergedInto(ctx context.Context, project string, t state.TaskRow, targets map[string]string) string {
	tip := t.HeadSHA
	if t.Branch != "" {
		if sha, err := (wt.Git{}).Head(ctx, project, t.Branch); err == nil {
			tip = sha
		}
	}
	if tip == "" || tip == t.BaseSHA {
		return ""
	}
	names := make([]string, 0, len(targets))
	for n := range targets {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		cmd := gitx.Repo{Dir: project}.Command("merge-base", "--is-ancestor", tip, targets[n])
		if cmd.Run() == nil {
			return n
		}
	}
	return ""
}

// insideWorktrees checks dir is <state>/worktrees/<run>/<task> after
// resolving symlinks, is a linked worktree (its .git is a file, not a
// dir), and neither is nor contains the project checkout.
func insideWorktrees(stateDir, dir, project string) error {
	root, err := filepath.EvalSymlinks(filepath.Join(stateDir, "worktrees"))
	if err != nil {
		return fmt.Errorf("worktrees root: %v", err)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("resolve: %v", err)
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || strings.HasPrefix(rel, "..") || strings.Count(rel, string(filepath.Separator)) != 1 {
		return fmt.Errorf("refusing: %s is not <state>/worktrees/<run>/<task>", dir)
	}
	if project != "" {
		if pr, err := filepath.EvalSymlinks(project); err == nil {
			if within(real, pr) || within(pr, real) {
				return fmt.Errorf("refusing: %s is the project checkout or contains it", dir)
			}
		}
	}
	if fi, err := os.Lstat(filepath.Join(real, ".git")); err == nil && fi.IsDir() {
		return fmt.Errorf("refusing: %s has a .git directory (a main checkout, not a task worktree)", dir)
	}
	return nil
}

// within reports whether p is base or below it.
func within(p, base string) bool {
	rel, err := filepath.Rel(base, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// FindCaches lists the regenerable build dirs inside a task worktree. A
// candidate dir holding a git-tracked file is not one.
func FindCaches(ctx context.Context, project, dir string) ([]Candidate, error) {
	var out []Candidate
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == dir {
				return err
			}
			return nil
		}
		if !d.IsDir() || path == dir {
			return nil
		}
		name := d.Name()
		if name == ".git" {
			return filepath.SkipDir
		}
		if !cacheDirs[name] {
			return nil
		}
		if name == "target" {
			if _, err := os.Stat(filepath.Join(filepath.Dir(path), "Cargo.toml")); err != nil {
				return nil
			}
		}
		if tracked(ctx, dir, path) {
			return filepath.SkipDir
		}
		out = append(out, Candidate{Kind: KindCache, Path: path, Bytes: DiskUsage(path), project: project})
		return filepath.SkipDir
	})
	return out, err
}

// tracked reports whether git tracks any file under path in worktree dir.
// An error counts as tracked, so the dir is kept.
func tracked(ctx context.Context, dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return true
	}
	cmd := gitx.Repo{Dir: dir}.Command("ls-files", "-z", "--", rel)
	out, err := cmd.Output()
	if err != nil {
		return true
	}
	return len(out) > 0
}

// scanExports finds verify exports (gosplan-export-*) and mutation trees
// (mutation-*) in the temp dir older than max(DefaultExportAge, OlderThan).
func scanExports(opt Options, p *Plan) {
	tmp := opt.TempDir
	if tmp == "" {
		tmp = os.TempDir()
	}
	minAge := DefaultExportAge
	if opt.OlderThan > minAge {
		minAge = opt.OlderThan
	}
	for _, pat := range []string{"gosplan-export-*", "gosplan-home-*", "mutation-*"} {
		ms, _ := filepath.Glob(filepath.Join(tmp, pat))
		for _, m := range ms {
			fi, err := os.Lstat(m)
			if err != nil || !fi.IsDir() {
				continue
			}
			if pat == "mutation-*" {
				// Only gosplan's: mutation.Run writes gremlins.yaml there.
				if _, err := os.Lstat(filepath.Join(m, "gremlins.yaml")); err != nil {
					continue
				}
			}
			st, ok := fi.Sys().(*syscall.Stat_t)
			if !ok || int(st.Uid) != os.Getuid() {
				continue
			}
			age := opt.now().Sub(fi.ModTime())
			if age < minAge {
				continue
			}
			p.Candidates = append(p.Candidates, Candidate{
				Kind: KindExport, Path: m, Bytes: DiskUsage(m),
				Reason: fmt.Sprintf("leftover %s, untouched for %s", strings.TrimSuffix(pat, "*"), age.Truncate(time.Minute)),
			})
		}
	}
}

// DiskUsage is the allocated size of path and everything under it (no
// symlinks followed).
func DiskUsage(path string) int64 {
	var n int64
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			n += st.Blocks * 512
		} else {
			n += fi.Size()
		}
		return nil
	})
	return n
}

// Result of Apply.
type Result struct {
	Removed []Candidate `json:"removed"`
	Skipped []Kept      `json:"skipped"` // candidates that went live or failed
	Freed   int64       `json:"freed_bytes"`
}

// Apply deletes the plan's candidates. Each run is re-checked for liveness
// and its lock held while its candidates are deleted.
func Apply(ctx context.Context, opt Options, p Plan) Result {
	var res Result
	stateDir, _ := filepath.Abs(opt.StateDir)
	byRun := map[string][]Candidate{}
	var order []string
	for _, c := range p.Candidates {
		if _, ok := byRun[c.Run]; !ok {
			order = append(order, c.Run)
		}
		byRun[c.Run] = append(byRun[c.Run], c)
	}
	var s *state.Store
	if st, err := state.OpenReadOnly(filepath.Join(stateDir, "gosplan.db")); err == nil {
		s = st
		defer s.Close()
	}
	for _, run := range order {
		cs := byRun[run]
		skipAll := func(why string) {
			for _, c := range cs {
				res.Skipped = append(res.Skipped, Kept{Path: c.Path, Run: run, Task: c.Task, Reason: why})
			}
		}
		unlock := func() {}
		if run != "" && run != opt.SelfRun {
			u, ok := lockRun(filepath.Join(stateDir, "runs", run, "lock"))
			if !ok {
				skipAll("run became live (lock held)")
				continue
			}
			unlock = u
			if s == nil {
				unlock()
				skipAll("state database unreadable")
				continue
			}
			// The lock is ours now; a worker of a crashed run may still be alive.
			if why := leaseLive(ctx, s, run); why != "" {
				unlock()
				skipAll("run became live: " + why)
				continue
			}
		}
		for _, c := range cs {
			if err := remove(ctx, stateDir, c); err != nil {
				res.Skipped = append(res.Skipped, Kept{Path: c.Path, Run: run, Task: c.Task, Reason: "delete failed: " + err.Error()})
				continue
			}
			res.Removed = append(res.Removed, c)
			res.Freed += c.Bytes
		}
		unlock()
		if run != "" {
			// An emptied <state>/worktrees/<run>/ goes too (rmdir only).
			_ = os.Remove(filepath.Join(stateDir, "worktrees", run))
		}
	}
	return res
}

func remove(ctx context.Context, stateDir string, c Candidate) error {
	switch c.Kind {
	case KindWorktree:
		if err := insideWorktrees(stateDir, c.Path, c.project); err != nil {
			return err
		}
		if err := (wt.Git{}).Remove(ctx, c.project, c.Path); err == nil {
			return nil
		}
		// Not (or no longer) a registered worktree: delete the dir, then prune.
		if err := removeAll(c.Path); err != nil {
			return err
		}
		_ = gitx.Repo{Dir: c.project}.Command("worktree", "prune").Run()
		return nil
	case KindCache:
		root, err := filepath.EvalSymlinks(filepath.Join(stateDir, "worktrees"))
		if err != nil {
			return err
		}
		real, err := filepath.EvalSymlinks(c.Path)
		if err != nil || !within(real, root) || real == root {
			return fmt.Errorf("refusing: %s is not inside <state>/worktrees", c.Path)
		}
		return removeAll(real)
	case KindExport:
		return removeAll(c.Path)
	}
	return fmt.Errorf("unknown kind %q", c.Kind)
}

// removeAll is os.RemoveAll that first makes read-only dirs writable (Go
// and Cargo leave some behind).
func removeAll(path string) error {
	if err := os.RemoveAll(path); err == nil {
		return nil
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(path)
}

// SweepTask removes the regenerable caches of one task worktree (used by
// [clean] sweep_caches_on_pass right after the task passes). It returns the
// bytes freed.
func SweepTask(ctx context.Context, stateDir, project, dir string) (int64, error) {
	stateDir, _ = filepath.Abs(stateDir)
	if err := insideWorktrees(stateDir, dir, project); err != nil {
		return 0, err
	}
	cs, err := FindCaches(ctx, project, dir)
	if err != nil {
		return 0, err
	}
	var freed int64
	var errs []error
	for _, c := range cs {
		if err := remove(ctx, stateDir, c); err != nil {
			errs = append(errs, err)
			continue
		}
		freed += c.Bytes
	}
	return freed, errors.Join(errs...)
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// HumanBytes formats n as "1.2 GB" / "340 MB" / "12 KB".
func HumanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
}
