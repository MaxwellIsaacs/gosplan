package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/spec"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

// effortArgv is a worker argv with no effort: workerArgv's list.
func effortArgv() []string {
	return []string{"claude", "-p", "prompt", "--output-format", "stream-json", "--verbose",
		"--permission-mode", "bypassPermissions", "--session-id", "sid", "--model", "sonnet", "--max-turns", "200"}
}

// TestWithEffort: --effort lands right after --model <m> and before
// --max-turns; "" leaves the argv as it is; equal inputs give equal argv.
func TestWithEffort(t *testing.T) {
	got := withEffort(effortArgv(), "high")
	want := []string{"claude", "-p", "prompt", "--output-format", "stream-json", "--verbose",
		"--permission-mode", "bypassPermissions", "--session-id", "sid",
		"--model", "sonnet", "--effort", "high", "--max-turns", "200"}
	if !slices.Equal(got, want) {
		t.Fatalf("withEffort(high):\n got %q\nwant %q", got, want)
	}
	i := slices.Index(got, "--model")
	if j := slices.Index(got, "--effort"); j != i+2 || j+1 >= len(got) || got[j+1] != "high" || got[j+2] != "--max-turns" {
		t.Fatalf("--effort is not directly after --model <m> and before --max-turns: %q", got)
	}
	in := effortArgv()
	if got := withEffort(in, ""); !slices.Equal(got, effortArgv()) {
		t.Fatalf("withEffort(%q, \"\") = %q, want the argv unchanged", in, got)
	}
	// The input is not edited in place.
	if !slices.Equal(effortArgv(), in) || slices.Contains(in, "--effort") {
		t.Fatalf("withEffort changed its input: %q", in)
	}
	wantMax := append([]string(nil), want[:slices.Index(want, "--effort")]...)
	wantMax = append(wantMax, "--effort", "max", "--max-turns", "200")
	if a, b := withEffort(effortArgv(), "max"), withEffort(effortArgv(), "max"); !slices.Equal(a, b) || !slices.Equal(a, wantMax) {
		t.Fatalf("two calls on equal inputs differ or are not what the sidecar asked:\n%q\n%q\nwant %q", a, b, wantMax)
	}
	if got := withEffort([]string{"claude", "--model", "sonnet"}, "low"); !slices.Equal(got, []string{"claude", "--model", "sonnet", "--effort", "low"}) {
		t.Fatalf("a --model at the end: %q", got)
	}
}

// TestSidecarEffort: only the tasks that set effort are in the map, with
// their level.
func TestSidecarEffort(t *testing.T) {
	sp := budgetTestSpec(t, map[string]string{"1.a": "effort = \"high\"\n"})
	m := sidecarEffort(sp)
	if len(m) != 1 || m["1.a"] != "high" {
		t.Fatalf("sidecar effort: %v, want {1.a: high} (1.b sets none)", m)
	}
	if m := sidecarEffort(budgetTestSpec(t, nil)); len(m) != 0 {
		t.Fatalf("no task sets effort, got %v", m)
	}
	if m := sidecarEffort(nil); len(m) != 0 {
		t.Fatalf("nil spec, got %v", m)
	}
	if ids := effortTasks(sp); !slices.Equal(ids, []string{"1.a"}) {
		t.Fatalf("effortTasks = %q, want [1.a]", ids)
	}
	if ids := effortTasks(nil); len(ids) != 0 {
		t.Fatalf("effortTasks(nil) = %q", ids)
	}
}

