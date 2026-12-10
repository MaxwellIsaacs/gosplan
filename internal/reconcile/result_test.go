package reconcile

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
)

const resBlocked = `{"schema":"gosplan.result/v1","status":"blocked","question":"which port?","extra":1}`

// resultWriter makes the fake worker write file (or call fn with the path)
// at the result path of every launch.
func resultFor(h *harness, fn func(task string, attempt int, path string)) {
	h.l.onLaunch = func(req core.LaunchRequest) {
		dir := filepath.Join(h.cfg.RunDir, "results", req.Ref.Task+"."+itoa(req.Ref.Attempt))
		_ = os.MkdirAll(dir, 0o700)
		fn(req.Ref.Task, req.Ref.Attempt, filepath.Join(dir, "result.json"))
	}
}

func itoa(n int) string { return string(rune('0' + n)) }

func writeResult(path, body string) { _ = os.WriteFile(path, []byte(body), 0o600) }

func resultHarness(t *testing.T, script func(int) step, fn func(attempt int, path string)) (*harness, *bytes.Buffer) {
	h := newHarness(t, task("1.a", 1))
	var errBuf bytes.Buffer
	h.cfg.Night.Stderr = &errBuf
	h.l.script = func(_ string, n int) step { return script(n) }
	resultFor(h, func(_ string, n int, p string) { fn(n, p) })
	return h, &errBuf
}

func TestResultFileBlockedWinsOverMessageAndExit(t *testing.T) {
	h, errBuf := resultHarness(t, func(int) step {
		return step{lines: []string{`{"type":"system","subtype":"init"}`, resultLine("All done.")}}
	}, func(_ int, p string) { writeResult(p, resBlocked) })
	if o := h.runOutcome(); o.Status != core.RunHalted {
		t.Fatalf("outcome %+v", o)
	}
	tr := h.task("1.a")
	if tr.Status != core.StatusBlocked || tr.BlockedReason != "GOSPLAN_BLOCKED: which port?" {
		t.Fatalf("1.a = %s %q", tr.Status, tr.BlockedReason)
	}
	if as := h.attempts("1.a"); len(as) != 1 || as[0].BlockedRequest != "which port?" {
		t.Errorf("attempts %+v", as)
	}
	if n := len(h.v.callsFor("1.a")); n != 0 {
		t.Errorf("verified %d times", n)
	}
	if strings.Contains(errBuf.String(), "result file ignored") {
		t.Errorf("a valid file was reported: %s", errBuf)
	}
}

func TestResultFileGaveUpConsumesAttempt(t *testing.T) {
	h, _ := resultHarness(t, func(int) step { return okStep }, func(n int, p string) {
		if n == 1 {
			writeResult(p, `{"schema":"gosplan.result/v1","status":"gave_up","reason":"no way"}`)
		}
	})
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("outcome %+v", o)
	}
	as := h.attempts("1.a")
	if len(as) != 2 || len(h.v.callsFor("1.a")) != 1 {
		t.Fatalf("%d attempts, %d verifies; want 2 and 1 (attempt 1 is not verified)", len(as), len(h.v.callsFor("1.a")))
	}
	if p := launchPrompt(h, "1.a", 2); !strings.Contains(p, "gave up: no way") {
		t.Errorf("attempt 2's prompt lacks the failure:\n%s", p)
	}
}

func TestResultFileDoneBeatsMarker(t *testing.T) {
	h, _ := resultHarness(t, func(int) step {
		return step{lines: []string{`{"type":"system","subtype":"init"}`, resultLine("ok\nGOSPLAN_BLOCKED: x")}}
	}, func(_ int, p string) { writeResult(p, `{"schema":"gosplan.result/v1","status":"done"}`) })
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("outcome %+v, want the file to win over the marker", o)
	}
}

// done trusts nothing: a failing exit is still a failed attempt.
func TestResultFileDoneTrustsNothing(t *testing.T) {
	h, _ := resultHarness(t, func(int) step {
		return step{lines: []string{`{"type":"system","subtype":"init"}`}, code: 3}
	}, func(_ int, p string) { writeResult(p, `{"schema":"gosplan.result/v1","status":"done"}`) })
	h.cfg.MaxAttempts = 1
	h.runOutcome()
	if tr := h.task("1.a"); tr.Status != core.StatusFailed || len(h.v.callsFor("1.a")) != 0 {
		t.Fatalf("1.a = %s, verifies %d; want failed, none", tr.Status, len(h.v.callsFor("1.a")))
	}
}

