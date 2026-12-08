package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/MaxwellIsaacs/gosplan/internal/report"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// cmdStats implements `gosplan stats`: the baseline metrics of every run of
// a state dir and their total, from the SQLite state opened read-only.
func cmdStats(args []string) int {
	fs := flag.NewFlagSet("stats", flag.ContinueOnError)
	project := fs.String("project", "", "project directory (default: cwd); locates the default state dir")
	stateDir := fs.String("state-dir", "", "state directory (overrides --project)")
	asJSON := fs.Bool("json", false, "print the stats as one JSON object")
	if err := fs.Parse(args); err != nil {
		return exitError
	}
	dir := *stateDir
	if dir == "" {
		p := *project
		if p == "" {
			p = "."
		}
		d, err := state.DefaultDir(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "gosplan stats: %v\n", err)
			return exitError
		}
		dir = d
	}
	db := filepath.Join(dir, "gosplan.db")
	if _, err := os.Stat(db); err != nil {
		fmt.Fprintf(os.Stderr, "gosplan stats: no state database at %s (pass --state-dir or --project)\n", db)
		return exitError
	}
	s, err := state.OpenReadOnly(db)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gosplan stats: %v\n", err)
		return exitError
	}
	defer s.Close()
	st, err := report.BuildStats(context.Background(), s, dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gosplan stats: %v\n", err)
		return exitError
	}
	if *asJSON {
		b, err := json.MarshalIndent(st, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "gosplan stats: %v\n", err)
			return exitError
		}
		os.Stdout.Write(append(b, '\n'))
		return exitPass
	}
	fmt.Print(report.StatsText(st))
	return exitPass
}
