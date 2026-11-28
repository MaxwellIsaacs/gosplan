package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/MaxwellIsaacs/gosplan/internal/spec"
	"github.com/MaxwellIsaacs/gosplan/internal/speclint"
)

// cmdLintSpec: gosplan lint-spec --spec DIR [--project DIR [--base REF]].
// It prints one line per finding and exits 1 when there are any, 0 when the
// spec is clean, 2 on usage or load errors. `gosplan run` runs the same lint
// in its preflight.
func cmdLintSpec(args []string) int {
	fs := flag.NewFlagSet("lint-spec", flag.ContinueOnError)
	specDir := fs.String("spec", "", "spec directory (spec.md, prompts/)")
	project := fs.String("project", "", "project repo: also lint the protected test files at --base")
	base := fs.String("base", "HEAD", "base ref in --project")
	if err := fs.Parse(args); err != nil {
		return exitError
	}
	if *specDir == "" || fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: gosplan lint-spec --spec DIR [--project DIR [--base REF]]")
		return exitError
	}
	dir, err := filepath.Abs(*specDir)
	if err != nil {
		return lintFail(err)
	}
	sp, err := spec.Load(dir)
	if err != nil {
		return lintFail(err)
	}
	fds, err := speclint.Spec(sp)
	if err != nil {
		return lintFail(err)
	}
	if *project != "" {
		sha, err := gitx.Repo{Dir: *project}.ResolveCommit(*base)
		if err != nil {
			return lintFail(err)
		}
		bf, err := speclint.Base(*project, sha, sp)
		if err != nil {
			return lintFail(err)
		}
		fds = append(fds, bf...)
	}
	for _, f := range fds {
		fmt.Println(f.String())
	}
	if len(fds) > 0 {
		fmt.Fprintf(os.Stderr, "gosplan lint-spec: %d finding(s) in %s\n  %s\n", len(fds), dir, speclint.Fix)
		return 1
	}
	fmt.Fprintf(os.Stderr, "gosplan lint-spec: %s: clean (%d tasks)\n", dir, len(sp.Tasks))
	return 0
}

func lintFail(err error) int {
	fmt.Fprintf(os.Stderr, "gosplan lint-spec: %v\n", err)
	return exitError
}
