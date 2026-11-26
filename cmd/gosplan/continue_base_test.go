package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRunContinueWithBase: a run halts on 2.b. A human fix committed on top
// of the integration tip enters the continuation through --continue --base;
// run_started records the new base and the ended run; a --base that does
// not descend from the integration tip is refused before anything is
// imported.
func TestRunContinueWithBase(t *testing.T) {
	f := runNewFix(t, "e2e-spec")
	runScenario(t, f.scn, "2.b", map[string][]map[string]any{"*": {
		{"op": "result", "text": "GOSPLAN_BLOCKED: tests/pin.txt pins the old behaviour"},
	}})
	f.mustExit(f.run("--mutation", "off"), 1)
	first := f.report()
	if first.Status != "halted" {
		t.Fatalf("first run %s", first.Status)
	}
	tip := git(t, f.project, "rev-parse", "gosplan/"+first.Run+"/integration")

	// The human fix: a branch on the integration tip.
	git(t, f.project, "branch", "fix", tip)
	git(t, f.project, "checkout", "-q", "fix")
	write(t, f.project, "tests/pin.txt", "fixed by hand\n")
	git(t, f.project, "add", "-A")
	git(t, f.project, "commit", "-q", "-m", "human fix")
	fixSHA := git(t, f.project, "rev-parse", "fix")
	git(t, f.project, "checkout", "-q", "master")

	// A base off the ended run's work is refused.
	before := len(runIDs(t, f))
	res := f.run("--mutation", "off", "--continue", first.Run, "--base", "master")
	if res.code != exitError || !strings.Contains(res.stderr, "does not descend from run "+first.Run+"'s integration tip") {
		t.Fatalf("stray --base: exit %d\n%s", res.code, res.stderr)
	}
	if len(runIDs(t, f)) != before {
		t.Fatal("a refused --base imported a run")
	}

	runScenario(t, f.scn, "2.b", map[string][]map[string]any{"*": runCommitSteps("2.b", "ok\n")})
	res = f.run("--mutation", "off", "--continue", first.Run, "--base", "fix")
	f.mustExit(res, 0)
	if !strings.Contains(res.stderr, "(--base fix, descends from "+tip[:12]+")") {
		t.Errorf("stderr lacks the --base note:\n%s", res.stderr)
	}
	second := f.report()
	if second.Run == first.Run {
		t.Fatal("no new run")
	}
	rr, err := f.store().GetRun(t.Context(), second.Run)
	if err != nil {
		t.Fatal(err)
	}
	if rr.BaseSHA != fixSHA {
		t.Fatalf("continuation base %s, want the fix %s", rr.BaseSHA, fixSHA)
	}
	// The fix is in the continuation's integration branch.
	if out := git(t, f.project, "show", "gosplan/"+second.Run+"/integration:tests/pin.txt"); out != "fixed by hand" {
		t.Fatalf("integration lacks the human fix: %q", out)
	}
	// run_started records where the run came from.
	lf, err := os.Open(filepath.Join(f.state, "runs", second.Run, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	sc := bufio.NewScanner(lf)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	found := false
	for sc.Scan() {
		var ev struct {
			Type string `json:"type"`
			Data struct {
				BaseSHA   string `json:"base_sha"`
				OnRun     string `json:"on_run"`
				OnRunBase string `json:"on_run_base"`
			} `json:"data"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Type != "run_started" {
			continue
		}
		found = true
		if ev.Data.BaseSHA != fixSHA || ev.Data.OnRun != first.Run || ev.Data.OnRunBase != tip {
			t.Errorf("run_started = %+v; want base %s on_run %s on_run_base %s", ev.Data, fixSHA, first.Run, tip)
		}
	}
	if !found {
		t.Fatal("no run_started event")
	}
}

func runIDs(t *testing.T, f *runFix) []string {
	t.Helper()
	if _, err := os.Stat(filepath.Join(f.state, "gosplan.db")); err != nil {
		return nil
	}
	runs, err := f.store().ListRuns(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(runs))
	for _, r := range runs {
		ids = append(ids, r.ID)
	}
	return ids
}
