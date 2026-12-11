package notify

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/events"
)

// script writes an executable sh script named name in a directory whose
// name holds a space and a quote, and returns its path: one argv element.
func script(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "notify tools' bin", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// recorder is a notify command that writes what it was given, in order:
// <rec>/<n>/argc, a1, a2, stdin and env.
func recorder(rec string) string {
	return "d='" + rec + "'\nn=1\nwhile [ -e \"$d/$n\" ]; do n=$((n+1)); done\nmkdir \"$d/$n\"\n" +
		"printf '%s' \"$#\" > \"$d/$n/argc\"\n" +
		"printf '%s' \"$1\" > \"$d/$n/a1\"\nprintf '%s' \"$2\" > \"$d/$n/a2\"\n" +
		"cat > \"$d/$n/stdin\"\nprintf '%s' \"$NOTIFY_TEST_ENV\" > \"$d/$n/env\"\n"
}

// deliveries returns the record directories of rec, in the order the
// command was started.
func deliveries(t *testing.T, rec string) []string {
	t.Helper()
	ents, err := os.ReadDir(rec)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(ents, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	var out []string
	for _, e := range ents {
		out = append(out, filepath.Join(rec, e.Name()))
	}
	return out
}

// threeNoted appends three events that are told: 1.a and 1.b blocked, the
// run halted.
func (f *fx) threeNoted() {
	f.state("1.a", events.TaskStateData{From: "running", To: "blocked", Reason: "GOSPLAN_BLOCKED: which port?"}, 0)
	f.state("1.b", events.TaskStateData{From: "running", To: "blocked", Reason: "GOSPLAN_BLOCKED: which host?"}, 0)
	f.finished("halted", "not passed: 1.a (blocked)")
}

// TestNotifyCmd: the notify command is started once per line, in order,
// with exactly [headline, body] and the line on stdin, without a shell and
// in the orchestrator's environment.
func TestNotifyCmd(t *testing.T) {
	rec := filepath.Join(t.TempDir(), "rec")
	marker := filepath.Join(t.TempDir(), "marker")
	// A question no shell could be given as words: if one ran the reason, marker would exist.
	question := "which \"port\"; $(touch " + marker + ") or 'here'\nsecond line"
	if err := os.MkdirAll(rec, 0o755); err != nil {
		t.Fatal(err)
	}
	prog := script(t, "record.sh", recorder(rec))
	t.Setenv("NOTIFY_TEST_ENV", "from the orchestrator")
	f := newFx(t, with(0), func(c *Config) { c.NotifyCmd, c.NotifyTimeout = prog, time.Minute })
	f.state("1.a", events.TaskStateData{From: "running", To: "blocked", Reason: "GOSPLAN_BLOCKED: " + question}, 0)
	f.finished("halted", "not passed: 1.a (blocked)\n"+question)
	f.finish()

	rs, raw := f.notes()
	if len(rs) != 2 {
		t.Fatalf("notify.jsonl has %q, want a task_blocked and a run_finished", f.kinds())
	}
	got := deliveries(t, rec)
	if len(got) != 2 {
		t.Fatalf("the command ran %d time(s) for 2 lines, want once per line", len(got))
	}
	for i, d := range got {
		what := "delivery " + strconv.Itoa(i+1) + ": "
		if argc := readFile(t, filepath.Join(d, "argc")); argc != "2" {
			t.Errorf("%sargument count %q, want exactly 2", what, argc)
		}
		if a1 := readFile(t, filepath.Join(d, "a1")); a1 != rs[i].Headline {
			t.Errorf("%sheadline %q, want line %d's: %q", what, a1, i+1, rs[i].Headline)
		}
		if a2 := readFile(t, filepath.Join(d, "a2")); a2 != rs[i].Body {
			t.Errorf("%sbody %q, want line %d's: %q", what, a2, i+1, rs[i].Body)
		}
		// Deliveries are serial and in seq order: delivery i is line i.
		if in := readFile(t, filepath.Join(d, "stdin")); in != raw[i]+"\n" {
			t.Errorf("%sstdin %q, want the JSON line %d as the file holds it", what, in, i+1)
		}
		if env := readFile(t, filepath.Join(d, "env")); env != "from the orchestrator" {
			t.Errorf("%senvironment %q, want the orchestrator's", what, env)
		}
	}
	// The reason arrived as bytes, verbatim: in the file and in the argument.
	body := readFile(t, filepath.Join(got[1], "a2"))
	if rs[0].Question != question || rs[0].Reason != "GOSPLAN_BLOCKED: "+question || rs[1].Reason != "not passed: 1.a (blocked)\n"+question {
		t.Errorf("the reason in notify.jsonl is not verbatim: question %q, reason %q", rs[0].Question, rs[0].Reason)
	}
	if !strings.Contains(body, question) {
		t.Errorf("the body given to the command does not hold the reason verbatim: %q", body)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("%s exists: the reason was run by a shell", marker)
	}
	f.wantStderr()
}

// TestNotifyCmdFailures: a command that cannot start, exits 3 or runs past
// the timeout prints exactly one line per delivery and changes nothing
// else: notify.jsonl holds every line and the next delivery still happens.
func TestNotifyCmdFailures(t *testing.T) {
	pids := filepath.Join(t.TempDir(), "pids")
	for _, c := range []struct {
		name string
		prog string
		body string // "" : the path does not exist
		what string // how each stderr line ends
	}{
		{"cannot start", filepath.Join(t.TempDir(), "no such dir", "prog"), "", ": fork/exec "},
		{"exits 3", "", "cat >/dev/null\nexit 3\n", ": exit status 3"},
		{"runs past the timeout", "", "echo $$ >> '" + pids + "'\nsleep 600 &\nwait\n", ": stopped after 200ms (--notify-timeout)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			prog := c.prog
			if c.body != "" {
				prog = script(t, "prog.sh", c.body)
			}
			f := newFx(t, with(0), func(cf *Config) { cf.NotifyCmd, cf.NotifyTimeout = prog, 200*time.Millisecond })
			f.threeNoted()
			f.finish()
			eqList(t, "notify.jsonl", f.kinds(), []string{KindTaskBlocked, KindTaskBlocked, KindRunFinished})

			// Exactly one line per delivery (3), each naming the program and what became of it.
			got := lines(f.std)
			if len(got) != 3 {
				t.Fatalf("stderr %q, want exactly one line per delivery (3)", got)
			}
			for _, l := range got {
				if want := "gosplan run: notify: " + prog + c.what; !strings.HasPrefix(l, want) {
					t.Errorf("stderr line does not start with %q: %q", want, l)
				}
			}
			if c.name == "runs past the timeout" {
				// The next delivery follows the first one's timeout: the command started three times.
				if n := len(strings.Fields(readFile(t, pids))); n != 3 {
					t.Errorf("the command started %d time(s), want 3: a failed or stopped delivery must not stop the ones after it", n)
				}
			}
		})
	}
}

// TestNotifyFinishBounded: with a command that never exits, finish returns
// within the timeout for each delivery still owed, and the command's
// process group is gone.
func TestNotifyFinishBounded(t *testing.T) {
	pids := filepath.Join(t.TempDir(), "pids")
	prog := script(t, "hang.sh", "echo $$ >> '"+pids+"'\nsleep 600 &\nwait\n")
	const timeout = 300 * time.Millisecond
	f := newFx(t, with(0), func(c *Config) { c.NotifyCmd, c.NotifyTimeout = prog, timeout })
	f.threeNoted()
	// The lines are written while the first delivery hangs: a slow command delays no line.
	f.look()
	eqList(t, "notify.jsonl while a delivery hangs", f.kinds(), []string{KindTaskBlocked, KindTaskBlocked, KindRunFinished})
	if !eventually(func() bool { b, _ := os.ReadFile(pids); return len(strings.Fields(string(b))) == 1 }) {
		t.Fatal("the command did not start within 10s")
	}

	started := time.Now()
	f.n.Finish()
	took := time.Since(started)
	// Two deliveries were still owed when finish was called and each took its timeout.
	if took < 2*timeout || took > 4*timeout {
		t.Errorf("finish took %s, want the timeout (%s) per delivery still owed: two", took, timeout)
	}
	groups := strings.Fields(readFile(t, pids))
	if len(groups) != 3 {
		t.Fatalf("the command started %d time(s), want 3", len(groups))
	}
	for _, g := range groups {
		pid, err := strconv.Atoi(g)
		if err != nil {
			t.Fatal(err)
		}
		// Each ran its full timeout before the group was killed.
		for range 500 {
			if !groupAlive(pid) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if groupAlive(pid) {
			t.Errorf("process group %d is still running after finish returned", pid)
		}
	}
	// Exactly one stderr line per stopped delivery.
	eqList(t, "stderr", lines(f.std), []string{
		"gosplan run: notify: " + prog + ": stopped after 300ms (--notify-timeout)",
		"gosplan run: notify: " + prog + ": stopped after 300ms (--notify-timeout)",
		"gosplan run: notify: " + prog + ": stopped after 300ms (--notify-timeout)",
	})
}

// groupAlive reports whether process group pgid has a member that is not a
// zombie.
func groupAlive(pgid int) bool {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, e := range ents {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		stat := procStat("/proc/" + e.Name() + "/stat")
		i := strings.LastIndexByte(stat, ')')
		if i < 0 || i+2 >= len(stat) {
			continue
		}
		fields := strings.Fields(stat[i+1:]) // state ppid pgrp ...
		if len(fields) < 3 || fields[0] == "Z" {
			continue
		}
		if p, err := strconv.Atoi(fields[2]); err == nil && p == pgid {
			return true
		}
	}
	return false
}

func procStat(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// TestNotifyWriteErrors: notify.jsonl cannot be created (its path is a
// directory): one stderr line, no panic, and finish returns.
func TestNotifyWriteErrors(t *testing.T) {
	f := newFx(t, with(0), func(c *Config) { c.NotifyPath = filepath.Join(t.TempDir(), "notify.jsonl") })
	if err := os.Mkdir(f.cfg.NotifyPath, 0o700); err != nil {
		t.Fatal(err)
	}
	f.state("1.a", events.TaskStateData{To: "blocked", Reason: "GOSPLAN_BLOCKED: which port?"}, 0)
	f.open()
	f.look()
	f.finish()
	got := lines(f.std)
	if len(got) != 1 || !strings.HasPrefix(got[0], "gosplan run: notify: write "+f.cfg.NotifyPath+": ") || !strings.Contains(got[0], "is a directory") {
		t.Fatalf("stderr %q, want exactly one line: the line could not be written", got)
	}
}

// TestNotifyNoCmd: with no --notify-cmd the file is still written and nothing is started.
func TestNotifyNoCmd(t *testing.T) {
	f := newFx(t, with(0), func(c *Config) { c.NotifyCmd = "" })
	f.threeNoted()
	f.finish()
	eqList(t, "notify.jsonl", f.kinds(), []string{KindTaskBlocked, KindTaskBlocked, KindRunFinished})
	f.wantStderr()
}

// shellEval evaluates line as a POSIX shell would a command line, with
// `printf '%s\n'` for the command: one argument per line of output.
func shellEval(t *testing.T, line string) []string {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh on PATH")
	}
	out, err := exec.Command("sh", "-c", `printf '%s\n' `+line).Output()
	if err != nil {
		t.Fatalf("sh on %q: %v", line, err)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
}

// lastLine is the last line of a body.
func lastLine(body string) string {
	l := strings.Split(body, "\n")
	return l[len(l)-1]
}

// TestNotifyBodyShell: the body's last line, given to sh, yields the
// `next` argv one element per line, for paths with a space and with a
// single quote; a task_blocked's last line ends with "<your answer>".
func TestNotifyBodyShell(t *testing.T) {
	paths := func(c *Config) {
		c.Project = "/home/o/my proj's"
		c.SpecDir = "/home/o/spec's dir"
	}
	continueArgv := func(f *fx) []string {
		return []string{"gosplan", "run", "--spec", f.cfg.SpecDir, "--project", f.cfg.Project, "--state-dir", f.cfg.StateDir, "--continue", f.cfg.Run}
	}
	t.Run("run_finished, halted", func(t *testing.T) {
		f := newFx(t, paths)
		f.finished("halted", "not passed")
		f.finish()
		r, _ := f.one()
		eq(t, "last line", lastLine(r.Body), "gosplan run --spec '/home/o/spec'\\''s dir' --project '/home/o/my proj'\\''s' --state-dir '/home/o/state dir' --continue "+runID)
		eqList(t, "what the shell passes", shellEval(t, lastLine(r.Body)), continueArgv(f))
	})
	t.Run("task_blocked", func(t *testing.T) {
		f := newFx(t, paths)
		f.state("1.a", events.TaskStateData{To: "blocked", Reason: "GOSPLAN_BLOCKED: which port?"}, 0)
		f.finish()
		r, _ := f.one()
		if !strings.HasSuffix(r.Body, answerPlace) {
			t.Errorf("the body does not end with %q: %q", answerPlace, r.Body)
		}
		want := append([]string{"gosplan", "unblock", "--project", f.cfg.Project, "--state-dir", f.cfg.StateDir, "--run", f.cfg.Run, "--task", "1.a", "--answer"}, "<your answer>")
		eqList(t, "what the shell passes", shellEval(t, lastLine(r.Body)), want)
	})
	t.Run("the git log of a complete run", func(t *testing.T) {
		f := newFx(t, paths, func(c *Config) {
			c.BaseSHA = func(context.Context) (string, error) { return "0123456789abcdef", nil }
		})
		f.finished("complete", "")
		f.finish()
		r, _ := f.one()
		eq(t, "last line", lastLine(r.Body), "git -C '/home/o/my proj'\\''s' log --stat 0123456789abcdef.."+f.cfg.IntegrationBr)
		eqList(t, "what the shell passes", shellEval(t, lastLine(r.Body)), r.Next)
	})
}
