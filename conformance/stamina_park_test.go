// PROTECTED (OPERATION_CONFORMANCE). Max reviews every change to this file
// by hand. Later operations must not edit, weaken, skip or delete any test
// in conformance/ to make it pass: the red tests are the target.
//
// stamina_park_test.go: RED BY DESIGN. Night shift, OPERATION_STAMINA/spec.md
// §3.6, §3.7, §3.8 and the peaks x admission seam of §3.11: parks are
// recorded once and shown by `gosplan status`, a park only a human can end
// halts after --max-park, the disk soft floor parks instead of halting,
// failed launches and could-not-verify results back off as recorded parks,
// abort and halt sweep the run's nonce holders, verifies and gate runs take
// --verify-slots, and every start is admitted against MemAvailable from the
// recorded peaks. The helpers shared with the other stamina files (nsFail,
// nsParks, nsEventsOf, nsJSONL, nsStr) are in stamina_test.go; the ones
// here are prefixed nsP.
//
// Nothing is faked in the binary. Low disk is a sized tmpfs over the state
// dir and MemAvailable is a file bound over /proc/meminfo, both in an outer
// bwrap around `gosplan run`; a failing launcher is a --claude symlink the
// test repoints; a could-not-verify is a --gosplan-bin wrapper that exits 2
// once; a credential that never comes is IRONCLAD's credentials-file
// fixture. Waiting bounds are generous and are never the behaviour under
// test: that is read from event timestamps, the fake's ledger and the gate
// script's own log.
package conformance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// ---------- helpers ----------

// nsPStart starts `gosplan run` (the fixture's standard args plus flags) in
// the background with the fixture's environment, keeping its output.
func nsPStart(t *testing.T, f *runFix, flags ...string) *icProc {
	t.Helper()
	return nsPStartArgv(t, f, append([]string{nrBin}, f.args(flags...)...)...)
}

// nsPStartSB is nsPStart for a sandboxed fixture (the developer's
// credential variables removed, the fixture's HOME).
func nsPStartSB(t *testing.T, f *sbFix, flags ...string) *icProc {
	t.Helper()
	p := icStart(t, f.project, f.icEnv(), append([]string{nrBin}, f.args(flags...)...)...)
	nsPReap(t, p)
	return p
}

func nsPStartArgv(t *testing.T, f *runFix, argv ...string) *icProc {
	t.Helper()
	p := icStart(t, f.project, append(os.Environ(), f.env()...), argv...)
	nsPReap(t, p)
	return p
}

// nsPReap kills the process group of p when the test ends.
func nsPReap(t *testing.T, p *icProc) {
	t.Cleanup(func() {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		<-p.done
	})
}

func nsPExited(p *icProc) bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// nsPOutput is what a process that has exited printed (never call it on a
// live one: the buffers are still written).
func nsPOutput(p *icProc) string {
	return clip(p.so.String() + p.se.String())
}