// TestLaunchEffort: through buildConfig, a task whose sidecar sets effort
// is launched with --effort on the retry model too, a task without the key
// gets no --effort, and the preview and the launch (BuildLaunch runs twice
// per attempt) build the same argv.
func TestLaunchEffort(t *testing.T) {
	sp := budgetTestSpec(t, map[string]string{"1.a": "effort = \"high\"\nmax_turns = 7\n"})
	dir := t.TempDir()
	st, err := state.Open(filepath.Join(dir, "gosplan.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := buildConfig(Options{Claude: "claude", MaxTurns: 200, StateDir: dir}, sp, st, "run", dir, nil, nil, nil)
	launch := func(id, model string, attempt int) []string {
		req := cfg.BuildLaunch(state.TaskRow{ID: id}, core.AttemptRef{Run: "run", Task: id, Attempt: attempt}, "prompt", "sid", model, core.Prepared{Dir: dir})
		return req.Argv
	}
	for _, model := range []string{"sonnet", "opus"} {
		for attempt := 1; attempt <= 2; attempt++ {
			got, again := launch("1.a", model, attempt), launch("1.a", model, attempt)
			want := append([]string(nil), effortArgv()[:slices.Index(effortArgv(), "--max-turns")]...)
			want = append(want, "--effort", "high", "--max-turns", "7") // the sidecar's max_turns
			want[slices.Index(want, "--model")+1] = model
			if !slices.Equal(got, want) {
				t.Fatalf("1.a (%s, attempt %d):\n got %q\nwant %q", model, attempt, got, want)
			}
			if !slices.Equal(got, again) {
				t.Fatalf("preview and launch differ for 1.a (%s, attempt %d):\n%q\n%q", model, attempt, got, again)
			}
		}
	}
	for _, id := range []string{"1.b", "9.z"} {
		if got := launch(id, "sonnet", 1); !slices.Equal(got, effortArgv()) {
			t.Fatalf("task %s sets no effort, argv: %q", id, got)
		}
	}
}

// effortClaude writes a `claude` script that is Claude Code by its
// --version and whose --help lists flags.
func effortClaude(t *testing.T, flags ...string) string {
	t.Helper()
	dir := t.TempDir()
	help := "Usage: claude [options]\n"
	for _, f := range flags {
		help += "  " + f + "\n"
	}
	p := filepath.Join(dir, "claude")
	script := "#!/bin/sh\ncase \"$1\" in\n--version) echo '2.1.0 (Claude Code)'; exit 0 ;;\n--help) printf '" + strings.ReplaceAll(help, "\n", "\\n") +
		"\\n'; exit 0 ;;\nesac\nexit 0\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestPreflightEffort: a Claude Code whose --help does not list --effort is
// refused only when a task sets effort, naming the tasks in spec order; one
// that lists it, or no task setting it, is fine; a `claude` that is not
// Claude Code keeps its skip note and gets no problem.
func TestPreflightEffort(t *testing.T) {
	base := []string{"-p", "--output-format", "--verbose", "--permission-mode", "--session-id", "--model"}
	project := t.TempDir()
	gitInit(t, project, map[string]string{"nightrunner.toml": "[verify]\ntest = \"sh -c true\"\n"})
	old := effortClaude(t, base...)
	run := func(claude string, sp *spec.Spec) (problems, notes []string) {
		t.Helper()
		opt := Options{Claude: claude, Project: project, StateDir: t.TempDir(), MinFreeDisk: 1 << 40, spec: sp}
		p, n := Preflight(context.Background(), opt, "HEAD")
		for _, s := range p {
			if strings.Contains(s, "--effort") || strings.Contains(s, "flag check skipped") || strings.Contains(s, "too old") {
				problems = append(problems, s)
			}
		}
		for _, s := range n {
			if strings.HasPrefix(s, "claude") {
				notes = append(notes, s)
			}
		}
		return problems, notes
	}
	one := budgetTestSpec(t, map[string]string{"1.a": "effort = \"high\"\n"})
	two := budgetTestSpec(t, map[string]string{"1.a": "effort = \"high\"\n", "1.b": "effort = \"low\"\n"})
	none := budgetTestSpec(t, nil)

	problems, _ := run(old, one)
	want := "claude: " + old + " (2.1.0 (Claude Code)) does not list --effort, which 1.a set (sidecar effort)"
	if len(problems) != 1 || problems[0] != want {
		t.Fatalf("no --effort in --help, 1.a sets it: want exactly %q, got %q", want, problems)
	}
	problems, _ = run(old, two)
	want = "claude: " + old + " (2.1.0 (Claude Code)) does not list --effort, which 1.a, 1.b set (sidecar effort)"
	if len(problems) != 1 || problems[0] != want {
		t.Fatalf("no --effort in --help, 1.a and 1.b set it: want exactly %q, got %q", want, problems)
	}
	if problems, _ := run(effortClaude(t, append(slices.Clone(base), "--effort <level>")...), two); len(problems) != 0 {
		t.Fatalf("--help lists --effort: want no problem about it, got %q", problems)
	}
	problems, notes := run(old, none)
	if len(problems) != 0 {
		t.Fatalf("no task sets effort: want no problem, got %q", problems)
	}
	if len(notes) != 1 || notes[0] != "claude 2.1.0 (Claude Code) ("+old+")" {
		t.Fatalf("no task sets effort: want only the usual claude note, got %q", notes)
	}

	// Not Claude Code: the skip note, no problem, effort or not.
	nonCC := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(nonCC, []byte("#!/bin/sh\necho 'llm 1.0'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, sp := range []*spec.Spec{one, none} {
		problems, notes = run(nonCC, sp)
		skip := "claude: " + nonCC + " is not Claude Code by its --version; flag check skipped"
		if len(problems) != 0 || len(notes) != 1 || notes[0] != skip {
			t.Fatalf("a claude that is not Claude Code: want no problem and the note %q, got problems %q notes %q", skip, problems, notes)
		}
	}
}
