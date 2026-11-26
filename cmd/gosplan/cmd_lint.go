package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/MaxwellIsaacs/gosplan/internal/lint"
	"github.com/MaxwellIsaacs/gosplan/internal/spec"
	"github.com/MaxwellIsaacs/gosplan/internal/wt"
)

// cmdLint implements `gosplan lint`: the stub-pinning lint `gosplan run`
// applies at preflight, on its own. Exit 0 no unwaived finding, 1 some
// finding no task's supersedes_tests covers, 2 could not lint.
func cmdLint(args []string) int {
	fs := flag.NewFlagSet("lint", flag.ContinueOnError)
	specDir := fs.String("spec", "", "spec directory")
	project := fs.String("project", "", "project git repo")
	base := fs.String("base", "HEAD", "base ref the run would start from; the files are read from this commit")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	if err := fs.Parse(args); err != nil {
		return exitError
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(os.Stderr, "gosplan lint: "+format+"\n", a...)
		return exitError
	}
	if fs.NArg() > 0 {
		return fail("unexpected argument %q", fs.Arg(0))
	}
	if *specDir == "" || *project == "" {
		return fail("--spec and --project are required")
	}
	sp, err := spec.Load(*specDir)
	if err != nil {
		return fail("%v", err)
	}
	for _, w := range sp.Warnings {
		fmt.Fprintf(os.Stderr, "gosplan lint: warning: %s\n", w)
	}
	ctx := context.Background()
	sha, err := (wt.Git{}).ResolveCommit(ctx, *project, *base)
	if err != nil {
		return fail("%v", err)
	}
	rep, err := lint.Run(ctx, *project, sha, sp)
	if err != nil {
		return fail("%v", err)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return fail("%v", err)
		}
	} else {
		fmt.Print(rep.Text())
	}
	if len(rep.Unwaived()) > 0 {
		return exitFail
	}
	return exitPass
}
