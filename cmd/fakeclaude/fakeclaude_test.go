package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"forgejo.local/max/nightrunner/internal/streamjson"
)

var fakeBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fakeclaude-bin")
	if err != nil {
		panic(err)
	}
	fakeBin = filepath.Join(dir, "fakeclaude")
	if out, err := exec.Command("go", "build", "-o", fakeBin, ".").CombinedOutput(); err != nil {
		os.Stderr.Write(out)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{"-c", "user.name=t", "-c", "user.email=t@e", "-c", "commit.gpgsign=false"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func newRepo(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	git(t, d, "init", "-q")
	git(t, d, "commit", "-q", "--allow-empty", "-m", "base")
	return d
}

// scenarioEnv writes a scenario file for task and returns env vars for it.
func scenarioEnv(t *testing.T, task, attempt, body string) []string {
	t.Helper()
	sd := t.TempDir()
	if body != "" {
		if err := os.WriteFile(filepath.Join(sd, task+".json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return []string{"FAKECLAUDE_SCENARIOS=" + sd, "NR_TASK=" + task, "NR_ATTEMPT=" + attempt}
}

func command(dir string, env []string, args ...string) *exec.Cmd {
	cmd := exec.Command(fakeBin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	return cmd
}

var stdArgs = []string{"-p", "hi", "--output-format", "stream-json", "--verbose", "--session-id", "sess-1"}

func runOK(t *testing.T, dir string, env []string, args ...string) []string {
	t.Helper()
	var stderr bytes.Buffer
	cmd := command(dir, env, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("run: %v\n%s", err, stderr.String())
	}
	return strings.Split(strings.TrimRight(string(out), "\n"), "\n")
}

func lastResult(t *testing.T, lines []string) streamjson.Result {
	t.Helper()
	l, err := streamjson.Decode([]byte(lines[len(lines)-1]))
	if err != nil {
		t.Fatal(err)
	}
	r, err := streamjson.ParseResult(l)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func commitCount(t *testing.T, dir string) string {
	return strings.TrimSpace(git(t, dir, "rev-list", "--count", "HEAD"))
}

func TestFakeDefaultScenarioCommits(t *testing.T) {
	d := newRepo(t)
	env := scenarioEnv(t, "1.a", "1", "")
	lines := runOK(t, d, env, stdArgs...)
	if commitCount(t, d) != "2" {
		t.Fatalf("commits = %s, want 2", commitCount(t, d))
	}
	if _, err := os.Stat(filepath.Join(d, "fake-1.a.txt")); err != nil {
		t.Fatal(err)
	}
	r := lastResult(t, lines)
	if r.Subtype != "success" || r.IsError || r.SessionID != "sess-1" {
		t.Fatalf("result = %+v", r)
	}
	init, _ := streamjson.Decode([]byte(lines[0]))
	if init.Type != "system" || init.Subtype != "init" {
		t.Fatalf("first line = %s", lines[0])
	}
}

func TestFakeScenarioAttemptSelection(t *testing.T) {
	body := `{"attempts":{
	  "1":[{"op":"result","result":"one","num_turns":3,"cost":0.01}],
	  "*":[{"op":"result","result":"star","is_error":true,"subtype":"error_during_execution"}]}}`
	for _, c := range []struct {
		attempt, want string
	}{{"1", "one"}, {"2", "star"}} {
		d := newRepo(t)
		r := lastResult(t, runOK(t, d, scenarioEnv(t, "t", c.attempt, body), stdArgs...))
		if r.Result != c.want {
			t.Errorf("attempt %s: result %q, want %q", c.attempt, r.Result, c.want)
		}
		if c.attempt == "1" && (r.NumTurns != 3 || r.CostUSDEstimate != 0.01) {
			t.Errorf("attempt 1 fields: %+v", r)
		}
	}
}

func TestFakeHangHasNoOutput(t *testing.T) {
	d := newRepo(t)
	env := scenarioEnv(t, "h", "1", `{"attempts":{"*":[{"op":"emit_init"},{"op":"hang"},{"op":"result"}]}}`)
	cmd := command(d, env, stdArgs...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	lines := make(chan string, 8)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	select {
	case l := <-lines:
		if !strings.Contains(l, `"init"`) {
			t.Fatalf("first line = %s", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no init line")
	}
	select {
	case l, ok := <-lines:
		t.Fatalf("unexpected output after hang: %q ok=%v", l, ok)
	case <-time.After(500 * time.Millisecond):
	}
}

func TestFakeUsage(t *testing.T) {
	d := t.TempDir()
	lines := runOK(t, d, nil, "-p", "/usage", "--output-format", "json")
	var obj struct {
		Type   string `json:"type"`
		Result string `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &obj); err != nil {
		t.Fatal(err)
	}
	if obj.Type != "result" || !strings.Contains(obj.Result, "Current session: 43% used") {
		t.Fatalf("got %+v", obj)
	}
	lines = runOK(t, d, []string{"FAKECLAUDE_USAGE_TEXT=Current session: 99% used"}, "-p", "/usage")
	if !strings.Contains(lines[0], "99% used") || strings.Contains(lines[0], "43%") {
		t.Fatalf("override ignored: %s", lines[0])
	}
}

func TestFakeIgnoresUnknownFlags(t *testing.T) {
	d := newRepo(t)
	args := append([]string{"--some-new-flag", "x", "--verbose"}, stdArgs...)
	args = append(args, "--no-session-persistence", "--max-turns", "5", "--model", "m", "--permission-mode", "acceptEdits")
	lines := runOK(t, d, scenarioEnv(t, "u", "1", ""), args...)
	if r := lastResult(t, lines); r.Subtype != "success" {
		t.Fatalf("result = %+v", r)
	}
}

func TestFakeExitCode(t *testing.T) {
	d := newRepo(t)
	env := scenarioEnv(t, "e", "1", `{"attempts":{"*":[{"op":"exit","code":7},{"op":"result"}]}}`)
	out, err := command(d, env, stdArgs...).Output()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 7 {
		t.Fatalf("err = %v, want exit 7", err)
	}
	if len(out) != 0 {
		t.Fatalf("steps after exit ran: %s", out)
	}
}

func TestFakeWriteEnv(t *testing.T) {
	d := newRepo(t)
	env := append(scenarioEnv(t, "w", "1", `{"attempts":{"*":[{"op":"write_env","path":"env.txt"}]}}`), "FOO=bar")
	runOK(t, d, env, stdArgs...)
	b, err := os.ReadFile(filepath.Join(d, "env.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains("\n"+string(b), "\nFOO=bar\n") {
		t.Fatalf("env.txt missing FOO=bar:\n%s", b)
	}
}
