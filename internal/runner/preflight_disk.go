package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/clean"
)

// freeDisk and cacheSeen are seams so tests need neither a full disk nor a
// real build.
var (
	freeDisk  = FreeDisk
	cacheSeen = largestCacheSeen
)

// diskSizingBudget bounds the walk that sizes build caches at preflight.
const diskSizingBudget = 5 * time.Second

// diskNeed is what a run must find free: every concurrent task worktree grows
// its own build cache, so the fixed floor alone says nothing. Never under the
// floor (an explicit --min-free-disk is a lower bound).
func diskNeed(floor int64, concurrent int, largest int64) int64 {
	if need := int64(concurrent) * largest; concurrent > 0 && need/int64(concurrent) == largest && need > floor {
		return need
	}
	return floor
}

// runConcurrency is the most tasks the run can have going at once:
// --max-parallel, capped by the spec's task count when it is loaded. (Not by
// the widest ready wave: a later-wave task starts while an earlier one runs.)
func runConcurrency(opt Options) int {
	n := opt.MaxParallel
	if opt.spec != nil {
		n = min(n, len(opt.spec.Tasks))
	}
	return max(n, 1)
}

// largestCacheSeen is the biggest single build-cache dir among this
// project's task worktrees (<state>/worktrees/<run>/<task>, all runs); only
// when none has one, the project's own tree, whose warm target/ overstates
// what one task builds. truncated means the time budget ran out.
func largestCacheSeen(stateDir, project string) (path string, bytes int64, inWorktree, truncated bool) {
	deadline := time.Now().Add(diskSizingBudget)
	roots, _ := filepath.Glob(filepath.Join(stateDir, "worktrees", "*", "*"))
	for _, pass := range []bool{true, false} {
		if !pass {
			if bytes > 0 {
				break
			}
			roots = []string{project}
		}
		for _, r := range roots {
			if fi, err := os.Lstat(r); err != nil || !fi.IsDir() {
				continue
			}
			p, n, cut := clean.LargestCache(r, deadline)
			if n > bytes {
				path, bytes = p, n
			}
			if cut {
				return path, bytes, pass && bytes > 0, true
			}
		}
	}
	return path, bytes, bytes > 0 && len(roots) > 0 && roots[0] != project, false
}

func sameDevice(a, b string) bool {
	var sa, sb syscall.Stat_t
	return syscall.Stat(a, &sa) == nil && syscall.Stat(b, &sb) == nil && sa.Dev == sb.Dev
}

// diskCheck is the preflight's disk section. The filesystem holding the
// worktrees (the state dir) must fit the whole run's build caches; the
// project's, when different, only the fixed floor.
func diskCheck(opt Options) (problems, notes []string) {
	floor := opt.MinFreeDisk
	conc := runConcurrency(opt)
	var cachePath string
	var largest int64
	var inWT, cut bool
	if opt.RunID == "" { // a resume's worktree caches are already off free space
		cachePath, largest, inWT, cut = cacheSeen(opt.StateDir, opt.Project)
	}
	need := diskNeed(floor, conc, largest)
	where := "in the project tree"
	if inWT {
		where = "in a task worktree"
	}
	grows := ""
	if !opt.cleanCfg.SweepCachesOnPass {
		grows = " Passed worktrees keep their caches until `gosplan clean`, so the need grows with tasks passed."
	}
	atLeast := ""
	if cut {
		atLeast = "at least "
	}
	var stateAt string
	for i, dir := range []string{opt.StateDir, opt.Project} {
		free, at, err := freeDisk(dir)
		if err != nil {
			problems = append(problems, fmt.Sprintf("disk: %s: %v", dir, err))
			continue
		}
		if i == 0 {
			stateAt = at
		} else if sameDevice(at, stateAt) {
			continue // already checked, with the scaled need
		}
		want := floor
		if i == 0 {
			want = need
		}
		switch {
		case want > floor && free < want:
			fix := "Free space (gosplan clean --yes --caches-only)"
			if fit := free / largest; fit >= 1 && int(fit) < conc {
				fix += fmt.Sprintf(", lower --max-parallel to %d", fit)
			}
			fix += ", set [clean] sweep_caches_on_pass = true, or (last resort) --skip-preflight, which skips every check"
			problems = append(problems, fmt.Sprintf("disk: %s free on %s, but this run needs about %s%s: %d concurrent tasks x %s%s (largest build cache seen %s: %s). %s%s",
				gib(free), at, atLeast, gib(want), conc, atLeast, gib(largest), where, cachePath, fix, grows))
		case free < floor:
			problems = append(problems, fmt.Sprintf("disk: %s free on %s, under --min-free-disk %s: the run would halt disk_low at once",
				gib(free), at, gib(floor)))
		case free/2 < floor: // under twice the floor, without overflow
			notes = append(notes, fmt.Sprintf("disk: WARNING %s free on %s, under twice --min-free-disk %s: the run may halt disk_low",
				gib(free), at, gib(floor)))
		case i == 0 && opt.RunID != "":
			notes = append(notes, fmt.Sprintf("disk: %s free on %s (resuming: its worktree caches are already counted, so only the fixed --min-free-disk %s applies)",
				gib(free), at, gib(floor)))
		case i == 0 && largest == 0:
			notes = append(notes, fmt.Sprintf("disk: %s free on %s (no build cache seen yet, so the floor is the fixed --min-free-disk %s)",
				gib(free), at, gib(floor)))
		case i == 0 && want > floor:
			notes = append(notes, fmt.Sprintf("disk: %s free on %s (needs about %s%s: %d tasks x %s%s largest build cache %s).%s",
				gib(free), at, atLeast, gib(want), conc, atLeast, gib(largest), where, grows))
		default:
			notes = append(notes, fmt.Sprintf("disk: %s free on %s", gib(free), at))
		}
	}
	return problems, notes
}