func TestResultFileMarkerAloneStillBlocks(t *testing.T) {
	h, _ := resultHarness(t, func(int) step { return blockStep("which port?") }, func(int, string) {})
	h.runOutcome()
	if tr := h.task("1.a"); tr.Status != core.StatusBlocked || tr.BlockedReason != "GOSPLAN_BLOCKED: which port?" {
		t.Fatalf("1.a = %s %q", tr.Status, tr.BlockedReason)
	}
}

// Every invalid form is ignored with its reason; the stream decides.
func TestResultFileInvalidIgnored(t *testing.T) {
	elsewhere := filepath.Join(t.TempDir(), "elsewhere.json")
	writeResult(elsewhere, resBlocked)
	cases := []struct {
		name string
		make func(p string)
		why  string
	}{
		{"not JSON", func(p string) { writeResult(p, "blocked: which port?") }, "not JSON"},
		{"other schema", func(p string) { writeResult(p, `{"schema":"x/v2","status":"blocked","question":"q"}`) }, `schema "x/v2"`},
		{"unknown status", func(p string) { writeResult(p, `{"schema":"gosplan.result/v1","status":"maybe"}`) }, `unknown status "maybe"`},
		{"empty question", func(p string) { writeResult(p, `{"schema":"gosplan.result/v1","status":"blocked","question":""}`) }, "no question"},
		{"over 64 KiB", func(p string) {
			writeResult(p, `{"schema":"gosplan.result/v1","status":"blocked","question":"q","reason":"`+strings.Repeat("x", 70000)+`"}`)
		}, "larger than 64 KiB"},
		{"symlink to a valid file", func(p string) { _ = os.Symlink(elsewhere, p) }, "symlink"},
		{"directory", func(p string) { _ = os.Mkdir(p, 0o700) }, "not a regular file"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, errBuf := resultHarness(t, func(int) step { return okStep }, func(_ int, p string) { c.make(p) })
			if o := h.runOutcome(); o.Status != core.RunComplete {
				t.Fatalf("outcome %+v, want the stream (a pass) to decide", o)
			}
			if want := "gosplan run: task 1.a attempt 1: result file ignored: "; !strings.Contains(errBuf.String(), want) || !strings.Contains(errBuf.String(), c.why) {
				t.Errorf("stderr %q, want %q ... %q", errBuf, want, c.why)
			}
		})
	}
}

// Attempt 1's file never decides attempt 2: the path has the attempt number.
func TestResultFileOwnAttemptOnly(t *testing.T) {
	h, _ := resultHarness(t, func(int) step { return okStep }, func(n int, p string) {
		if n == 1 {
			writeResult(p, `{"schema":"gosplan.result/v1","status":"gave_up","reason":"first"}`)
		}
	})
	h.runOutcome()
	if tr := h.task("1.a"); tr.Status != core.StatusPassed || len(h.attempts("1.a")) != 2 {
		t.Fatalf("1.a = %s with %d attempts, want passed with 2", tr.Status, len(h.attempts("1.a")))
	}
}

// A usage-limited exit keeps deciding over a blocked file, which is not read.
func TestResultFileNotReadOnUsageLimit(t *testing.T) {
	h, errBuf := resultHarness(t, func(n int) step {
		if n == 1 {
			return usageLimitStep(0)
		}
		return okStep
	}, func(n int, p string) {
		if n == 1 {
			writeResult(p, resBlocked)
		}
	})
	h.cfg.UsageLimitBackoff = 100 * time.Millisecond
	h.cfg.UsageResetSlack = 100 * time.Millisecond
	if o := h.runOutcome(); o.Status != core.RunComplete {
		t.Fatalf("outcome %+v: the usage limit decides, the blocked file is not read", o)
	}
	if strings.Contains(errBuf.String(), "result file ignored") {
		t.Errorf("stderr %s", errBuf)
	}
}

// The preamble still starts every prompt and now names the result file and
// the read-only scope.
func TestPreambleResultFile(t *testing.T) {
	for _, want := range []string{"GOSPLAN_BLOCKED: <reason>", "$GOSPLAN_RESULT_FILE", `"status": "gave_up"`, "Read-only file system"} {
		if !strings.Contains(Preamble, want) {
			t.Errorf("Preamble lacks %q", want)
		}
	}
}