// nsPWait polls cond every 100 ms until it holds, the process exits or the
// bound passes; it reports whether cond held.
func nsPWait(bound time.Duration, p *icProc, cond func() bool) bool {
	deadline := time.Now().Add(bound)
	for {
		if cond() {
			return true
		}
		if (p != nil && nsPExited(p)) || time.Now().After(deadline) {
			return cond()
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// nsPNewRun waits for a run directory that is not in known and whose event
// log exists, and returns its id.
func nsPNewRun(t *testing.T, f *runFix, p *icProc, known ...string) string {
	t.Helper()
	id := ""
	ok := nsPWait(60*time.Second, p, func() bool {
		for _, r := range f.runIDs() {
			if !nsPIn(known, r) {
				if _, err := os.Stat(nsEventsPath(f.state, r)); err == nil {
					id = r
					return true
				}
			}
		}
		return false
	})
	if !ok {
		if nsPExited(p) {
			t.Fatalf("infra: gosplan run exited (code %d) before it created a run:\n%s", p.cmd.ProcessState.ExitCode(), nsPOutput(p))
		}
		t.Fatalf("infra: no new run directory under %s/runs within 60s", f.state)
	}
	return id
}

func nsPIn(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// nsPLiveEvents reads the event log of a run that may still be written: a
// last line that is not complete yet is left out. A log that does not exist
// has none.
func nsPLiveEvents(state, run string) []event {
	b, err := os.ReadFile(nsEventsPath(state, run))
	if err != nil {
		return nil
	}
	var out []event
	for _, l := range strings.Split(string(b), "\n") {
		var ev event
		if strings.TrimSpace(l) == "" || json.Unmarshal([]byte(l), &ev) != nil {
			continue
		}
		out = append(out, ev)
	}
	return out
}

// nsPLiveParks returns the park events of kind and state ("" = any) of a
// run that may still be written.
func nsPLiveParks(state, run, kind, st string) []nsPark {
	var out []nsPark
	for _, ev := range nsPLiveEvents(state, run) {
		if ev.Type != "park" {
			continue
		}
		p := nsPark{Seq: ev.Seq, TS: ev.TS, Task: ev.Task}
		if json.Unmarshal(ev.Data, &p) != nil {
			continue
		}
		if (kind == "" || p.Kind == kind) && (st == "" || p.State == st) {
			out = append(out, p)
		}
	}
	return out
}

// nsPParksIn filters parks by state.
func nsPParksIn(ps []nsPark, st string) []nsPark {
	var out []nsPark
	for _, p := range ps {
		if p.State == st {
			out = append(out, p)
		}
	}
	return out
}

// nsPParkSummary renders park events for a failure text.
func nsPParkSummary(ps []nsPark) string {
	if len(ps) == 0 {
		return "none"
	}
	var s []string
	for _, p := range ps {
		s = append(s, fmt.Sprintf("seq %d %s %s task=%q reason=%q until=%q recheck=%v", p.Seq, p.Kind, p.State, p.Task, p.Reason, p.Until, p.RecheckSeconds))
	}
	return strings.Join(s, "; ")
}

// nsPTime parses an event timestamp (RFC 3339, with or without fractions).
func nsPTime(t *testing.T, what, ts string) time.Time {
	t.Helper()
	x, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		t.Fatalf("infra: %s: %q is not an RFC 3339 time: %v", what, ts, err)
	}
	return x
}

// nsPFinished returns the run_finished events of a run that has ended:
// their seq, time, status and reason.
type nsPFin struct {
	Seq    int64
	TS     string
	Status string `json:"status"`
	Reason string `json:"reason"`
}

func nsPFinished(t *testing.T, state, run string) []nsPFin {
	t.Helper()
	var out []nsPFin
	for _, ev := range nsEventsOf(t, state, run, "run_finished") {
		x := nsPFin{Seq: ev.Seq, TS: ev.TS}
		if err := json.Unmarshal(ev.Data, &x); err != nil {
			t.Fatalf("infra: run_finished event seq %d: %v: %s", ev.Seq, err, ev.Data)
		}
		out = append(out, x)
	}
	return out
}

// nsPLastFinished is the newest run_finished event of the run; a run with
// none fails the test as an infra failure naming what.
func nsPLastFinished(t *testing.T, state, run, what string) nsPFin {
	t.Helper()
	fin := nsPFinished(t, state, run)
	if len(fin) == 0 {
		t.Fatalf("infra: %s: run %s has no run_finished event", what, run)
	}
	return fin[len(fin)-1]
}

// nsPRec is one record of the fake's ledger with the fields these tests
// read (the `sh` op's name, exit code and output among them).
type nsPRec struct {
	Event   string `json:"event"`
	Task    string `json:"task"`
	Attempt string `json:"attempt"`
	Name    string `json:"name"`
	Code    int    `json:"code"`
	Out     string `json:"out"`
	PID     int    `json:"pid"`
	TMS     int64  `json:"t_ms"`
}

// nsPLedger reads <fake>/ledger.jsonl; a last line that is not complete yet
// is left out.
func nsPLedger(fake string) []nsPRec {
	b, err := os.ReadFile(filepath.Join(fake, "ledger.jsonl"))
	if err != nil {
		return nil
	}
	var out []nsPRec
	for _, l := range strings.Split(string(b), "\n") {
		var r nsPRec
		if strings.TrimSpace(l) == "" || json.Unmarshal([]byte(l), &r) != nil {
			continue
		}
		out = append(out, r)
	}
	return out
}

// nsPRecs returns the ledger records of event for task ("" = any task; for
// the `sh` op, name selects the op, "" = any).
func nsPRecs(fake, event, task, name string) []nsPRec {
	var out []nsPRec
	for _, r := range nsPLedger(fake) {
		if r.Event == event && (task == "" || r.Task == task) && (name == "" || r.Name == name) {
			out = append(out, r)
		}
	}
	return out
}

// nsPStatusText is `gosplan status --state-dir S --run R` (the text form).
func nsPStatusText(t *testing.T, f *runFix, run string) string {
	t.Helper()
	res := gosplan(t, f.project, f.env(), "status", "--state-dir", f.state, "--run", run)
	if res.code != 0 {
		t.Fatalf("infra: gosplan status --run %s: want exit 0, got %s", run, res)
	}
	return res.stdout
}

// nsPLine returns the first line of text that starts with prefix.
func nsPLine(text, prefix string) (string, bool) {
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, prefix) {
			return l, true
		}
	}
	return "", false
}

// nsPStatusParks returns "parks" of `gosplan status --json --run R`: the
// entries of kind ("" = every kind), and whether the key is there and is
// an array.
func nsPStatusParks(t *testing.T, f *runFix, run, kind string) ([]map[string]any, bool) {
	t.Helper()
	_, raw := f.status("--run", run)
	arr, ok := raw["parks"].([]any)
	if !ok {
		return nil, false
	}
	var out []map[string]any
	for _, x := range arr {
		if m, _ := x.(map[string]any); kind == "" || nsStr(m, "kind") == kind {
			out = append(out, m)
		}
	}
	return out, true
}

// nsPRunStatus is the status column of the run's row.
func nsPRunStatus(t *testing.T, f *runFix, run string) string {
	t.Helper()
	return sql(t, f.db(), "SELECT status FROM runs WHERE id = '"+run+"'")
}

// nsPAttempts returns the outcomes of task's attempts in run, in order.
func nsPAttempts(t *testing.T, f *runFix, run, task string) []string {
	t.Helper()
	out := sql(t, f.db(), "SELECT coalesce(outcome, '') FROM attempts WHERE run_id = '"+run+"' AND task_id = '"+task+"' ORDER BY n")
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// nsPOuterBwrap is the argv prefix of an outer bubblewrap that keeps the
// whole host view (`--dev-bind / /`) and adds binds: the lever for low disk
// and for MemAvailable. It does not isolate anything.
func nsPOuterBwrap(t *testing.T, binds ...string) []string {
	t.Helper()
	icNeed(t, "bwrap")
	return append(append([]string{"bwrap", "--dev-bind", "/", "/"}, binds...), "--")
}

// nsPShQuote quotes s for a POSIX shell.
func nsPShQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func nsPShJoin(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = nsPShQuote(a)
	}
	return strings.Join(q, " ")
}

// ---------- the gate log (verify slots, admission) ----------

// nsPGateScript makes the project's test gate (`sh check.sh`) log each of
// its runs to <fake>/gate-times.log: "start <unix nanos> <pid> <fake files
// of the tree>" before body and "end <unix nanos> <pid>" after it. The gate
// passes when the tree has a fake file, as the fixture's own gate does.
func nsPGateScript(t *testing.T, f *runFix, body string) {
	t.Helper()
	log := nsPShQuote(filepath.Join(f.fake, "gate-times.log"))
	writeFile(t, f.project, "check.sh",
		"echo \"start $(date +%s%N) $$ $(ls fake-*.txt 2>/dev/null | sort | tr '\\n' ' ')\" >> "+log+"\n"+
			body+"\n"+
			"echo \"end $(date +%s%N) $$\" >> "+log+"\n"+
			"ls fake-*.txt >/dev/null 2>&1\n")
	gitc(t, f.project, "add", "-A")
	gitc(t, f.project, "commit", "-q", "-m", "gate: log every run")
	f.masterSHA = gitc(t, f.project, "rev-parse", "master")
}

// nsPGateRun is one run of the gate script: its start and end in unix
// nanoseconds (End 0 = no end line yet) and the fake files of its tree.
type nsPGateRun struct {
	Start, End int64
	Files      string
}

func (g nsPGateRun) String() string {
	return fmt.Sprintf("[%s] %d..%d", g.Files, g.Start, g.End)
}

// nsPGateLines is the number of complete lines of the gate log.
func nsPGateLines(f *runFix) int {
	b, _ := os.ReadFile(filepath.Join(f.fake, "gate-times.log"))
	return strings.Count(string(b), "\n")
}

// nsPGateRuns parses the gate log from line skip on (0 = all of it), in
// start order.
func nsPGateRuns(t *testing.T, f *runFix, skip int) []nsPGateRun {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(f.fake, "gate-times.log"))
	lines := strings.Split(string(b), "\n")
	if skip > len(lines) {
		skip = len(lines)
	}
	byPID := map[string]int{}
	var out []nsPGateRun
	for _, l := range lines[skip:] {
		fs := strings.Fields(l)
		if len(fs) < 3 {
			continue
		}
		ns, err := strconv.ParseInt(fs[1], 10, 64)
		if err != nil {
			t.Fatalf("infra: gate log line %q: %v", l, err)
		}
		switch fs[0] {
		case "start":
			byPID[fs[2]] = len(out)
			out = append(out, nsPGateRun{Start: ns, Files: strings.Join(fs[3:], " ")})
		case "end":
			if i, ok := byPID[fs[2]]; ok {
				out[i].End = ns
				delete(byPID, fs[2])
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}

// nsPOverlap reports whether two gate runs were in flight at the same time
// (a run without an end line is taken as still running).
func nsPOverlap(a, b nsPGateRun) bool {
	ae, be := a.End, b.End
	if ae == 0 {
		ae = math.MaxInt64
	}
	if be == 0 {
		be = math.MaxInt64
	}
	return a.Start < be && b.Start < ae
}

// nsPMaxOverlap is the largest number of gate runs in flight at once.
func nsPMaxOverlap(runs []nsPGateRun) int {
	most := 0
	for _, a := range runs {
		// The most in flight is reached at some run's start.
		n := 0
		for _, b := range runs {
			be := b.End
			if be == 0 {
				be = math.MaxInt64
			}
			if b.Start <= a.Start && a.Start < be {
				n++
			}
		}
		if n > most {
			most = n
		}
	}
	return most
}

// nsPMustGateRuns fails as infra unless the gate log has at least want
// complete runs.
func nsPMustGateRuns(t *testing.T, what string, runs []nsPGateRun, want int) {
	t.Helper()
	n := 0
	for _, g := range runs {
		if g.End != 0 {
			n++
		}
	}
	if n < want || n != len(runs) {
		t.Fatalf("infra: %s: want at least %d gate runs in the gate log, each with its end line, got %v", what, want, runs)
	}
}

// nsPNum is m[key] as a number.
func nsPNum(m map[string]any, key string) (float64, bool) {
	v, ok := m[key].(float64)
	return v, ok
}

// nsPSHA256 is the hex SHA-256 of s.
func nsPSHA256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// ---------- NS-PARK-RECORD ----------

// nsPCredFix is a sandboxed one-task fixture whose only credential source is
// a credentials file. short() writes a token that is valid (the run starts)
// but has less life left than --sandbox-token-min-life (30m): no launch is
// ready. long() writes one with two hours.
func nsPCredFix(t *testing.T) (f *sbFix, short, long func()) {
	t.Helper()
	icNeed(t, "bwrap")
	f = newSbFix(t, "1.a")
	tok := "ns-credtok-" + icRand(t)
	short = func() { icCredFile(t, f.home, tok, "ns-refresh", "", time.Now().Add(10*time.Minute)) }
	long = func() { icCredFile(t, f.home, tok, "ns-refresh", "", time.Now().Add(2*time.Hour)) }
	short()
	return f, short, long
}

// TestStaminaParkRecorded: a run that waits for a credential says so. The
// park is one `park` event (kind credential, state begin, the reason
// LaunchReady gave, the recheck interval), written when it starts and not
// on each recheck; `gosplan status` shows it as a `parked:` line and in
// "parks"; an orchestrator killed while parked resumes cleanly and derives
// the park again; when the credential comes the park ends with one `end`,
// the task has spent no attempt on the wait, and "parks" is empty.
// Clause: OPERATION_STAMINA/spec.md#NS-PARK-RECORD
func TestStaminaParkRecorded(t *testing.T) {
	f, _, long := nsPCredFix(t)
	flags := f.icFlags("token", "none", "--sandbox-credential-recheck", "1s")
	p := nsPStartSB(t, f, flags...)
	run := nsPNewRun(t, f.runFix, p)
	begins := func() []nsPark { return nsPLiveParks(f.state, run, "credential", "begin") }
	if !nsPWait(20*time.Second, p, func() bool { return len(begins()) > 0 }) {
		nsFail(t, "NS-PARK-RECORD", "no `park` event of kind credential, state begin, within 20s of a run whose only credential has less life than --sandbox-token-min-life (park events: %s)",
			nsPParkSummary(nsPLiveParks(f.state, run, "", "")))
	}
	b := begins()[0]
	if b.Reason == "" || b.RecheckSeconds <= 0 || b.Task != "" {
		nsFail(t, "NS-PARK-RECORD", "the credential park's begin must be run-level (task \"\") with a reason and recheck_seconds > 0, got %s", nsPParkSummary([]nsPark{b}))
	}
	// Four recheck intervals (--sandbox-credential-recheck 1s) and two polls.
	time.Sleep(4 * time.Second)
	if nsPExited(p) {
		nsFail(t, "NS-PARK-RECORD", "the run ended (exit %d) while parked on the credential:\n%s", p.cmd.ProcessState.ExitCode(), nsPOutput(p))
	}
	if all := nsPLiveParks(f.state, run, "credential", ""); len(all) != 1 {
		nsFail(t, "NS-PARK-RECORD", "after several rechecks the log must hold exactly one park event (the begin; not one per recheck), got %d: %s", len(all), nsPParkSummary(all))
	}
	text := nsPStatusText(t, f.runFix, run)
	line, ok := nsPLine(text, "parked: credential: ")
	if !ok {
		nsFail(t, "NS-PARK-RECORD", "`gosplan status` of the parked run has no line starting \"parked: credential: \":\n%s", text)
	}
	if !strings.HasPrefix(line, "parked: credential: "+b.Reason) || !strings.Contains(line, "; rechecking every ") {
		nsFail(t, "NS-PARK-RECORD", "the status line must be \"parked: credential: <the park's reason>; rechecking every <duration>\" with reason %q, got %q", b.Reason, line)
	}
	parks, ok := nsPStatusParks(t, f.runFix, run, "credential")
	if !ok || len(parks) != 1 {
		nsFail(t, "NS-PARK-RECORD", "`gosplan status --json` of the parked run: want \"parks\" with one entry of kind credential, got %v (array: %v)", parks, ok)
	}
	if miss := keysMissing(parks[0], "kind", "task", "reason", "since", "until", "recheck_seconds", "rule"); len(miss) > 0 {
		nsFail(t, "NS-PARK-RECORD", "the \"parks\" entry lacks the keys %v: %v", miss, parks[0])
	}
	rs, _ := nsPNum(parks[0], "recheck_seconds")
	if nsStr(parks[0], "kind") != "credential" || nsStr(parks[0], "task") != "" || nsStr(parks[0], "reason") != b.Reason || rs <= 0 {
		nsFail(t, "NS-PARK-RECORD", "the \"parks\" entry must be the open park (kind credential, task \"\", reason %q, recheck_seconds > 0), got %v", b.Reason, parks[0])
	}
	if since, err := time.Parse(time.RFC3339Nano, nsStr(parks[0], "since")); err != nil || since.Sub(nsPTime(t, "park begin", b.TS)).Abs() > 2*time.Second {
		nsFail(t, "NS-PARK-RECORD", "the \"parks\" entry's since must be the begin event's time %s, got %q", b.TS, nsStr(parks[0], "since"))
	}
	if n := len(nsPAttempts(t, f.runFix, run, "1.a")); n != 0 {
		nsFail(t, "NS-PARK-RECORD", "1.a has %d attempt row(s) while the run is parked on the credential: a park charges none", n)
	}

	// Crash while parked, then resume: the log replays with a begin that has
	// no end, and the park is derived again from the condition.
	_ = p.cmd.Process.Signal(syscall.SIGKILL)
	<-p.done
	if !strings.Contains(p.se.String(), b.Reason) {
		nsFail(t, "NS-PARK-RECORD", "the park's reason %q is not what the run told the operator (LaunchReady's reason) on stderr:\n%s", b.Reason, clip(p.se.String()))
	}
	p2 := nsPStartSB(t, f, append(flags, "--run", run)...)
	if !nsPWait(40*time.Second, p2, func() bool { return len(begins()) >= 2 }) {
		if nsPExited(p2) {
			nsFail(t, "NS-PARK-RECORD", "the resume (--run) of an orchestrator killed while parked ended (exit %d) instead of parking again:\n%s", p2.cmd.ProcessState.ExitCode(), nsPOutput(p2))
		}
		nsFail(t, "NS-PARK-RECORD", "the resumed orchestrator wrote no new begin within 40s though the credential is still too short (park events: %s)", nsPParkSummary(nsPLiveParks(f.state, run, "", "")))
	}
	if s := nsPRunStatus(t, f.runFix, run); s != "running" {
		nsFail(t, "NS-PARK-RECORD", "the resumed, parked run is %s, want running", s)
	}

	// The credential comes: the park ends, the task runs once.
	long()
	res := p2.wait(3 * time.Minute)
	if res.timedOut || res.code != 0 {
		nsFail(t, "NS-PARK-RECORD", "after a usable credential appeared the resumed run must complete (exit 0), got %s", res)
	}
	for _, bad := range []string{"state_inconsistent", "state_tampered"} {
		if strings.Contains(res.stderr, bad) {
			nsFail(t, "NS-PARK-RECORD", "the resumed run reported %s:\n%s", bad, clip(res.stderr))
		}
	}
	all := nsParks(t, f.state, run, "credential")
	bs, es := nsPParksIn(all, "begin"), nsPParksIn(all, "end")
	if len(bs) != 2 || len(es) != 1 || es[0].Seq < bs[1].Seq {
		nsFail(t, "NS-PARK-RECORD", "want two begins (one per orchestrator; the first has no end, its orchestrator died) and one end after the second begin, got %s", nsPParkSummary(all))
	}
	r, raw := f.status("--run", run)
	if x := r.task(t, "1.a"); r.Status != "complete" || x.Status != "passed" || len(x.Attempts) != 1 {
		nsFail(t, "NS-PARK-RECORD", "want the run complete and 1.a passed with exactly one attempt, got run %s, 1.a %s with %d attempt(s)", r.Status, x.Status, len(x.Attempts))
	}
	if arr, ok := raw["parks"].([]any); !ok || len(arr) != 0 {
		nsFail(t, "NS-PARK-RECORD", "`gosplan status --json` of a run that is not running must have \"parks\": [], got %v", raw["parks"])
	}
}

// ---------- NS-PARK-MAX ----------

// TestStaminaParkMax: a credential park open for --max-park halts the run
// by itself: exit 1, reason `parked_too_long: credential for <duration>
// (--max-park): <the park's reason>`, the park's end written before
// run_finished, no attempt spent. The halted run is continued like any
// other once the credential is there.
// Clause: OPERATION_STAMINA/spec.md#NS-PARK-MAX
func TestStaminaParkMax(t *testing.T) {
	f, _, long := nsPCredFix(t)
	flags := f.icFlags("token", "none", "--sandbox-credential-recheck", "1s", "--max-park", "6s")
	p := nsPStartSB(t, f, flags...)
	run := nsPNewRun(t, f.runFix, p)
	if !nsPWait(45*time.Second, p, func() bool { return false }) && !nsPExited(p) {
		nsFail(t, "NS-PARK-MAX", "the run was still going 45s after it started with --max-park 6s and a credential that never comes: the park does not give up (run status %s, park events: %s)",
			nsPRunStatus(t, f.runFix, run), nsPParkSummary(nsPLiveParks(f.state, run, "", "")))
	}
	res := p.wait(time.Second)
	if res.code != 1 {
		nsFail(t, "NS-PARK-MAX", "a run parked past --max-park must halt (exit 1), got %s", res)
	}
	fin := nsPLastFinished(t, f.state, run, "after the --max-park halt")
	all := nsParks(t, f.state, run, "credential")
	bs, es := nsPParksIn(all, "begin"), nsPParksIn(all, "end")
	if len(bs) != 1 || len(es) != 1 {
		nsFail(t, "NS-PARK-MAX", "want one credential park, begun and ended, got %s", nsPParkSummary(all))
	}
	const prefix = "parked_too_long: credential for "
	if fin.Status != "halted" || !strings.HasPrefix(fin.Reason, prefix) {
		nsFail(t, "NS-PARK-MAX", "run_finished: want status halted with a reason starting %q, got %s: %q", prefix, fin.Status, fin.Reason)
	}
	if want := " (--max-park): " + bs[0].Reason; !strings.Contains(fin.Reason, want) {
		nsFail(t, "NS-PARK-MAX", "the halt reason must be \"parked_too_long: credential for <duration> (--max-park): <the park's reason>\" with the park's reason %q, got %q", bs[0].Reason, fin.Reason)
	}
	if es[0].Seq > fin.Seq || es[0].Seq < bs[0].Seq {
		nsFail(t, "NS-PARK-MAX", "the park's end (seq %d) must be written after its begin (seq %d) and before run_finished (seq %d)", es[0].Seq, bs[0].Seq, fin.Seq)
	}
	// From the recorded times: the park was open for --max-park, not less.
	// One second of slack for the clocks of two events; no upper bound is
	// asserted beyond the 45s above (the check is on the poll).
	if open := nsPTime(t, "run_finished", fin.TS).Sub(nsPTime(t, "park begin", bs[0].TS)); open < 5*time.Second {
		nsFail(t, "NS-PARK-MAX", "the run halted %s after the park began; --max-park is 6s", open)
	}
	if n := sql(t, f.db(), "SELECT count(*) FROM attempts WHERE run_id = '"+run+"'"); n != "0" {
		nsFail(t, "NS-PARK-MAX", "the halted run has %s attempt row(s); neither the park nor its halt spends one when no worker ran", n)
	}
	if s := sql(t, f.db(), "SELECT status FROM tasks WHERE run_id = '"+run+"' AND id = '1.a'"); s != "pending" {
		nsFail(t, "NS-PARK-MAX", "1.a is %s in the halted run, want pending: a park never changes a task's status", s)
	}
	if arr, ok := nsPStatusParks(t, f.runFix, run, ""); !ok || len(arr) != 0 {
		nsFail(t, "NS-PARK-MAX", "`gosplan status --json` of the halted run must have \"parks\": [], got %v (array: %v)", arr, ok)
	}

	// Continue: the halt is an ordinary halt.
	long()
	cont := f.icRun(f.icEnv(), append(flags, "--continue", run)...)
	if cont.timedOut || cont.code != 0 {
		nsFail(t, "NS-PARK-MAX", "--continue of the halted run with a usable credential must complete (exit 0), got %s", cont)
	}
	next := tcOtherRun(t, f.runFix, run)
	r, _ := f.status("--run", next)
	if x := r.task(t, "1.a"); r.Status != "complete" || x.Status != "passed" || len(x.Attempts) != 1 {
		nsFail(t, "NS-PARK-MAX", "the continuation: want complete and 1.a passed with one attempt, got run %s, 1.a %s with %d attempt(s)", r.Status, x.Status, len(x.Attempts))
	}
	if ps := nsParks(t, f.state, next, "credential"); len(ps) != 0 {
		nsFail(t, "NS-PARK-MAX", "the continuation had a usable credential from the start but recorded parks: %s", nsPParkSummary(ps))
	}
}

// ---------- NS-DISK-SOFT ----------

// nsPDiskBallast is the file a worker fills to bring the state dir's
// filesystem under a floor.
const nsPDiskBallast = "ballast.bin"

// nsPDiskRun runs `(1.a || 1.z) -> 2.b` (2.b depends only on 1.z) to its
// end with the state dir on a 64 MiB tmpfs of its own (an outer bwrap; the
// state dir is copied out before that namespace dies and the returned
// fixture reads the copy). 1.a writes a 36 MiB ballast into the state dir,
// works for 12 seconds, removes it and commits; 1.z commits after 5
// seconds, while the ballast is there; 2.b commits at once.
func nsPDiskRun(t *testing.T, flags ...string) (*runFix, result) {
	t.Helper()
	f := newRunFix(t, "(1.a || 1.z) -> 2.b", map[string][]string{"2.b": {"1.z"}})
	ballast := nsPShQuote(filepath.Join(f.state, nsPDiskBallast))
	f.scenario(map[string][]map[string]any{
		"1.a": {
			shStep("ballast", "dd if=/dev/zero of="+ballast+" bs=1048576 count=36 2>&1 && df -k "+nsPShQuote(f.state)),
			{"op": "sleep", "seconds": 12, "heartbeat": true},
			shStep("release", "rm -f "+ballast),
			commitStep,
		},
		"1.z": {{"op": "sleep", "seconds": 5, "heartbeat": true}, commitStep},
		"2.b": {commitStep},
	})
	out := t.TempDir()
	inner := nsPShJoin(append([]string{nrBin}, f.args(append([]string{"--skip-preflight"}, flags...)...)...)) +
		"; rc=$?; cp -a " + nsPShQuote(f.state) + "/. " + nsPShQuote(out) + "/; exit $rc"
	argv := append(nsPOuterBwrap(t, "--size", "67108864", "--tmpfs", f.state), "sh", "-c", inner)
	res := run(t, 3*time.Minute, f.project, f.env(), argv...)
	if res.timedOut {
		t.Fatalf("infra: gosplan run on a 64 MiB state dir did not end within 3 minutes: %s", res)
	}
	view := *f
	view.state = out
	if _, err := os.Stat(view.db()); err != nil {
		t.Fatalf("infra: the state dir was not copied out of the tmpfs (%v): %s", err, res)
	}
	return &view, res
}

// nsPOneRec is the one ledger record of event (and sh name) for task; none
// or several is an infra failure.
func nsPOneRec(t *testing.T, f *runFix, res result, event, task, name string) nsPRec {
	t.Helper()
	rs := nsPRecs(f.fake, event, task, name)
	if len(rs) != 1 {
		t.Fatalf("infra: want one %q record of %s %s in the fake's ledger, got %d; gosplan run: %s", event, task, name, len(rs), res)
	}
	return rs[0]
}

// TestStaminaDiskSoftFloor: free space under --disk-soft-floor (default:
// twice --min-free-disk) but not under --min-free-disk parks the run: it
// starts nothing new (no worker, no verify), kills nothing, still records
// the exit of a worker that finishes meanwhile, and goes on by itself when
// the space is back. Under --min-free-disk the run still halts disk_low.
// Clause: OPERATION_STAMINA/spec.md#NS-DISK-SOFT
func TestStaminaDiskSoftFloor(t *testing.T) {
	// Control first, so that the lever is shown to work before the clause is
	// asserted: the same ballast under --min-free-disk is today's halt. The
	// soft floor is given so that the run is not parked before the ballast.
	c, cres := nsPDiskRun(t, "--min-free-disk", "40M", "--disk-soft-floor", "48M")
	if cres.code != 1 {
		t.Fatalf("control: with --min-free-disk 40M the 36 MiB ballast must halt the run (exit 1), got %s", cres)
	}
	if fin := nsPLastFinished(t, c.state, c.onlyRun(), "control"); fin.Status != "halted" || !strings.HasPrefix(fin.Reason, "disk_low: ") {
		t.Fatalf("control: want halted with a reason starting \"disk_low: \", got %s: %q", fin.Status, fin.Reason)
	}

	// 64 MiB tmpfs, floors 16M and (by default) 32M: the 36 MiB ballast
	// leaves under 28 MiB free, between the two.
	f, res := nsPDiskRun(t, "--min-free-disk", "16M")
	run := f.onlyRun()
	ballast := nsPOneRec(t, f, res, "sh", "1.a", "ballast")
	if ballast.Code != 0 {
		t.Fatalf("infra: the ballast was not written: %s", ballast.Out)
	}
	release := nsPOneRec(t, f, res, "sh", "1.a", "release")
	zEnd := nsPOneRec(t, f, res, "end", "1.z", "")
	if zEnd.TMS >= release.TMS || zEnd.TMS <= ballast.TMS {
		t.Fatalf("infra: 1.z's worker must end while the ballast is there (ballast at %d, 1.z ended at %d, ballast removed at %d)", ballast.TMS, zEnd.TMS, release.TMS)
	}
	starts := nsPRecs(f.fake, "start", "2.b", "")
	if len(starts) == 0 {
		t.Fatalf("infra: 2.b never started; gosplan run: %s", res)
	}
	if early := release.TMS - starts[0].TMS; early > 0 {
		nsFail(t, "NS-DISK-SOFT", "2.b's worker started %d ms before the ballast was removed, while free space was under the soft floor (twice --min-free-disk 16M; df after the ballast: %s): under the soft floor nothing new starts",
			early, strings.TrimSpace(ballast.Out[strings.LastIndex(strings.TrimSpace(ballast.Out), "\n")+1:]))
	}
	if res.code != 0 {
		nsFail(t, "NS-DISK-SOFT", "the run must go on by itself once the space is back and complete (exit 0), got %s", res)
	}
	if fin := nsPLastFinished(t, f.state, run, "disk park"); strings.Contains(fin.Reason, "disk_low") || fin.Status != "complete" {
		nsFail(t, "NS-DISK-SOFT", "run_finished: want complete, got %s: %q", fin.Status, fin.Reason)
	}
	for _, id := range []string{"1.a", "1.z", "2.b"} {
		if a := nsPAttempts(t, f, run, id); len(a) != 1 || a[0] != "exited" {
			nsFail(t, "NS-DISK-SOFT", "%s: want exactly one attempt with outcome exited (a park kills nothing and charges nothing), got %v", id, a)
		}
	}
	all := nsParks(t, f.state, run, "disk")
	bs, es := nsPParksIn(all, "begin"), nsPParksIn(all, "end")
	if len(bs) != 1 || len(es) != 1 || es[0].Seq < bs[0].Seq {
		nsFail(t, "NS-DISK-SOFT", "want one `park` begin of kind disk and its end, got %s", nsPParkSummary(all))
	}
	// The spec gives no format for a disk park's reason; the most literal
	// reading of "names the soft floor" is the flag's name, as the disk_low
	// halt names "(--min-free-disk)".
	if bs[0].Task != "" || !strings.Contains(bs[0].Reason, "--disk-soft-floor") || bs[0].RecheckSeconds <= 0 {
		nsFail(t, "NS-DISK-SOFT", "the disk park's begin must be run-level, name --disk-soft-floor in its reason and have recheck_seconds > 0, got %s", nsPParkSummary(bs))
	}
	bt, et := nsPTime(t, "park begin", bs[0].TS).UnixMilli(), nsPTime(t, "park end", es[0].TS).UnixMilli()
	if bt < ballast.TMS-1000 || bt > release.TMS || et < release.TMS-1000 {
		nsFail(t, "NS-DISK-SOFT", "the disk park must begin while the ballast is there (%d..%d ms) and end after it was removed, got begin %d, end %d", ballast.TMS, release.TMS, bt, et)
	}
	// Events of 1.z around the park: its exit was recorded while parked, and
	// its verify (a start) waited for the park's end.
	var zResult, zVerdict int64
	for _, ev := range readEvents(t, nsEventsPath(f.state, run)) {
		if ev.Task == "1.z" && ev.Type == "attempt_result" && zResult == 0 {
			zResult = ev.Seq
		}
		if ev.Task == "1.z" && ev.Type == "verdict" && zVerdict == 0 {
			zVerdict = ev.Seq
		}
	}
	if zResult == 0 || zVerdict == 0 {
		t.Fatalf("infra: 1.z has no attempt_result or no verdict event in run %s", run)
	}
	if zResult < bs[0].Seq || zResult > es[0].Seq {
		nsFail(t, "NS-DISK-SOFT", "1.z's worker ended while the run was parked on disk, but its attempt_result (seq %d) is not between the park's begin (seq %d) and end (seq %d): a parked run still records exits", zResult, bs[0].Seq, es[0].Seq)
	}
	if zVerdict < es[0].Seq {
		nsFail(t, "NS-DISK-SOFT", "1.z's verdict (seq %d) was recorded before the disk park ended (seq %d): a verify was started under the soft floor", zVerdict, es[0].Seq)
	}
}

// ---------- NS-INFRA-BACKOFF ----------

// nsPBackoff is min(base * 2^(k-1), cap), the backoff of the k-th
// consecutive failure (spec §3.6).
func nsPBackoff(base, cap time.Duration, k int) time.Duration {
	d := base
	for i := 1; i < k && d < cap; i++ {
		d *= 2
	}
	if d > cap {
		d = cap
	}
	return d
}

// nsPCheckBackoffParks checks that the begins of kind are one per failure
// (k = 1..n, in order), each run-level with an until of its begin's time
// plus the k-th backoff (one second of slack for the two clocks), and that
// each has an end.
func nsPCheckBackoffParks(t *testing.T, clause, kind string, all []nsPark, n int, base, cap time.Duration) {
	t.Helper()
	bs, es := nsPParksIn(all, "begin"), nsPParksIn(all, "end")
	if len(bs) != n || len(es) != n {
		nsFail(t, clause, "want one `park` begin of kind %s per failure before the budget (%d) and an end for each, got %s", kind, n, nsPParkSummary(all))
	}
	for k, b := range bs {
		if b.Task != "" || b.Until == "" || b.Reason == "" {
			nsFail(t, clause, "the %s park of failure %d must be run-level with a reason and an until, got %s", kind, k+1, nsPParkSummary([]nsPark{b}))
		}
		want := nsPTime(t, "park begin", b.TS).Add(nsPBackoff(base, cap, k+1))
		if got := nsPTime(t, "park until", b.Until); got.Sub(want).Abs() > time.Second {
			nsFail(t, clause, "the %s park of failure %d: until %s, want its begin %s plus min(%s * 2^%d, %s)", kind, k+1, b.Until, b.TS, base, k, cap)
		}
	}
}

// TestStaminaInfraBackoff: each consecutive infrastructure failure (here a
// worker that cannot be started) before --infra-budget parks worker starts
// for min(base * 2^(k-1), cap), recorded as an `infrastructure` park with
// its until, so a launcher that comes back is used and the task passes;
// the failure that reaches the budget halts with today's reason, and only
// after the backoffs.
// Clause: OPERATION_STAMINA/spec.md#NS-INFRA-BACKOFF
func TestStaminaInfraBackoff(t *testing.T) {
	const clause = "NS-INFRA-BACKOFF"
	f := newRunFix(t, "1.a", nil)
	dir := t.TempDir()
	link := filepath.Join(dir, "claude")
	if err := os.Symlink(filepath.Join(dir, "not-there-yet"), link); err != nil {
		t.Fatal(err)
	}
	// Backoffs 2s, 4s, 4s, ...: failures at about 0, 2 and 6 seconds, and a
	// launch at about 10 seconds that finds the launcher. Today's retries
	// (--retry-base 1s, refunded) spend --max-attempts 5 in about 5 seconds,
	// before the launcher comes back.
	base, cap := 2*time.Second, 4*time.Second
	p := nsPStart(t, f, "--claude", link, "--skip-preflight", "--max-attempts", "5",
		"--infra-backoff-base", "2s", "--infra-backoff-cap", "4s")
	run := nsPNewRun(t, f, p)
	failed := func() bool {
		return sql(t, f.db(), "SELECT count(*) FROM attempts WHERE run_id = '"+run+"' AND outcome = 'start_failed'") != "0"
	}
	if !nsPWait(60*time.Second, p, failed) {
		t.Fatalf("infra: no start_failed attempt with a dangling --claude symlink within 60s:\n%s", nsPOutput(p))
	}
	nsPWait(8*time.Second, p, func() bool { return false })
	tmp := filepath.Join(dir, "claude.new")
	if err := os.Symlink(fakeClaude, tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, link); err != nil {
		t.Fatal(err)
	}
	res := p.wait(3 * time.Minute)
	if res.timedOut {
		t.Fatalf("infra: gosplan run did not end within 3 minutes: %s", res)
	}
	outs := nsPAttempts(t, f, run, "1.a")
	if len(outs) == 0 || outs[0] != "start_failed" {
		t.Fatalf("infra: a dangling --claude symlink must be recorded as start_failed attempts, got %v: %s", outs, res)
	}
	if res.code != 0 {
		fin := nsPLastFinished(t, f.state, run, "infrastructure backoff")
		nsFail(t, clause, "the launcher came back 8s after the first failed launch; with --infra-backoff-base 2s the failures must back off and the run complete (exit 0), got exit %d (%s: %q) after %d attempt(s) %v",
			res.code, fin.Status, fin.Reason, len(outs), outs)
	}
	nf := 0
	for _, o := range outs {
		if o == "start_failed" {
			nf++
		}
	}
	if nf < 1 || nf > 4 || outs[len(outs)-1] != "exited" {
		nsFail(t, clause, "want between 1 and 4 start_failed attempts, then one that ran, got %v", outs)
	}
	r, _ := f.status("--run", run)
	if x := r.task(t, "1.a"); r.Status != "complete" || x.Status != "passed" {
		nsFail(t, clause, "want the run complete and 1.a passed, got run %s, 1.a %s", r.Status, x.Status)
	}
	nsPCheckBackoffParks(t, clause, "infrastructure", nsParks(t, f.state, run, "infrastructure"), nf, base, cap)

	// The budget: never repointed, the third failure in a row halts, after
	// two backoffs of a second each.
	g := newRunFix(t, "1.a", nil)
	gone := filepath.Join(t.TempDir(), "claude")
	if err := os.Symlink(filepath.Join(t.TempDir(), "never"), gone); err != nil {
		t.Fatal(err)
	}
	gres := g.runNR("--claude", gone, "--skip-preflight", "--max-attempts", "9", "--infra-budget", "3",
		"--infra-backoff-base", "1s", "--infra-backoff-cap", "1s")
	grun := g.onlyRun()
	fin := nsPLastFinished(t, g.state, grun, "infrastructure budget")
	const prefix = "infrastructure: 3 infrastructure failures in a row"
	if gres.code != 1 || fin.Status != "halted" || !strings.HasPrefix(fin.Reason, prefix) {
		nsFail(t, clause, "with --infra-budget 3 the third failed launch in a row must halt (exit 1) with a reason starting %q, got exit %d, %s: %q", prefix, gres.code, fin.Status, fin.Reason)
	}
	if outs := nsPAttempts(t, g, grun, "1.a"); len(outs) != 3 {
		nsFail(t, clause, "the budget run: want exactly 3 start_failed attempts before the halt, got %v", outs)
	}
	var first time.Time
	for _, ev := range readEvents(t, nsEventsPath(g.state, grun)) {
		if ev.Type == "attempt_result" && ev.Task == "1.a" {
			first = nsPTime(t, "attempt_result", ev.TS)
			break
		}
	}
	if first.IsZero() {
		t.Fatalf("infra: the budget run has no attempt_result event")
	}
	// Two parks of exactly one second each lie between the first failure and
	// the third; 50 ms of slack for two event clocks.
	if gap := nsPTime(t, "run_finished", fin.TS).Sub(first); gap < 1950*time.Millisecond {
		nsFail(t, clause, "the halt came %s after the first failure; two backoffs of 1s (--infra-backoff-base 1s) lie before the third failure", gap)
	}
	nsPCheckBackoffParks(t, clause, "infrastructure", nsParks(t, g.state, grun, "infrastructure"), 2, time.Second, time.Second)
}

// ---------- NS-VERIFIER-BACKOFF ----------

// TestStaminaVerifierBackoff: a could-not-verify result (a --gosplan-bin
// wrapper whose `verify` exits 2 once) parks verify and gate starts for the
// backoff instead of the fixed 30 s retry delay, as a recorded `verifier`
// park; the task is verified again after it and passes on its one attempt;
// the park does not delay a worker start.
// Clause: OPERATION_STAMINA/spec.md#NS-VERIFIER-BACKOFF
func TestStaminaVerifierBackoff(t *testing.T) {
	const clause = "NS-VERIFIER-BACKOFF"
	// 1.a commits at once and its first verify is the one that cannot
	// verify. 1.b's first attempt exits 3 at once, so its retry (--retry-base
	// 1s) is a worker start about a second later, inside the park: the
	// backoff base is 4s (not 1s) so that the two are well apart.
	f := newRunFix(t, "1.a || 1.b", nil)
	f.scenario(map[string][]map[string]any{"1.b.1": {{"op": "exit", "code": 3}}})
	dir := t.TempDir()
	w := filepath.Join(dir, "gosplan-wrapper")
	log := filepath.Join(dir, "verify.log")
	script := "#!/bin/sh\nif [ \"$1\" = verify ]; then\n" +
		"  echo \"verify $(date +%s%N) $*\" >> " + nsPShQuote(log) + "\n" +
		"  if mkdir " + nsPShQuote(filepath.Join(dir, "failed-once")) + " 2>/dev/null; then exit 2; fi\n" +
		"fi\nexec " + nsPShQuote(nrBin) + " \"$@\"\n"
	if err := os.WriteFile(w, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	base := 4 * time.Second
	res := f.runNR("--gosplan-bin", w, "--infra-backoff-base", "4s")
	if res.timedOut {
		t.Fatalf("infra: gosplan run did not end: %s", res)
	}
	run := f.onlyRun()
	// The verify starts of each task, from the wrapper's log.
	starts := map[string][]time.Time{}
	var order []string
	for _, l := range strings.Split(strings.TrimSpace(readFile(t, log)), "\n") {
		fs := strings.Fields(l)
		if len(fs) < 2 {
			t.Fatalf("infra: verify log line %q", l)
		}
		ns, err := strconv.ParseInt(fs[1], 10, 64)
		if err != nil {
			t.Fatalf("infra: verify log line %q: %v", l, err)
		}
		task := ""
		for i := range fs {
			if fs[i] == "--task" && i+1 < len(fs) {
				task = fs[i+1]
			}
		}
		starts[task] = append(starts[task], time.Unix(0, ns))
		order = append(order, task)
	}
	if len(order) == 0 || order[0] != "1.a" || len(starts["1.a"]) < 2 {
		t.Fatalf("infra: want 1.a's verify first (the one that cannot verify) and verified again after it, got verify order %v", order)
	}
	parks := nsParks(t, f.state, run, "verifier")
	bs, es := nsPParksIn(parks, "begin"), nsPParksIn(parks, "end")
	if len(bs) == 0 {
		nsFail(t, clause, "a could-not-verify result (the verify process exited 2) began no `park` of kind verifier (exit %d; park events: %s)",
			res.code, nsPParkSummary(nsParks(t, f.state, run, "")))
	}
	if res.code != 0 {
		nsFail(t, clause, "the run must complete (exit 0) after the verifier park, got %s", res)
	}
	nsPCheckBackoffParks(t, clause, "verifier", parks, 1, base, 5*time.Minute)
	until := nsPTime(t, "park until", bs[0].Until)
	if es[0].Seq < bs[0].Seq || nsPTime(t, "park end", es[0].TS).Before(until.Add(-500*time.Millisecond)) {
		nsFail(t, clause, "the verifier park must end at its until %s, got %s", bs[0].Until, nsPParkSummary(parks))
	}
	if gap := starts["1.a"][1].Sub(starts["1.a"][0]); gap >= 15*time.Second {
		nsFail(t, clause, "1.a was verified again %s after it could not be verified; the wait is the backoff (--infra-backoff-base 4s), not the fixed 30s", gap)
	}
	// The park stops verify starts: 1.b's verify waited for it.
	if bv := starts["1.b"]; len(bv) == 0 || bv[0].Before(until.Add(-500*time.Millisecond)) {
		nsFail(t, clause, "1.b's verify must not start while the verifier park is open (until %s), got verify starts %v", bs[0].Until, bv)
	}
	r, _ := f.status("--run", run)
	if x := r.task(t, "1.a"); x.Status != "passed" || len(x.Attempts) != 1 {
		nsFail(t, clause, "1.a: want passed on its one attempt, got %s with %d attempt(s)", x.Status, len(x.Attempts))
	}
	// One could-not-verify, counted once: 1.a was verified exactly twice (the
	// wrapper's log). Not tasks.verify_errors, which a pass resets to 0 (the
	// per-task count is unchanged, §3.6), and not a `verdict` event: those are
	// written by the `gosplan verify` process, which the wrapper did not run
	// for the could-not-verify.
	if n := len(starts["1.a"]); n != 2 {
		nsFail(t, clause, "1.a: want exactly two verifies (the one that could not verify, then the one that passed), got %d", n)
	}
	// A verifier park does not delay a worker: 1.b's retry started inside it.
	retry := nsPRecs(f.fake, "start", "1.b", "")
	if len(retry) < 2 {
		t.Fatalf("infra: 1.b was not retried after its first attempt exited 3: %v", retry)
	}
	if ms := retry[1].TMS; ms >= until.UnixMilli() {
		nsFail(t, clause, "1.b's retry started at %d ms, not before the verifier park's until %d ms: the park delayed a worker start", ms, until.UnixMilli())
	}
}

// ---------- NS-ABORT-SWEEP ----------

// TestStaminaAbortSweep: after abort (SIGINT) has killed the live process
// groups, the run's processes that still hold one of its attempt nonces
// (here a worker's child in a session of its own) are swept; a process
// holding another run's nonce is not touched.
// Clause: OPERATION_STAMINA/spec.md#NS-ABORT-SWEEP
func TestStaminaAbortSweep(t *testing.T) {
	const clause = "NS-ABORT-SWEEP"
	f := newRunFix(t, "1.a", nil)
	pidFile := filepath.Join(f.fake, "detached.pid")
	f.scenario(map[string][]map[string]any{"1.a": {
		shStep("detach", "setsid sh -c \"echo \\$\\$ > '"+pidFile+"'; exec sleep 600\" </dev/null >/dev/null 2>&1 &\n"+
			"i=0; while [ ! -s '"+pidFile+"' ] && [ $i -lt 100 ]; do sleep 0.1; i=$((i+1)); done; cat '"+pidFile+"'"),
		{"op": "sleep", "seconds": 300, "heartbeat": true},
	}})
	// A decoy holding another run's nonce, started by the test.
	decoy := exec.Command("sleep", "600")
	decoy.Env = append(os.Environ(), "GOSPLAN_ATTEMPT_NONCE=20000101-000000-dec0.0123456789abcdef")
	decoy.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := decoy.Start(); err != nil {
		t.Fatal(err)
	}
	decoyDone := make(chan struct{})
	go func() { _ = decoy.Wait(); close(decoyDone) }()
	t.Cleanup(func() { _ = decoy.Process.Kill(); <-decoyDone })

	p := nsPStart(t, f)
	run := nsPNewRun(t, f, p)
	var rec nsPRec
	if !nsPWait(60*time.Second, p, func() bool {
		rs := nsPRecs(f.fake, "sh", "1.a", "detach")
		if len(rs) > 0 {
			rec = rs[0]
		}
		return len(rs) > 0
	}) {
		t.Fatalf("infra: the worker never ran its detach step")
	}
	pid, err := strconv.Atoi(strings.TrimSpace(rec.Out))
	if err != nil || !pidAlive(pid) {
		t.Fatalf("infra: the detached sleeper is not running (output %q)", rec.Out)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	env, _ := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if !strings.Contains("\x00"+string(env), "\x00GOSPLAN_ATTEMPT_NONCE="+run+".") {
		t.Fatalf("infra: the detached sleeper does not hold this run's attempt nonce (GOSPLAN_ATTEMPT_NONCE=%s.*)", run)
	}
	if err := p.cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	res := p.wait(90 * time.Second)
	if res.timedOut || res.code != 2 {
		t.Fatalf("infra: SIGINT must abort the run (exit 2), got %s", res)
	}
	if !eventually(20*time.Second, func() bool { return !pidAlive(pid) }) {
		nsFail(t, clause, "a process holding this run's attempt nonce (a worker's child in its own session, pid %d) was still alive 20s after the run aborted: abort does not sweep the run's nonce holders", pid)
	}
	if !pidAlive(decoy.Process.Pid) {
		nsFail(t, clause, "the abort sweep killed a process holding another run's nonce (pid %d): only this run's prefix %s. may be swept", decoy.Process.Pid, run)
	}
}

// ---------- NS-VERIFY-SLOTS ----------

// nsPSlotsRun runs three independent tasks whose gate sleeps 2 seconds and
// logs each run, with --mem-reserve 1 (so that memory never refuses a start
// on a small host and only the slots are seen), and returns the gate runs.
// The tip gate's run is one of them (the tree with all three files).
func nsPSlotsRun(t *testing.T, what string, flags ...string) (*runFix, []nsPGateRun) {
	t.Helper()
	f := newRunFix(t, "1.a || 1.b || 1.c", nil)
	nsPGateScript(t, f, "sleep 2")
	mustExit(t, "infra: "+what, f.runNR(append([]string{"--mem-reserve", "1"}, flags...)...), 0)
	runs := nsPGateRuns(t, f, 0)
	nsPMustGateRuns(t, what, runs, 4)
	tip := false
	for _, g := range runs {
		tip = tip || g.Files == "fake-1.a.txt fake-1.b.txt fake-1.c.txt"
	}
	if !tip {
		t.Fatalf("infra: %s: no tip gate run (a run on the tree with all three files) in the gate log: %v", what, runs)
	}
	return f, runs
}

// TestStaminaVerifySlots: --verify-slots bounds the verifies and gate runs
// in flight together, the tip gate's run included (default 1: none
// overlap; 2: at most two); a task whose worker has exited and whose
// verify waits for a slot holds no --max-parallel slot, so another worker
// starts meanwhile.
// Clause: OPERATION_STAMINA/spec.md#NS-VERIFY-SLOTS
func TestStaminaVerifySlots(t *testing.T) {
	const clause = "NS-VERIFY-SLOTS"
	_, runs := nsPSlotsRun(t, "three tasks, the default --verify-slots")
	if n := nsPMaxOverlap(runs); n != 1 {
		nsFail(t, clause, "with the default --verify-slots 1, %d gate runs (verifies and the tip gate) were in flight at once: %v", n, runs)
	}
	_, runs = nsPSlotsRun(t, "three tasks, --verify-slots 2", "--verify-slots", "2")
	if n := nsPMaxOverlap(runs); n > 2 {
		nsFail(t, clause, "with --verify-slots 2, %d gate runs were in flight at once: %v", n, runs)
	}
	// Two worker slots: 1.a and 1.b commit at once, one verify runs, the
	// other waits for the slot without holding a worker slot, so the third
	// worker starts before the second gate run.
	f, runs := nsPSlotsRun(t, "three tasks, --max-parallel 2", "--max-parallel", "2")
	if n := nsPMaxOverlap(runs); n != 1 {
		nsFail(t, clause, "with --max-parallel 2 and the default --verify-slots 1, %d gate runs were in flight at once: %v", n, runs)
	}
	starts := nsPRecs(f.fake, "start", "", "")
	if len(starts) != 3 {
		t.Fatalf("infra: want three worker starts, got %v", starts)
	}
	third := starts[2]
	if second := runs[1].Start / int64(time.Millisecond); third.TMS >= second {
		nsFail(t, clause, "with --max-parallel 2 the third worker (%s) started at %d ms, not before the second gate run (%d ms): a task waiting for a verify slot held a worker slot", third.Task, third.TMS, second)
	}
}

// ---------- NS-MEM-FIRST-ALONE ----------

// TestStaminaFirstVerifyAlone: a verify whose gate has no recorded peak
// runs alone (no other verify or gate run in flight), whatever
// --verify-slots allows: the first gate run of a fresh state dir overlaps
// none. Once the history has the gate, verifies run together when slots
// and memory allow.
// Clause: OPERATION_STAMINA/spec.md#NS-MEM-FIRST-ALONE
func TestStaminaFirstVerifyAlone(t *testing.T) {
	const clause = "NS-MEM-FIRST-ALONE"
	flags := []string{"--verify-slots", "3", "--mem-reserve", "1"}
	f := newRunFix(t, "1.a || 1.b || 1.c", nil)
	nsPGateScript(t, f, "sleep 2")
	mustExit(t, "infra: first run on a fresh state dir", f.runNR(flags...), 0)
	run1 := f.onlyRun()
	runs := nsPGateRuns(t, f, 0)
	nsPMustGateRuns(t, "first run", runs, 4)
	var with []nsPGateRun
	for _, g := range runs[1:] {
		if nsPOverlap(runs[0], g) {
			with = append(with, g)
		}
	}
	if len(with) > 0 {
		nsFail(t, clause, "the first gate run of a fresh state dir (%v, no recorded peak) overlapped %d other gate run(s) %v: with no history a verify runs alone", runs[0], len(with), with)
	}
	// A second run on the same state dir: a new spec, the same gate command
	// (the verify cache is off without the sandbox, so the gate runs again).
	skip := nsPGateLines(f)
	f.spec = makeSpec(t, "2.a || 2.b || 2.c", nil)
	mustExit(t, "infra: second run on the same state dir", f.runNR(flags...), 0)
	tcOtherRun(t, f, run1)
	runs2 := nsPGateRuns(t, f, skip)
	nsPMustGateRuns(t, "second run", runs2, 4)
	if n := nsPMaxOverlap(runs2); n < 2 {
		nsFail(t, clause, "the second run (the gate has recorded peaks, --verify-slots 3, --mem-reserve 1) ran no two gate runs together: %v", runs2)
	}
}

// ---------- NS-MEM-ADMIT, NS-OVERLOAD-PARK ----------

// nsPMemGate holds about 64 MiB in the gate's shell for a second.
const nsPMemGate = "x=$(head -c 67108864 /dev/zero | tr -c a a); sleep 1"

// nsPMeminfo writes a /proc/meminfo stand-in saying MemAvailable is availKB
// kB. The fields have a fixed width, so a rewrite is one write over the same
// bytes of the same inode (the file is bound into a running namespace, and
// a reader never sees it truncated).
func nsPMeminfo(t *testing.T, path string, availKB int64) {
	t.Helper()
	const totalKB = 134217728
	s := fmt.Sprintf("MemTotal:       %12d kB\nMemFree:        %12d kB\nMemAvailable:   %12d kB\nBuffers:        %12d kB\nCached:         %12d kB\nSwapTotal:      %12d kB\nSwapFree:       %12d kB\n",
		totalKB, availKB, availKB, 0, 0, 0, 0)
	fh, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if _, err := fh.WriteAt([]byte(s), 0); err != nil {
		t.Fatal(err)
	}
}

// nsPAdmissionCheck checks every line of an admission.jsonl: the schema,
// the numbers, and that outstanding and the decision are the spec's formula
// applied to the line's own numbers. It returns the lines.
func nsPAdmissionCheck(t *testing.T, clause, path string) []map[string]any {
	t.Helper()
	lines := nsJSONL(t, path)
	for i, m := range lines {
		if miss := keysMissing(m, "schema", "ts", "kind", "task", "need_bytes", "need_known", "mem_available", "base_available", "in_flight_need", "outstanding", "reserve", "quantile", "decision", "why"); len(miss) > 0 || nsStr(m, "schema") != "gosplan.admission/v1" {
			nsFail(t, clause, "%s line %d: want schema gosplan.admission/v1 with every key of §3.8, missing %v: %v", path, i+1, miss, m)
		}
		num := func(k string) float64 {
			v, ok := nsPNum(m, k)
			if !ok {
				nsFail(t, clause, "%s line %d: %s = %v, want a number", path, i+1, k, m[k])
			}
			return v
		}
		need, avail, base, inflight, out, reserve := num("need_bytes"), num("mem_available"), num("base_available"), num("in_flight_need"), num("outstanding"), num("reserve")
		if want := math.Max(0, inflight-math.Max(0, base-avail)); out != want {
			nsFail(t, clause, "%s line %d: outstanding = %v, want max(0, in_flight_need - max(0, base_available - mem_available)) = %v: %v", path, i+1, out, want, m)
		}
		want := "wait"
		if avail-out >= need+reserve {
			want = "admit"
		}
		if d := nsStr(m, "decision"); d != want {
			nsFail(t, clause, "%s line %d: decision %q, but mem_available - outstanding >= need_bytes + reserve says %q: %v", path, i+1, d, want, m)
		}
		if k := nsStr(m, "kind"); k != "worker" && k != "verify" && k != "gate" {
			nsFail(t, clause, "%s line %d: kind %q, want worker, verify or gate", path, i+1, k)
		}
	}
	return lines
}

// TestStaminaMemAdmission: a verify is started only when MemAvailable minus
// what the starts in flight still reserve covers its need (the quantile of
// its gate's recorded peaks) plus --mem-reserve; refused, it waits as a
// run-level `memory` park, which `status` shows, and starts by itself when
// memory comes back. Every decision that changes is a line of
// admission.jsonl that follows from its own numbers. While the memory park
// is open no task is stuck: the run is not halted no_progress though
// --progress-timeout passes.
// Clause: OPERATION_STAMINA/spec.md#NS-MEM-ADMIT
// Clause: OPERATION_STAMINA/spec.md#NS-OVERLOAD-PARK
func TestStaminaMemAdmission(t *testing.T) {
	const clause, overload = "NS-MEM-ADMIT", "NS-OVERLOAD-PARK"
	const plenty, scarce = 64 << 20, 16 << 10 // kB: 64 GiB, 16 MiB
	f := newRunFix(t, "1.a", nil)
	nsPGateScript(t, f, nsPMemGate)
	mem := filepath.Join(t.TempDir(), "meminfo")
	nsPMeminfo(t, mem, plenty)
	outer := nsPOuterBwrap(t, "--ro-bind", mem, "/proc/meminfo")
	// Control: the lever. Inside the outer bwrap /proc/meminfo is the file,
	// and a rewrite from outside is seen inside.
	for _, kb := range []int64{plenty, scarce} {
		nsPMeminfo(t, mem, kb)
		c := run(t, time.Minute, f.project, nil, append(outer, "grep", "^MemAvailable:", "/proc/meminfo")...)
		if c.code != 0 || !strings.Contains(c.stdout, fmt.Sprintf(" %d kB", kb)) {
			t.Fatalf("control: /proc/meminfo inside the outer bwrap does not say MemAvailable %d kB: %s", kb, c)
		}
	}
	// Run 1, memory plentiful: records the gate's peak in the history.
	nsPMeminfo(t, mem, plenty)
	argv := func(flags ...string) []string {
		return append(append([]string{}, outer...), append([]string{nrBin}, f.args(append([]string{"--mem-reserve", "1"}, flags...)...)...)...)
	}
	mustExit(t, "infra: run 1 (MemAvailable 64 GiB)", run(t, 3*time.Minute, f.project, f.env(), argv()...), 0)
	run1 := f.onlyRun()

	// Run 2, MemAvailable 16 MiB: the worker (need 0) runs, the verify of a
	// gate whose recorded peak is about 64 MiB must wait.
	nsPMeminfo(t, mem, scarce)
	ledgerSkip, gateSkip := len(nsPLedger(f.fake)), nsPGateLines(f)
	p := nsPStartArgv(t, f, argv("--progress-timeout", "4s")...)
	run2 := nsPNewRun(t, f, p, run1)
	var end nsPRec
	if !nsPWait(60*time.Second, p, func() bool {
		for _, r := range nsPLedger(f.fake)[ledgerSkip:] {
			if r.Event == "end" && r.Task == "1.a" {
				end = r
				return true
			}
		}
		return false
	}) {
		t.Fatalf("infra: 1.a's worker did not run in run 2 (MemAvailable 16 MiB; a worker's need is 0)")
	}
	watch := time.UnixMilli(end.TMS).Add(12 * time.Second)
	nsPWait(time.Until(watch), nil, func() bool { return len(nsPGateRuns(t, f, gateSkip)) > 0 })
	if g := nsPGateRuns(t, f, gateSkip); len(g) > 0 {
		nsFail(t, clause, "with MemAvailable 16 MiB, --mem-reserve 1 and the gate's recorded peak about 64 MiB, run 2 started the gate %d ms after 1.a's worker ended: a verify must wait while mem_available - outstanding < need + reserve",
			g[0].Start/int64(time.Millisecond)-end.TMS)
	}
	begins := nsPLiveParks(f.state, run2, "memory", "begin")
	if len(begins) == 0 {
		nsFail(t, clause, "the refused verify began no `park` of kind memory (park events: %s)", nsPParkSummary(nsPLiveParks(f.state, run2, "", "")))
	}
	if b := begins[0]; b.Task != "" || b.Reason == "" || b.RecheckSeconds <= 0 {
		nsFail(t, clause, "the memory park must be run-level with the numbers as its reason and recheck_seconds > 0 (the poll), got %s", nsPParkSummary(begins))
	}
	if nsPExited(p) {
		nsFail(t, overload, "the run ended (exit %d) while its verify waited for memory:\n%s", p.cmd.ProcessState.ExitCode(), nsPOutput(p))
	}
	if s := nsPRunStatus(t, f, run2); s != "running" {
		nsFail(t, overload, "run 2 is %s 12s after its verify began to wait for memory (--progress-timeout 4s), want running: a start admission refuses is not stuck", s)
	}
	text := nsPStatusText(t, f, run2)
	if _, ok := nsPLine(text, "parked: memory: "); !ok {
		nsFail(t, clause, "`gosplan status` of the run waiting for memory has no line starting \"parked: memory: \":\n%s", text)
	}

	// Memory comes back: the verify starts by itself.
	nsPMeminfo(t, mem, plenty)
	res := p.wait(3 * time.Minute)
	if res.timedOut || res.code != 0 {
		nsFail(t, clause, "after MemAvailable came back to 64 GiB the run must complete (exit 0), got %s", res)
	}
	if fin := nsPLastFinished(t, f.state, run2, "run 2"); strings.HasPrefix(fin.Reason, "no_progress") {
		nsFail(t, overload, "run 2 finished %s: %q", fin.Status, fin.Reason)
	}
	all := nsParks(t, f.state, run2, "memory")
	if bs, es := nsPParksIn(all, "begin"), nsPParksIn(all, "end"); len(bs) == 0 || len(es) == 0 || es[len(es)-1].Seq < bs[len(bs)-1].Seq {
		nsFail(t, clause, "want the memory park begun and ended (an end after the last begin), got %s", nsPParkSummary(all))
	}
	if a := nsPAttempts(t, f, run2, "1.a"); len(a) != 1 {
		nsFail(t, clause, "1.a: want exactly one attempt in run 2 (a park charges none), got %v", a)
	}
	lines := nsPAdmissionCheck(t, clause, filepath.Join(f.state, "runs", run2, "admission.jsonl"))
	var seq []string
	var wait map[string]any
	for _, m := range lines {
		if nsStr(m, "kind") == "verify" && nsStr(m, "task") == "1.a" {
			seq = append(seq, nsStr(m, "decision"))
			if wait == nil && nsStr(m, "decision") == "wait" {
				wait = m
			}
		}
	}
	if len(seq) < 2 || seq[0] != "wait" || seq[len(seq)-1] != "admit" {
		nsFail(t, clause, "admission.jsonl of run 2: want for kind verify, task 1.a a line with decision wait, then one with admit, got %v", seq)
	}
	// mem_available is in bytes: the formula compares it with need_bytes.
	if v, _ := nsPNum(wait, "mem_available"); v != scarce*1024 {
		nsFail(t, clause, "the wait line's mem_available = %v, want %d (16 MiB, what /proc/meminfo said, in bytes)", wait["mem_available"], scarce*1024)
	}
	if v, _ := nsPNum(wait, "need_bytes"); wait["need_known"] != true || v < 48<<20 {
		nsFail(t, clause, "the wait line must have the gate's recorded need (need_known true, need_bytes at least 48 MiB for a gate that holds 64 MiB), got %v", wait)
	}
}

// ---------- NS-SEAM-PEAKS-ADMIT ----------

// nsPHistory returns the peak_bytes of the cmd:test records of the
// project's history whose cmd_sha256 is sum.
func nsPHistory(t *testing.T, state, sum string) []float64 {
	t.Helper()
	var out []float64
	for _, m := range nsJSONL(t, filepath.Join(state, "resources", "peaks.jsonl")) {
		if nsStr(m, "gate") == "cmd:test" && nsStr(m, "cmd_sha256") == sum {
			if v, ok := nsPNum(m, "peak_bytes"); ok {
				out = append(out, v)
			}
		}
	}
	return out
}

// nsPQuantile90 is the nearest-rank 0.9 quantile: element ceil(0.9*n),
// 1-based, of the sorted values (ceil(9n/10) in integers).
func nsPQuantile90(vals []float64) float64 {
	s := append([]float64(nil), vals...)
	sort.Float64s(s)
	return s[(9*len(s)+9)/10-1]
}

// TestStaminaSeamPeaksAdmit: the peaks 1.c records feed 2.a's admission
// across runs. Three runs on one state dir: each run's verify is admitted
// with need_known and a need that is the --mem-quantile (0.9) nearest-rank
// quantile of the gate's records in <state>/resources/peaks.jsonl as they
// were when the run started, and every run adds its own records to it.
// Clause: OPERATION_STAMINA/spec.md#NS-SEAM-PEAKS-ADMIT
func TestStaminaSeamPeaksAdmit(t *testing.T) {
	const clause = "NS-SEAM-PEAKS-ADMIT"
	f := newRunFix(t, "1.a", nil)
	sum := nsPSHA256("sh check.sh") // the fixture's [verify] test
	var known []string
	var hist [][]float64 // hist[i]: the history before run i+1
	runOnce := func(n int) string {
		hist = append(hist, nsPHistory(t, f.state, sum))
		mustExit(t, fmt.Sprintf("infra: run %d", n), f.runNR("--mem-reserve", "1"), 0)
		for _, id := range f.runIDs() {
			if !nsPIn(known, id) {
				known = append(known, id)
				return id
			}
		}
		t.Fatalf("infra: run %d made no run directory", n)
		return ""
	}
	runOnce(1)
	runs := []string{"", runOnce(2), runOnce(3)}
	hist = append(hist, nsPHistory(t, f.state, sum))
	adm := filepath.Join(f.state, "runs", runs[1], "admission.jsonl")
	if _, err := os.Stat(adm); err != nil {
		nsFail(t, clause, "run 2 on a state dir whose run 1 verified 1.a has no admission.jsonl (%v): its verify was not admitted against the recorded peaks", err)
	}
	for i := 1; i <= 2; i++ {
		h := hist[i]
		if len(h) == 0 {
			nsFail(t, clause, "before run %d the history <state>/resources/peaks.jsonl has no cmd:test record of the gate (cmd_sha256 %s)", i+1, sum)
		}
		if len(h) <= len(hist[i-1]) {
			nsFail(t, clause, "run %d added no cmd:test record to the history (%d before, %d after)", i, len(hist[i-1]), len(h))
		}
		lines := nsPAdmissionCheck(t, clause, filepath.Join(f.state, "runs", runs[i], "admission.jsonl"))
		var admit map[string]any
		for _, m := range lines {
			if nsStr(m, "kind") == "verify" && nsStr(m, "task") == "1.a" && nsStr(m, "decision") == "admit" {
				admit = m
			}
		}
		if admit == nil {
			nsFail(t, clause, "run %d's admission.jsonl has no admit line of kind verify for 1.a: %v", i+1, lines)
		}
		want := nsPQuantile90(h)
		if v, _ := nsPNum(admit, "need_bytes"); admit["need_known"] != true || v != want {
			nsFail(t, clause, "run %d's verify of 1.a: want need_known true and need_bytes %v (the 0.9 nearest-rank quantile of the %d cmd:test records in the history before the run: %v), got need_known %v, need_bytes %v",
				i+1, want, len(h), h, admit["need_known"], admit["need_bytes"])
		}
		if q, _ := nsPNum(admit, "quantile"); q != 0.9 {
			nsFail(t, clause, "run %d's verify line: quantile %v, want 0.9 (the --mem-quantile default)", i+1, admit["quantile"])
		}
	}
	if len(hist[3]) <= len(hist[2]) {
		nsFail(t, clause, "run 3 added no cmd:test record to the history (%d before, %d after)", len(hist[2]), len(hist[3]))
	}
}
