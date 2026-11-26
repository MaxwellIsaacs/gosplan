package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/MaxwellIsaacs/gosplan/internal/runner"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// cmdClean implements `gosplan clean`: remove the task worktrees of ended
// runs, keeping branches, state and reports. Exit 0 when every selected run
// was cleaned (or listed, with --dry-run), 1 when some run was refused,
// 2 on a usage or state error.
func cmdClean(args []string) int {
	fs := flag.NewFlagSet("clean", flag.ContinueOnError)
	project := fs.String("project", "", "project directory (default: cwd); locates the default state dir")
	stateDir := fs.String("state-dir", "", "state directory (overrides --project)")
	runID := fs.String("run", "", "clean this run only (ended, or aborted)")
	ended := fs.Bool("ended", false, "clean every complete or halted run")
	dry := fs.Bool("dry-run", false, "list what would be removed; remove nothing")
	if err := fs.Parse(args); err != nil {
		return exitError
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(os.Stderr, "gosplan clean: "+format+"\n", a...)
		return exitError
	}
	if fs.NArg() > 0 {
		return fail("unexpected argument %q", fs.Arg(0))
	}
	dir := *stateDir
	if dir == "" {
		p := *project
		if p == "" {
			p = "."
		}
		d, err := state.DefaultDir(p)
		if err != nil {
			return fail("%v", err)
		}
		dir = d
	}
	if _, err := os.Stat(filepath.Join(dir, "gosplan.db")); err != nil {
		return fail("no state database in %s (pass --state-dir or --project)", dir)
	}
	res, err := runner.Clean(context.Background(), runner.CleanOptions{StateDir: dir, Run: *runID, Ended: *ended, DryRun: *dry})
	if err != nil {
		return fail("%v", err)
	}
	code := exitPass
	verb := "removed"
	if *dry {
		verb = "would remove"
	}
	for _, r := range res.Runs {
		switch {
		case r.Refused != "":
			fmt.Printf("run %s (%s): refused: %s\n", r.Run, r.Status, r.Refused)
			code = exitFail
		case len(r.Worktrees) == 0:
			fmt.Printf("run %s (%s): no worktrees\n", r.Run, r.Status)
		default:
			fmt.Printf("run %s (%s): %s %d worktree(s), %s\n", r.Run, r.Status, verb, len(r.Worktrees), gb(r.Bytes))
		}
		for _, w := range r.Warnings {
			fmt.Printf("  warning: %s\n", w)
		}
	}
	if len(res.Runs) == 0 {
		fmt.Println("gosplan clean: no run selected")
	}
	fmt.Printf("gosplan clean: %s %s across %d run(s); branches, state and reports kept\n", verb, gb(res.Bytes), len(res.Runs))
	return code
}

func gb(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return strings.TrimSpace(fmt.Sprintf("%d B", n))
}
