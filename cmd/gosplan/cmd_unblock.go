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
	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/MaxwellIsaacs/gosplan/internal/runner"
	"github.com/MaxwellIsaacs/gosplan/internal/spec"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
	"github.com/MaxwellIsaacs/gosplan/internal/verify"
)

// cmdUnblock implements `gosplan unblock`. On a running run (whether or not
// its orchestrator is alive) it delivers the answer of a blocked task to the
// run's inbox, which the reconciler applies on its next poll; it never
// writes the database. On an ended run it records the operator's answer
// to a blocked (or failed) task. The answer goes into the
// prompt of that task in the next `gosplan run --continue` of the run (or
// `--on-run ... --only`), on every attempt. Nothing else changes: the ended
// run's record stays as it ended.
func cmdUnblock(args []string) int {
	fs := flag.NewFlagSet("unblock", flag.ContinueOnError)
	project := fs.String("project", "", "project directory (default: cwd); locates the default state dir")
	stateDir := fs.String("state-dir", "", "state directory (overrides --project)")
	runID := fs.String("run", "", "the run the task blocked in, live or ended (default: newest run)")
	task := fs.String("task", "", "the blocked or failed task")
	answer := fs.String("answer", "", "the answer, as text")
	answerFile := fs.String("answer-file", "", "read the answer from this file (- for stdin)")
	force := fs.Bool("force", false, "record the answer even if it names paths the task's gates would reject (recorded as warnings)")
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
	live := rr.Status == core.RunRunning
	if !live && rr.Status != core.RunHalted && rr.Status != core.RunAborted {
		return fail("run %s is %s; answers are for a running, halted or aborted run (a halted or aborted one is picked up by `gosplan run --continue %s`)", run, rr.Status, run)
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
	if live && row.Status != core.StatusBlocked {
		return fail("task %s is %s in run %s; only a blocked task of a live run takes an answer", *task, row.Status, run)
	}
	if row.Status != core.StatusBlocked && row.Status != core.StatusFailed {
		return fail("task %s is %s in run %s; only a blocked or failed task takes an answer", *task, row.Status, run)
	}
	reason := row.BlockedReason
	if reason == "" {
		reason = row.LastFailure
	}
	// The answer must be possible under the task's gates: an answer that
	// tells the worker to edit a locked or protected test only blocks the
	// task again. The gates are read as the verifier reads them: the config
	// at the run base and the task's sidecar.
	problems, gerr := answerProblems(ctx, rr, *row, text)
	if gerr != nil {
		fmt.Fprintf(os.Stderr, "gosplan unblock: warning: could not check the answer against %s's gates: %v\n", *task, gerr)
	}
	var warnings []string
	if len(problems) > 0 {
		for _, p := range problems {
			warnings = append(warnings, p.String())
		}
		if !*force {
			fmt.Fprintf(os.Stderr, "gosplan unblock: the answer names paths task %s cannot change; it would block again:\n  %s\nfix the test in a human commit and `gosplan run --continue %s --base <fix>`, add the file to %s's supersedes_tests, or pass --force to record the answer anyway\n",
				*task, strings.Join(warnings, "\n  "), run, *task)
			return exitError
		}
		fmt.Fprintf(os.Stderr, "gosplan unblock: warning (--force): the answer names paths task %s cannot change:\n  %s\n", *task, strings.Join(warnings, "\n  "))
	}
	runDir := filepath.Join(dir, "runs", run)
	if live {
		// The run's reconciler owns the database: drop the answer in the
		// inbox and let it apply it (internal/reconcile/answers.go).
		id, err := runner.DeliverAnswer(runDir, runner.Answer{
			Task: *task, Run: run, BlockedReason: reason, Answer: text, Time: s.Now().UTC(), Warnings: warnings, Forced: len(warnings) > 0,
		})
		if err != nil {
			return fail("%v", err)
		}
		fmt.Printf("gosplan unblock: delivered to run %s for %s (%s)\n", run, *task, id)
		return exitPass
	}
	// An answer applied while the run was live (it carries an id) is not
	// an earlier answer for a continuation: it was consumed in this run.
	prev, had, err := runner.ReadAnswer(runDir, *task)
	had = had && prev.ID == ""
	if err != nil {
		return fail("%v", err)
	}
	if err := runner.WriteAnswer(runDir, runner.Answer{
		Task: *task, Run: run, BlockedReason: reason, Answer: text, Time: s.Now().UTC(), Warnings: warnings,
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

// answerProblems checks text against the gates task row had in rr: locked
// and protected globs from nightrunner.toml at the run base, the tree at
// that base, and the task's sidecar (scope, supersedes_tests,
// allow_new_protected) from the spec dir the run was imported from. An
// error means the check could not run, not that the answer is wrong.
func answerProblems(ctx context.Context, rr state.RunRow, row state.TaskRow, text string) ([]AnswerProblem, error) {
	repo := gitx.Repo{Dir: rr.Project}
	cfg, err := verify.LoadConfig(repo, rr.BaseSHA)
	if err != nil {
		return nil, err
	}
	files, err := repo.ListFiles(rr.BaseSHA)
	if err != nil {
		return nil, err
	}
	g := AnswerGates{Files: map[string]bool{}, Locked: cfg.LockedPaths(), Protected: cfg.Protected(),
		Scope: row.Scope, AllowNewProtected: row.AllowNewProtected}
	for _, f := range files {
		g.Files[f] = true
	}
	// supersedes_tests lives only in the sidecar; the spec may have changed
	// since the run, which is what a continuation reads too.
	if sp, err := spec.Load(rr.SpecDir); err == nil {
		for _, t := range sp.Tasks {
			if t.ID == row.ID {
				g.SupersedesTests = t.SupersedesTests
			}
		}
	} else {
		fmt.Fprintf(os.Stderr, "gosplan unblock: warning: spec %s: %v (supersedes_tests not considered)\n", rr.SpecDir, err)
	}
	_ = ctx
	return CheckAnswer(text, g), nil
}
