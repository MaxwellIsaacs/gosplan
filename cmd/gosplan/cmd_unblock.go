package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/runner"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// cmdUnblock implements `gosplan unblock`: it records the operator's answer
// to a blocked (or failed) task of an ended run. The answer goes into the
// prompt of that task in the next `gosplan run --continue` of the run (or
// `--on-run ... --only`), on every attempt. Nothing else changes: the ended
// run's record stays as it ended.
func cmdUnblock(args []string) int {
	fs := flag.NewFlagSet("unblock", flag.ContinueOnError)
	project := fs.String("project", "", "project directory (default: cwd); locates the default state dir")
	stateDir := fs.String("state-dir", "", "state directory (overrides --project)")
	runID := fs.String("run", "", "the ended run the task blocked in (default: newest run)")
	task := fs.String("task", "", "the blocked or failed task")
	answer := fs.String("answer", "", "the answer, as text")
	answerFile := fs.String("answer-file", "", "read the answer from this file (- for stdin)")
	if err := fs.Parse(args); err != nil {
		return exitError
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(os.Stderr, "gosplan unblock: "+format+"\n", a...)
		return exitError
	}
	if fs.NArg() > 0 {
		return fail("unexpected argument %q", fs.Arg(0))
	}
	if *task == "" {
		return fail("--task is required")
	}
	if (*answer == "") == (*answerFile == "") {
		return fail("give exactly one of --answer or --answer-file")
	}
	text := *answer
	if *answerFile != "" {
		var b []byte
		var err error
		if *answerFile == "-" {
			b, err = io.ReadAll(os.Stdin)
		} else {
			b, err = os.ReadFile(*answerFile)
		}
		if err != nil {
			return fail("%v", err)
		}
		text = string(b)
	}
	if strings.TrimSpace(text) == "" {
		return fail("the answer is empty")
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
	db := filepath.Join(dir, "gosplan.db")
	if _, err := os.Stat(db); err != nil {
		return fail("no state database at %s (pass --state-dir or --project)", db)
	}
	s, err := state.OpenReadOnly(db)
	if err != nil {
		return fail("%v", err)
	}
	defer s.Close()
	ctx := context.Background()
	run := *runID
	if run == "" {
		if run, err = s.LatestRun(ctx); err != nil || run == "" {
			return fail("no runs in %s", db)
		}
	}
	rr, err := s.GetRun(ctx, run)
	if err != nil {
		return fail("%v", err)
	}
	if rr.Status != core.RunHalted && rr.Status != core.RunAborted {
		return fail("run %s is %s; answers are for a halted or aborted run, which `gosplan run --continue %s` then picks up", run, rr.Status, run)
	}
	tasks, err := s.ListTasks(ctx, run)
	if err != nil {
		return fail("%v", err)
	}
	var row *state.TaskRow
	for i := range tasks {
		if tasks[i].ID == *task {
			row = &tasks[i]
		}
	}
	if row == nil {
		return fail("run %s has no task %s", run, *task)
	}
	if row.Status != core.StatusBlocked && row.Status != core.StatusFailed {
		return fail("task %s is %s in run %s; only a blocked or failed task takes an answer", *task, row.Status, run)
	}
	reason := row.BlockedReason
	if reason == "" {
		reason = row.LastFailure
	}
	runDir := filepath.Join(dir, "runs", run)
	_, had, err := runner.ReadAnswer(runDir, *task)
	if err != nil {
		return fail("%v", err)
	}
	if err := runner.WriteAnswer(runDir, runner.Answer{
		Task: *task, Run: run, BlockedReason: reason, Answer: text, Time: s.Now().UTC(),
	}); err != nil {
		return fail("%v", err)
	}
	verb := "recorded"
	if had {
		verb = "replaced the earlier answer"
	}
	fmt.Printf("gosplan unblock: %s for %s in run %s\n", verb, *task, run)
	fmt.Printf("next: gosplan run --spec %s --project %s --continue %s\n", rr.SpecDir, rr.Project, run)
	return exitPass
}
