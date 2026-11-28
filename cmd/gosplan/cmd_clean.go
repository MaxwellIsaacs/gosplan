package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/clean"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// cmdClean implements `gosplan clean`: disk hygiene for the state dir. It
// is a dry run unless --yes: it prints every candidate (task worktree,
// build cache, leftover export), its size and why it can go, and the
// total. The safety rules are internal/clean's: live runs, not-passed
// tasks, the project checkout, branches and the run records stay.
func cmdClean(args []string) int {
	fs := flag.NewFlagSet("clean", flag.ContinueOnError)
	project := fs.String("project", "", "project directory (default: cwd); locates the default state dir")
	stateDir := fs.String("state-dir", "", "state directory (overrides --project)")
	runID := fs.String("run", "", "only this run")
	yes := fs.Bool("yes", false, "delete the candidates (default: dry run, delete nothing)")
	cachesOnly := fs.Bool("caches-only", false, "only regenerable build dirs (target/, node_modules/, ...) of passed tasks")
	olderThan := fs.String("older-than", "", "only ended runs that finished longer ago (e.g. 36h, 7d); also takes their not-passed tasks")
	asJSON := fs.Bool("json", false, "print the plan (and result) as JSON")
	var into multiFlag
	fs.Var(&into, "into", "extra ref a task branch counts as merged into (repeatable; HEAD, main and master always count)")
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
	var age time.Duration
	if *olderThan != "" {
		d, err := parseAge(*olderThan)
		if err != nil || d <= 0 {
			return fail("--older-than %q: want a positive duration such as 36h or 7d", *olderThan)
		}
		age = d
	}
	p := *project
	if p == "" {
		p = "."
	}
	dir := *stateDir
	if dir == "" {
		d, err := state.DefaultDir(p)
		if err != nil {
			return fail("%v", err)
		}
		dir = d
	}
	opt := clean.Options{StateDir: dir, Project: p, Run: *runID, OlderThan: age, CachesOnly: *cachesOnly, Into: into}
	ctx := context.Background()
	plan, err := clean.Scan(ctx, opt)
	if err != nil {
		return fail("%v", err)
	}
	var res *clean.Result
	if *yes {
		r := clean.Apply(ctx, opt, plan)
		res = &r
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(struct {
			Plan   clean.Plan    `json:"plan"`
			Result *clean.Result `json:"result,omitempty"`
		}{plan, res}); err != nil {
			return fail("encode: %v", err)
		}
	} else {
		printClean(plan, res)
	}
	if res != nil && len(res.Skipped) > 0 {
		return exitFail
	}
	return exitPass
}

func printClean(p clean.Plan, res *clean.Result) {
	if len(p.Candidates) == 0 {
		fmt.Println("nothing to clean")
	}
	for _, c := range p.Candidates {
		fmt.Printf("%9s  %-8s %s\n           %s\n", clean.HumanBytes(c.Bytes), c.Kind, c.Path, c.Reason)
	}
	if n := len(p.Kept); n > 0 {
		why := map[string]int{}
		for _, k := range p.Kept {
			r := k.Reason
			if i := strings.IndexAny(r, ";:("); i > 0 {
				r = strings.TrimSpace(r[:i])
			}
			why[r]++
		}
		parts := make([]string, 0, len(why))
		for r, c := range why {
			parts = append(parts, fmt.Sprintf("%d %s", c, r))
		}
		sort.Strings(parts)
		fmt.Printf("kept %d worktree(s): %s (--json lists them)\n", n, strings.Join(parts, ", "))
	}
	if res == nil {
		if len(p.Candidates) > 0 {
			fmt.Printf("total reclaimable: %s in %d item(s). Dry run: nothing deleted; pass --yes to delete.\n",
				clean.HumanBytes(p.Total), len(p.Candidates))
		}
		return
	}
	for _, s := range res.Skipped {
		fmt.Printf("skipped %s: %s\n", s.Path, s.Reason)
	}
	fmt.Printf("freed %s: deleted %d item(s), skipped %d\n", clean.HumanBytes(res.Freed), len(res.Removed), len(res.Skipped))
}

// parseAge is time.ParseDuration plus a "d" (24h) unit: 7d, 1d12h.
func parseAge(s string) (time.Duration, error) {
	if i := strings.Index(s, "d"); i > 0 {
		days, err := strconv.Atoi(s[:i])
		if err != nil {
			return 0, err
		}
		rest := time.Duration(0)
		if s[i+1:] != "" {
			if rest, err = time.ParseDuration(s[i+1:]); err != nil {
				return 0, err
			}
		}
		return time.Duration(days)*24*time.Hour + rest, nil
	}
	return time.ParseDuration(s)
}
