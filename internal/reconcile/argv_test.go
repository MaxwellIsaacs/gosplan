package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/events"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

func TestArgvSHA256Known(t *testing.T) {
	// printf 'fakeclaude\0-p\0hi' | sha256sum
	if got := ArgvSHA256([]string{"fakeclaude", "-p", "hi"}); got != "0ae7a76a5ed406a0f7a22e0fced9926ad0c3a85f0596b3f40f0c895a684b3734" {
		t.Errorf("ArgvSHA256 = %s", got)
	}
	if got := ArgvSHA256([]string{"abc"}); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Errorf(`ArgvSHA256(["abc"]) = %s`, got)
	}
	if ArgvSHA256([]string{"a", "b"}) == ArgvSHA256([]string{"ab"}) || ArgvSHA256([]string{"a", "b"}) == ArgvSHA256([]string{"a", "b", ""}) {
		t.Error("element boundaries must change the hash")
	}
}

// launchEvents returns the launch event data of task, in order.
func launchEvents(t *testing.T, h *harness, task string) []events.LaunchData {
	t.Helper()
	evs, err := events.ReadFile(h.cfg.EventLog)
	if err != nil {
		t.Fatal(err)
	}
	var out []events.LaunchData
	for _, ev := range evs {
		if ev.Type != events.Launch || ev.Task != task {
			continue
		}
		var d events.LaunchData
		if err := json.Unmarshal(ev.Data, &d); err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

func TestDispatchRecordsArgvSHA256(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	if got := h.run(); got != core.RunComplete {
		t.Fatalf("run = %s", got)
	}
	ls, _ := h.l.snapshot()
	if len(ls) != 1 {
		t.Fatalf("%d launches, want 1", len(ls))
	}
	argv := ls[0].req.Argv
	lev := launchEvents(t, h, "1.a")
	if len(lev) != 1 {
		t.Fatalf("%d launch events, want 1", len(lev))
	}
	if want := ArgvSHA256(argv); lev[0].ArgvSHA256 != want {
		t.Errorf("launch argv_sha256 = %q, want %s", lev[0].ArgvSHA256, want)
	}
	path := filepath.Join(h.cfg.RunDir, "attempts", "1.a.1.claude-argv.json")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("%s: mode %v, want 0600", path, fi.Mode().Perm())
	}
	b, _ := os.ReadFile(path)
	var saved []string
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	if strings.Join(saved, "\x00") != strings.Join(argv, "\x00") {
		t.Errorf("saved argv %q, launched %q", saved, argv)
	}
	if !strings.Contains(strings.Join(argv, " "), "Task 1.a (attempt 1):") {
		t.Errorf("argv does not carry the prompt: %q", argv)
	}
}

func TestSavedArgvHoldsNoEnvironmentValue(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	const secret = "sk-test-secret-value-0123456789"
	h.cfg.BuildLaunch = func(tr state.TaskRow, ref core.AttemptRef, prompt, sessionID, model string, wt core.Prepared) core.LaunchRequest {
		return core.LaunchRequest{
			Argv: []string{"fakeclaude", "-p", prompt, "--session-id", sessionID, "--model", model},
			Env:  []string{"CLAUDE_CODE_OAUTH_TOKEN=" + secret, "OTHER=" + secret + "-2"},
		}
	}
	if got := h.run(); got != core.RunComplete {
		t.Fatalf("run = %s", got)
	}
	b, err := os.ReadFile(filepath.Join(h.cfg.RunDir, "attempts", "1.a.1.claude-argv.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), secret) || strings.Contains(string(b), "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Errorf("the saved argv holds an environment value:\n%s", b)
	}
}

func TestArgvDependingOnWorktreeFailsStart(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	h.cfg.BuildLaunch = func(tr state.TaskRow, ref core.AttemptRef, prompt, sessionID, model string, wt core.Prepared) core.LaunchRequest {
		return core.LaunchRequest{Argv: []string{"fakeclaude", "-p", prompt, "--add-dir", wt.Dir}}
	}
	h.runOutcome()
	if ls, _ := h.l.snapshot(); len(ls) != 0 {
		t.Fatalf("%d launches, want none", len(ls))
	}
	as := h.attempts("1.a")
	if len(as) == 0 {
		t.Fatal("no attempt rows")
	}
	for _, a := range as {
		if a.Outcome != "start_failed" {
			t.Errorf("attempt %d outcome %s, want start_failed", a.N, a.Outcome)
		}
	}
	if tr := h.task("1.a"); !strings.Contains(tr.LastFailure, "worker argv changed between the launch record and the launch") {
		t.Errorf("last_failure = %q", tr.LastFailure)
	}
}

func TestPromptFailureBlocksWithoutAttempt(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	h.cfg.BuildPrompt = func(tr state.TaskRow, attempt int, lastFailure string) (string, error) {
		return "", errors.New("prompt snapshot: task 1.a: no entry")
	}
	h.runOutcome()
	if as := h.attempts("1.a"); len(as) != 0 {
		t.Fatalf("%d attempt rows, want none", len(as))
	}
	tr := h.task("1.a")
	if tr.Status != core.StatusBlocked || !strings.HasPrefix(tr.BlockedReason, "prompt: ") || !strings.Contains(tr.BlockedReason, "no entry") {
		t.Errorf("task %s, blocked_reason %q; want blocked with prompt: <err>", tr.Status, tr.BlockedReason)
	}
	if n := len(launchEvents(t, h, "1.a")); n != 0 {
		t.Errorf("%d launch events, want none", n)
	}
}

func TestLaunchReadyParksWithoutAttempt(t *testing.T) {
	h := newHarness(t, task("1.a", 1))
	var mu sync.Mutex
	ready, asked := false, 0
	h.cfg.LaunchReady = func(now time.Time) (bool, time.Time, string) {
		mu.Lock()
		defer mu.Unlock()
		asked++
		if ready {
			return true, time.Time{}, ""
		}
		return false, now.Add(50 * time.Millisecond), "credential"
	}
	r, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	type res struct {
		status string
		err    error
	}
	done := make(chan res, 1)
	go func() {
		s, err := r.Run(ctx)
		done <- res{s, err}
	}()
	deadline := time.Now().Add(20 * time.Second)
	for {
		mu.Lock()
		n := asked
		mu.Unlock()
		if n >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("LaunchReady asked %d times", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if as := h.attempts("1.a"); len(as) != 0 {
		t.Fatalf("%d attempt rows while parked, want none", len(as))
	}
	tr := h.task("1.a")
	if tr.Status != core.StatusPending || tr.NotBefore == nil {
		t.Fatalf("parked task: status %s, not_before %v; want pending with not_before set", tr.Status, tr.NotBefore)
	}
	if ls, _ := h.l.snapshot(); len(ls) != 0 {
		t.Fatalf("%d launches while parked", len(ls))
	}
	mu.Lock()
	ready = true
	mu.Unlock()
	out := <-done
	if out.err != nil || out.status != core.RunComplete {
		t.Fatalf("run = %s, %v", out.status, out.err)
	}
	if as := h.attempts("1.a"); len(as) != 1 {
		t.Errorf("%d attempts, want exactly 1", len(as))
	}
	if tr := h.task("1.a"); tr.AttemptsUsed != 1 {
		t.Errorf("attempts_used %d, want 1", tr.AttemptsUsed)
	}
}
