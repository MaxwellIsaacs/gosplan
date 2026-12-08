package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/MaxwellIsaacs/gosplan/internal/runner"
	"github.com/MaxwellIsaacs/gosplan/internal/spec"
	"github.com/MaxwellIsaacs/gosplan/internal/speclint"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// cmdLintSpec: gosplan lint-spec --spec DIR [--project DIR [--base REF]]
// [--on-run RUN | --continue RUN] [--state-dir DIR].
// It prints one line per finding and exits 1 when there are any, 0 when the
// spec is clean, 2 on usage or load errors. `gosplan run` runs the same lint
// in its preflight. With --on-run it lints only what a --continue of that run
// would run: the tasks that passed there (a halted or still-running run
// alike; this is read-only) are skipped, since their prompts cannot change.
func cmdLintSpec(args []string) int {
	fs := flag.NewFlagSet("lint-spec", flag.ContinueOnError)
	specDir := fs.String("spec", "", "spec directory (spec.md, prompts/)")
	project := fs.String("project", "", "project repo: also lint the protected test files at --base")
	base := fs.String("base", "HEAD", "base ref in --project (default: the --on-run run's continuation base, else HEAD)")
	onRun := fs.String("on-run", "", "lint only the tasks that did not pass in this run (what --continue would run)")
	fs.StringVar(onRun, "continue", "", "alias of --on-run")
	stateDir := fs.String("state-dir", "", "state directory of --on-run's run (default: from --project)")
	if err := fs.Parse(args); err != nil {
		return exitError
	}
	if *specDir == "" || fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: gosplan lint-spec --spec DIR [--project DIR [--base REF]] [--on-run RUN [--state-dir DIR]]")
		return exitError
	}
	baseGiven := false
	fs.Visit(func(f *flag.Flag) { baseGiven = baseGiven || f.Name == "base" })
	dir, err := filepath.Abs(*specDir)
	if err != nil {
		return lintFail(err)
	}
	sp, err := spec.Load(dir)
	if err != nil {
		return lintFail(err)
	}
	baseSHA := ""
	if *onRun != "" {
		dir := *stateDir
		if dir == "" {
			p := *project
			if p == "" {
				p = "."
			}
			if dir, err = state.DefaultDir(p); err != nil {
				return lintFail(err)
			}
		}
		proj := ""
		if *project != "" {
			if proj, err = filepath.Abs(*project); err != nil {
				return lintFail(err)
			}
		}
		full := sp
		var skipped []string
		if sp, skipped, err = runner.ContinuationSpec(context.Background(), dir, proj, full, *onRun, nil); err != nil {
			return lintFail(err)
		}
		fmt.Fprintf(os.Stderr, "gosplan lint-spec: skipped %d passed task(s) of run %s: %s\n", len(skipped), *onRun, strings.Join(skipped, " "))
		if *project != "" && !baseGiven {
			var merged bool
			if baseSHA, merged, err = runner.ContinuationBase(context.Background(), dir, proj, *onRun); err != nil {
				fmt.Fprintf(os.Stderr, "gosplan lint-spec: base of run %s: %v: protected tests at %s\n", *onRun, err, *base)
				baseSHA = ""
			} else if !merged {
				fmt.Fprintf(os.Stderr, "gosplan lint-spec: %s\n", runner.UnmergedBaseNote(*onRun))
			}
		}
	}
	fds, err := speclint.Spec(sp)
	if err != nil {
		return lintFail(err)
	}
	var conflicts, advisory []speclint.ScopeFinding
	if *project != "" {
		sha := baseSHA
		if sha == "" {
			if sha, err = (gitx.Repo{Dir: *project}).ResolveCommit(*base); err != nil {
				return lintFail(err)
			}
		}
		bf, err := speclint.Base(*project, sha, sp)
		if err != nil {
			return lintFail(err)
		}
		fds = append(fds, bf...)
		if conflicts, err = runner.ScopeConflicts(*project, sha, sp); err != nil {
			return lintFail(err)
		}
		if advisory, err = runner.AdvisoryLint(*project, sha, sp); err != nil {
			fmt.Printf("lint: advisory lint skipped: %v\n", err)
		}
	}
	for _, f := range fds {
		fmt.Println(f.String())
	}
	for _, c := range conflicts {
		fmt.Println(c.String())
	}
	for _, a := range advisory {
		fmt.Printf("lint: %s\n", a)
	}
	if n := len(fds) + len(conflicts); n > 0 {
		fmt.Fprintf(os.Stderr, "gosplan lint-spec: %d finding(s) in %s\n", n, dir)
		if len(fds) > 0 {
			fmt.Fprintf(os.Stderr, "  %s\n", speclint.Fix)
		}
		return 1
	}
	fmt.Fprintf(os.Stderr, "gosplan lint-spec: %s: clean (%d tasks)\n", dir, len(sp.Tasks))
	return 0
}

func lintFail(err error) int {
	fmt.Fprintf(os.Stderr, "gosplan lint-spec: %v\n", err)
	return exitError
}
