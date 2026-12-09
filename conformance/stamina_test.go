// PROTECTED (OPERATION_CONFORMANCE). Max reviews every change to this file
// by hand. Later operations must not edit, weaken, skip or delete any test
// in conformance/ to make it pass: the red tests are the target.
//
// stamina_test.go: RED BY DESIGN. Night shift, OPERATION_STAMINA/spec.md
// (the NS-* clauses): reliability for unattended runs. This file holds the
// helpers the three stamina files share and the clauses of the sandbox and
// the worker's view: verify-only sockets and environment, base gates in the
// verify sandbox, the cache partition keyed on the shim that ran, the /etc
// socket check at each launch, per-task effort, the write scope enforced by
// the mount, the result file's path, the peak memory of every gate command,
// and the docs check. stamina_park_test.go has parks, halts, the abort
// sweep and resource admission; stamina_answer_test.go has notifications,
// answers on a live run and the result file.
//
// Each failure of a clause is reported through nsFail, so its text starts
// with "<clause id> not met": that is what RED.md matches. A failed control
// or precondition is reported with t.Fatalf ("infra: ..." or "control: ...")
// and is never an expected failure. Every test's first failing assertion
// depends only on the feature of the task that owns its clause, so the
// RED.md text holds while the operation's other tasks land.
package conformance

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

func nsFail(t *testing.T, clause, format string, a ...any) {
	t.Helper()
	t.Fatalf(clause+" not met: "+format, a...)
}

// nsPark is one `park` event of a run's events.jsonl (spec §3.0).
type nsPark struct {
	Seq            int64
	TS             string
	Task           string
	Kind           string  `json:"kind"`
	State          string  `json:"state"`
	Reason         string  `json:"reason"`
	Until          string  `json:"until"`
	RecheckSeconds float64 `json:"recheck_seconds"`
	Rule           string  `json:"rule"`
}

// nsEventsPath is the event log of run in state dir.
func nsEventsPath(state, run string) string {
	return filepath.Join(state, "runs", run, "events.jsonl")
}

// nsEventsOf returns the events of type typ in the run's log, in order. A
// log that does not exist yet has none.
func nsEventsOf(t *testing.T, state, run, typ string) []event {
	t.Helper()
	p := nsEventsPath(state, run)
	if _, err := os.Stat(p); err != nil {
		return nil
	}
	var out []event
	for _, ev := range readEvents(t, p) {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

// nsParks returns the run's park events of kind ("" = every kind).
func nsParks(t *testing.T, state, run, kind string) []nsPark {
	t.Helper()
	var out []nsPark
	for _, ev := range nsEventsOf(t, state, run, "park") {
		p := nsPark{Seq: ev.Seq, TS: ev.TS, Task: ev.Task}
		if err := json.Unmarshal(ev.Data, &p); err != nil {
			t.Fatalf("park event seq %d: %v: %s", ev.Seq, err, ev.Data)
		}
		if kind == "" || p.Kind == kind {
			out = append(out, p)
		}
	}
	return out
}

// nsJSONL parses a file of JSON lines into maps. A file that does not exist
// has none.
func nsJSONL(t *testing.T, path string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for n, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("%s line %d is not a JSON object: %v: %s", path, n+1, err, l)
		}
		out = append(out, m)
	}
	return out
}

// nsStr is m[key] as a string ("" when absent or not a string).
func nsStr(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// ---------- helpers of this file (prefix nsS) ----------

// nsSListen listens on the unix socket at path and answers every connection
// with one byte until the test ends.
func nsSListen(t *testing.T, path string) net.Listener {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("infra: listen unix %s: %v", path, err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("x"))
			c.Close()
		}
	}()
	return l
}

// nsSBuildProbe builds conformance/sockprobe into a directory of its own
// (given to the sandbox with --sandbox-ro) and returns the directory and
// the binary.
func nsSBuildProbe(t *testing.T) (dir, bin string) {
	t.Helper()
	dir = t.TempDir()
	bin = filepath.Join(dir, "sockprobe")
	cmd := exec.Command("go", "build", "-o", bin, "./conformance/sockprobe")
	cmd.Dir = moduleRoot
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("infra: build conformance/sockprobe: %v\n%s", err, out)
	}
	return dir, bin
}

// nsSCommit commits everything in the fixture's project and moves masterSHA.
func nsSCommit(t *testing.T, f *runFix, msg string) {
	t.Helper()
	gitc(t, f.project, "add", "-A")
	gitc(t, f.project, "commit", "-q", "-m", msg)
	f.masterSHA = gitc(t, f.project, "rev-parse", "master")
}

// nsSSandboxRecord is <run dir>/sandbox.json.
func nsSSandboxRecord(t *testing.T, f *runFix, run string) map[string]any {
	t.Helper()
	p := filepath.Join(f.state, "runs", run, "sandbox.json")
	var m map[string]any
	if err := json.Unmarshal([]byte(readFile(t, p)), &m); err != nil {
		t.Fatalf("infra: %s: %v", p, err)
	}
	return m
}

// nsSList is v as a list of strings (nil when it is not a JSON array of
// strings).
func nsSList(v any) []string {
	a, ok := v.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, x := range a {
		s, ok := x.(string)
		if !ok {
			return nil
		}
		out = append(out, s)
	}
	return out
}

// nsSRefused asserts a run was refused before anything started: exit 2,
// want on stderr, no worker launched beyond the starts the ledger already
// had, and (fresh, when the state dir had no run yet) no gosplan.db.
func nsSRefused(t *testing.T, clause, what string, f *sbFix, res result, want string, starts int, fresh bool) {
	t.Helper()
	if res.timedOut || res.code != 2 {
		nsFail(t, clause, "%s: want the run refused with exit 2, got %s", what, res)
	}
	if !strings.Contains(res.stderr, want) {
		nsFail(t, clause, "%s: stderr does not say %q:\n%s", what, want, clip(res.stderr))
	}
	if n := len(f.starts("")); n != starts {
		nsFail(t, clause, "%s: a refused run launched %d worker(s)", what, n-starts)
	}
	if _, err := os.Stat(f.db()); fresh && err == nil {
		nsFail(t, clause, "%s: a refused run created %s", what, f.db())
	}
}

// nsSLines is the non-empty lines of s, trimmed.
func nsSLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// ---------- NS-VERIFY-SOCKET, NS-VERIFY-ENV, NS-BASEGATE-SANDBOX (task 0.a) ----------

// TestStaminaVerifySocket: a unix socket given with --sandbox-verify-socket
// is reachable by the sandboxed verify commands and by nothing a worker
// runs; it may be under $XDG_RUNTIME_DIR, where --sandbox-ro still refuses
// it; a path that is not a unix socket refuses the run, and so does the
// flag with --sandbox off.
// Clause: OPERATION_STAMINA/spec.md#NS-VERIFY-SOCKET
func TestStaminaVerifySocket(t *testing.T) {
	icNeed(t, "bwrap")
	const clause = "NS-VERIFY-SOCKET"
	probeDir, probe := nsSBuildProbe(t)
	sockDir := t.TempDir()
	sock := filepath.Join(sockDir, "verify.sock")
	nsSListen(t, sock)
	if res := run(t, time.Minute, probeDir, nil, probe, "dial", sock); res.code != 0 {
		t.Fatalf("infra: sockprobe cannot reach the test's own socket on the host: %s", res)
	}
	// The gate passes only where the socket can be dialled.
	newFix := func() *sbFix {
		return newIcVerifyFixFiles(t, "[verify]\ntest = \"sh check.sh && '"+probe+"' dial '"+sock+"'\"\n",
			func(*sbFix) map[string]string { return nil })
	}
	f := newFix()
	f.scenario(map[string][]map[string]any{"1.a": {
		dialStep("sock", "unix", sock),
		shStep("view", "test -e '"+sock+"' && echo SOCK-SEEN; test -e '"+sockDir+"' && echo DIR-SEEN; true"),
		commitStep,
	}})
	res := f.icRunSB("--sandbox-ro", probeDir, "--sandbox-verify-socket", sock)
	if res.timedOut || res.code != 0 {
		nsFail(t, clause, "with --sandbox-verify-socket the sandboxed verify command must reach the socket and the run exit 0, got %s", res)
	}
	run1 := f.onlyRun()
	if r, _ := f.status(); r.Status != "complete" || r.task(t, "1.a").Status != "passed" {
		nsFail(t, clause, "want a complete run with 1.a passed, got run %q, task %q", r.Status, r.task(t, "1.a").Status)
	}
	// Never in a worker's view: neither the socket nor its directory.
	d, ok := f.dial("sock")
	v, ok2 := f.sh("view")
	if !ok || !ok2 {
		t.Fatalf("infra: the worker never ran its socket probes (dial %v, view %v)", ok, ok2)
	}
	if d.OK {
		nsFail(t, clause, "a sandboxed worker connected to the verify-only socket %s", sock)
	}
	if strings.Contains(v.Out, "SOCK-SEEN") || strings.Contains(v.Out, "DIR-SEEN") {
		nsFail(t, clause, "a sandboxed worker sees the verify-only socket or its directory: %q", v.Out)
	}
	if got := nsSList(nsSSandboxRecord(t, f.runFix, run1)["verify_sockets"]); !slices.Contains(got, sock) {
		nsFail(t, clause, "sandbox.json verify_sockets = %v, want it to hold %s", got, sock)
	}
	// Control: without the flag the same gate cannot reach the socket.
	ctl := newFix()
	if res := ctl.icRunSB("--sandbox-ro", probeDir, "--max-attempts", "1"); res.timedOut || res.code != 1 {
		t.Fatalf("control: without --sandbox-verify-socket the sandboxed gate must fail (exit 1), got %s", res)
	}

	// Refusals: nothing starts. A socket under $XDG_RUNTIME_DIR is what the
	// flag is for, and --sandbox-ro of the same socket stays refused.
	h := newSbFix(t, "1.a")
	xdg := t.TempDir()
	xsock := filepath.Join(xdg, "bus")
	nsSListen(t, xsock)
	env := h.icEnv("XDG_RUNTIME_DIR=" + xdg)
	notSock := t.TempDir()
	writeFile(t, notSock, "file", "x\n")
	if err := os.Symlink(xsock, filepath.Join(notSock, "link")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ what, path string }{
		{"a directory", notSock},
		{"a regular file", filepath.Join(notSock, "file")},
		{"a missing path", filepath.Join(notSock, "missing")},
		{"a symlink to a socket", filepath.Join(notSock, "link")},
	} {
		res := h.icRun(env, h.icFlags("none", "host", "--sandbox-verify-socket", c.path)...)
		nsSRefused(t, clause, "--sandbox-verify-socket of "+c.what, h, res,
			"sandbox unavailable: --sandbox-verify-socket "+c.path+": not a unix socket", 0, true)
	}
	inState := filepath.Join(h.state, "s.sock")
	nsSListen(t, inState)
	nsSRefused(t, clause, "--sandbox-verify-socket of a socket inside the state directory", h,
		h.icRun(env, h.icFlags("none", "host", "--sandbox-verify-socket", inState)...),
		"sandbox unavailable: --sandbox-verify-socket "+inState+": is, contains or is inside the state directory", 0, true)
	nsSRefused(t, clause, "--sandbox-ro of a socket under $XDG_RUNTIME_DIR", h,
		h.icRun(env, h.icFlags("none", "host", "--sandbox-ro", xsock)...),
		"--sandbox-ro "+xsock+": is or is inside", 0, true)
	if res := h.icRun(env, h.icFlags("none", "host", "--sandbox-verify-socket", xsock)...); res.timedOut || res.code != 0 {
		nsFail(t, clause, "--sandbox-verify-socket of a socket under $XDG_RUNTIME_DIR (%s): want the run to start and exit 0, got %s", xsock, res)
	}
	// With the sandbox off the flag refuses the run.
	n := len(h.starts(""))
	nsSRefused(t, clause, "--sandbox off --sandbox-verify-socket", h,
		h.icRun(h.icEnv(), "--sandbox", "off", "--sandbox-verify-socket", sock),
		"gosplan run: --sandbox-verify-socket needs --sandbox on", n, false)
}

// nsSSHA256 is the hex SHA-256 of b.
func nsSSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// TestStaminaVerifyEnv: a variable named with --sandbox-verify-env reaches
// the sandboxed verify commands with gosplan's value and never a worker;
// sandbox.json records the name, and no file under the state dir holds the
// value. A name --sandbox-env refuses is refused, and so is the flag with
// --sandbox off.
// Clause: OPERATION_STAMINA/spec.md#NS-VERIFY-ENV
func TestStaminaVerifyEnv(t *testing.T) {
	icNeed(t, "bwrap", "sha256sum")
	const clause = "NS-VERIFY-ENV"
	val := "ns-verify-" + icRand(t)
	// The gate knows only the value's hash, so the value itself is in no
	// project file (the workspaces under the state dir are clones of it).
	newFix := func() *sbFix {
		return newIcVerifyFixFiles(t, "[verify]\ntest = 'sh check.sh && [ \"$(printf %s \"$NS_VERIFY_VAR\" | sha256sum | cut -c1-64)\" = "+nsSSHA256([]byte(val))+" ]'\n",
			func(*sbFix) map[string]string { return nil })
	}
	f := newFix()
	f.scenario(map[string][]map[string]any{"1.a": {
		shStep("env", `echo "V=[${NS_VERIFY_VAR}]"`),
		{"op": "write_env"},
		commitStep,
	}})
	env := f.icEnv("NS_VERIFY_VAR=" + val)
	res := f.icRun(env, f.icFlags("none", "host", "--sandbox-verify-env", "NS_VERIFY_VAR")...)
	if res.timedOut || res.code != 0 {
		nsFail(t, clause, "with --sandbox-verify-env NS_VERIFY_VAR the sandboxed verify command must see the variable and the run exit 0, got %s", res)
	}
	run1 := f.onlyRun()
	w, ok := f.sh("env")
	if !ok {
		t.Fatalf("infra: the worker never ran its env probe")
	}
	if !strings.Contains(w.Out, "V=[]") {
		nsFail(t, clause, "a sandboxed worker has the verify-only variable: %q", w.Out)
	}
	if b, err := os.ReadFile(filepath.Join(f.fake, "env-1.a-1.txt")); err != nil || bytes.Contains(b, []byte("NS_VERIFY_VAR")) || bytes.Contains(b, []byte(val)) {
		nsFail(t, clause, "the worker's environment holds the verify-only variable (read: %v):\n%s", err, b)
	}
	if got := nsSList(nsSSandboxRecord(t, f.runFix, run1)["verify_env"]); !slices.Contains(got, "NS_VERIFY_VAR") {
		nsFail(t, clause, "sandbox.json verify_env = %v, want it to hold NS_VERIFY_VAR", got)
	}
	// Names, never values: the value is in no file under the state dir.
	err := filepath.WalkDir(f.state, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if b, rerr := os.ReadFile(p); rerr == nil && bytes.Contains(b, []byte(val)) {
			return fmt.Errorf("%s", p)
		}
		return nil
	})
	if err != nil {
		nsFail(t, clause, "the variable's value is in a file under the state dir: %v", err)
	}
	// Control: without the flag the gate does not see the variable.
	ctl := newFix()
	if res := ctl.icRun(ctl.icEnv("NS_VERIFY_VAR="+val), ctl.icFlags("none", "host", "--max-attempts", "1")...); res.timedOut || res.code != 1 {
		t.Fatalf("control: without --sandbox-verify-env the sandboxed gate must fail (exit 1), got %s", res)
	}
	// A name --sandbox-env refuses is refused the same way.
	h := newFix()
	if res := h.icRun(env, h.icFlags("none", "host", "--sandbox-env", "NS=BAD")...); res.code != 2 || !strings.Contains(res.stderr, "is not a variable name") {
		t.Fatalf("control: --sandbox-env NS=BAD should be refused with \"is not a variable name\", got %s", res)
	}
	// The most literal reading of "refused the same way": the same
	// message, with this flag's name.
	nsSRefused(t, clause, "--sandbox-verify-env NS=BAD", h,
		h.icRun(env, h.icFlags("none", "host", "--sandbox-verify-env", "NS=BAD")...),
		`--sandbox-verify-env "NS=BAD" is not a variable name`, 0, true)
	nsSRefused(t, clause, "--sandbox off --sandbox-verify-env", h,
		h.icRun(env, "--sandbox", "off", "--sandbox-verify-env", "NS_VERIFY_VAR"),
		"gosplan run: --sandbox-verify-env needs --sandbox on", 0, true)
}

// nsSArgsBaseGates is runFix.args without --skip-base-gates: preflight
// runs the base gates.
func nsSArgsBaseGates(f *runFix, extra ...string) []string {
	var out []string
	for _, a := range f.args(extra...) {
		if a != "--skip-base-gates" {
			out = append(out, a)
		}
	}
	return out
}

// nsSBaseGateFix is a sbFix whose test gate appends "BASE" (a tree with no
// fake-*.txt: the run's base) or "TASK" to <fake>/gate.log and then runs
// tail(f), a shell line that decides the gate's exit code.
func nsSBaseGateFix(t *testing.T, tail func(f *sbFix) string) *sbFix {
	t.Helper()
	f := newSbFix(t, "1.a")
	writeFile(t, f.project, "check.sh",
		"if ls fake-*.txt >/dev/null 2>&1; then echo TASK; else echo BASE; fi >> '"+filepath.Join(f.fake, "gate.log")+"'\n"+tail(f)+"\n")
	nsSCommit(t, f.runFix, "gate: logs base and task runs")
	return f
}

// nsSBaseGateRuns counts the gate's runs on the base tree.
func nsSBaseGateRuns(f *sbFix) int {
	b, _ := os.ReadFile(filepath.Join(f.fake, "gate.log"))
	return strings.Count(string(b), "BASE\n")
}

// TestStaminaBaseGatesSandboxed: with the sandbox on, preflight's base
// gates run in the verify sandbox (they cannot read the operator's files)
// and a failure says so; a pass is reused by the next sandboxed run on that
// base, and is never shared between a sandboxed and an unsandboxed run, in
// either direction.
// Clause: OPERATION_STAMINA/spec.md#NS-BASEGATE-SANDBOX
func TestStaminaBaseGatesSandboxed(t *testing.T) {
	icNeed(t, "bwrap")
	const clause = "NS-BASEGATE-SANDBOX"
	sandboxed := func(f *sbFix) result {
		return icExec(t, 5*time.Minute, f.project, f.icEnv(), append([]string{nrBin}, nsSArgsBaseGates(f.runFix, f.icFlags("none", "host")...)...)...)
	}
	plain := func(f *sbFix) result {
		return icExec(t, 5*time.Minute, f.project, f.icEnv(), append([]string{nrBin}, nsSArgsBaseGates(f.runFix)...)...)
	}
	// The gate fails (exit 7) wherever it can read the operator's secret:
	// anywhere but inside the sandbox.
	f := nsSBaseGateFix(t, func(f *sbFix) string {
		return "if cat '" + filepath.Join(f.home, ".ssh", "id_test") + "' >/dev/null 2>&1; then exit 7; fi"
	})
	res := sandboxed(f)
	if res.timedOut || res.code != 0 {
		nsFail(t, clause, "with --sandbox on the base gates must run in the verify sandbox, where the operator's files do not exist, and the run exit 0; got exit %d, the gate read the operator's file (\"base gate test: exit 7\"): %v; %s",
			res.code, strings.Contains(res.stderr, "base gate test: exit 7"), res)
	}
	n1 := nsSBaseGateRuns(f)
	if n1 < 1 {
		nsFail(t, clause, "the sandboxed run passed preflight but the base gate never ran on the base tree (gate.log has no BASE line)")
	}
	// The next sandboxed run on the same base reuses the pass.
	if res := sandboxed(f); res.timedOut || res.code != 0 {
		nsFail(t, clause, "a second sandboxed run on the same base: want exit 0, got %s", res)
	}
	if n2 := nsSBaseGateRuns(f); n2 != n1 {
		nsFail(t, clause, "a second sandboxed run on the same base ran the base gate again (%d runs on the base tree, then %d): the pass was not reused", n1, n2)
	}
	// Unsandboxed, the same base fails its gate: the sandboxed pass is not
	// reused, and the refusal names the gate.
	starts := len(f.starts(""))
	res = plain(f)
	if res.timedOut || res.code != 2 {
		nsFail(t, clause, "--sandbox off on a base whose gate passed only in the sandbox: want preflight to refuse (exit 2), got %s", res)
	}
	if !strings.Contains(res.stderr, "base gate test: exit 7") {
		t.Fatalf("control: the unsandboxed refusal does not name the gate (\"base gate test: exit 7\"):\n%s", clip(res.stderr))
	}
	if strings.Contains(res.stderr, "(in the verify sandbox)") {
		nsFail(t, clause, "an unsandboxed base-gate failure says it ran in the verify sandbox:\n%s", clip(res.stderr))
	}
	if n := len(f.starts("")); n != starts {
		nsFail(t, clause, "the refused unsandboxed run launched %d worker(s)", n-starts)
	}

	// A gate that fails inside the sandbox refuses the run and says where
	// it ran. (The spec gives the suffix for the FAIL: line; a real run
	// prints the same problem text without "FAIL:", so both parts are
	// looked for in stderr.)
	bad := nsSBaseGateFix(t, func(*sbFix) string { return "exit 3" })
	res = sandboxed(bad)
	if res.timedOut || res.code != 2 || !strings.Contains(res.stderr, "base gate test: exit 3") {
		nsFail(t, clause, "a base gate that fails in the sandbox: want exit 2 naming \"base gate test: exit 3\", got %s", res)
	}
	if !strings.Contains(res.stderr, "(in the verify sandbox)") {
		nsFail(t, clause, "a base gate that failed in the verify sandbox does not say \"(in the verify sandbox)\":\n%s", clip(res.stderr))
	}
	if n := len(bad.starts("")); n != 0 {
		nsFail(t, clause, "a run refused by its sandboxed base gate launched %d worker(s)", n)
	}

	// The other direction: a pass recorded unsandboxed is never reused by a
	// sandboxed run.
	g := nsSBaseGateFix(t, func(*sbFix) string { return "true" })
	if res := plain(g); res.timedOut || res.code != 0 {
		t.Fatalf("control: an unsandboxed run with base gates on a passing base: want exit 0, got %s", res)
	}
	p1 := nsSBaseGateRuns(g)
	if p1 != 1 {
		t.Fatalf("control: the unsandboxed preflight should run the base gate once on the base tree, gate.log has %d BASE lines", p1)
	}
	if res := sandboxed(g); res.timedOut || res.code != 0 {
		nsFail(t, clause, "a sandboxed run after an unsandboxed one on the same base: want exit 0, got %s", res)
	}
	if p2 := nsSBaseGateRuns(g); p2 != p1+1 {
		nsFail(t, clause, "a sandboxed run after an unsandboxed pass on the same base: want the base gate run once more, in the sandbox (%d runs on the base tree before, %d after)", p1, p2)
	}
}

// ---------- NS-CACHE-SHIM, NS-ETC-SOCKET (task 0.b) ----------

// TestStaminaCachePartitionShim: the verify cache is partitioned by the
// binary that is the sandbox's shim (the running orchestrator) as well as
// by --gosplan-bin: a run started from another gosplan binary does not hit
// the entries of the first, and hits its own.
// Clause: OPERATION_STAMINA/spec.md#NS-CACHE-SHIM
func TestStaminaCachePartitionShim(t *testing.T) {
	icNeed(t, "bwrap")
	const clause = "NS-CACHE-SHIM"
	// The same program with one byte appended: another SHA-256.
	other := filepath.Join(t.TempDir(), "gosplan")
	b, err := os.ReadFile(nrBin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, append(b, 0), 0o755); err != nil {
		t.Fatal(err)
	}
	f := newSbFix(t, "1.a")
	f.scenario(map[string][]map[string]any{"1.a": {{"op": "commit", "content": "same tree in every run\n"}}})
	// Every run passes --gosplan-bin nrBin (runFix.args): only the
	// orchestrator's own binary differs.
	runWith := func(bin string) (string, rAttempt) {
		before := f.runIDs()
		res := icExec(t, 5*time.Minute, f.project, f.icEnv(), append([]string{bin}, f.args(f.icFlags("none", "host")...)...)...)
		if res.timedOut || res.code != 0 {
			t.Fatalf("infra: gosplan run --sandbox on (orchestrator %s): want exit 0, got %s", bin, res)
		}
		for _, id := range f.runIDs() {
			if !slices.Contains(before, id) {
				r, _ := f.status("--run", id)
				a := r.task(t, "1.a").Attempts
				if len(a) != 1 || a[0].Verdict == nil {
					t.Fatalf("infra: run %s: want one verified attempt of 1.a, got %+v", id, a)
				}
				return id, a[0]
			}
		}
		t.Fatalf("infra: the run left no new run directory")
		return "", rAttempt{}
	}
	_, a1 := runWith(nrBin)
	if a1.Verdict.CacheHit {
		t.Fatalf("infra: the first run's verify was a cache hit on an empty cache")
	}
	_, a2 := runWith(other)
	if a2.Verdict.TreeSHA != a1.Verdict.TreeSHA {
		t.Fatalf("infra: the two runs verified different trees (%s, %s)", a1.Verdict.TreeSHA, a2.Verdict.TreeSHA)
	}
	if a2.Verdict.CacheHit {
		nsFail(t, clause, "a run whose orchestrator (the sandbox shim) is another binary than the first run's, with the same --gosplan-bin, got a verify cache hit on tree %s: the partition does not cover the shim", a2.Verdict.TreeSHA)
	}
	// The cache still works when neither binary changed.
	_, a3 := runWith(other)
	if a3.Verdict.TreeSHA != a1.Verdict.TreeSHA {
		t.Fatalf("infra: the third run verified another tree (%s, want %s)", a3.Verdict.TreeSHA, a1.Verdict.TreeSHA)
	}
	if !a3.Verdict.CacheHit {
		nsFail(t, clause, "a second run with the same orchestrator and the same --gosplan-bin was not a verify cache hit on tree %s", a3.Verdict.TreeSHA)
	}
}

// nsSEtcSSLView is tcEtcView with /etc/ssl replaced by a symlink to dir (a
// directory outside every system mount).
func nsSEtcSSLView(t *testing.T, resolvTarget, dir string) []string {
	t.Helper()
	view := tcEtcView(t, resolvTarget)
	view = view[:len(view)-1] // the closing "--"
	var out []string
	for i := 0; i < len(view); {
		if (view[i] == "--dev-bind" || view[i] == "--symlink") && i+2 < len(view) && view[i+2] == "/etc/ssl" {
			i += 3
			continue
		}
		out = append(out, view[i])
		i++
	}
	return append(out, "--symlink", dir, "/etc/ssl", "--")
}

// TestStaminaEtcSocketRecheck: the /etc directories of the sandbox view
// are checked for unix sockets at each launch, not only at run start: a
// directory that gains a socket while the run is going is left out of the
// launches after it, and is in the view of the launches before it.
// Clause: OPERATION_STAMINA/spec.md#NS-ETC-SOCKET
func TestStaminaEtcSocketRecheck(t *testing.T) {
	icNeed(t, "bwrap")
	const clause = "NS-ETC-SOCKET"
	f := &sbFix{runFix: newRunFix(t, "1.a -> 2.a", nil), home: t.TempDir()}
	writeFile(t, f.home, ".ssh/id_test", sbSecret+"\n")
	outside := t.TempDir()
	writeFile(t, outside, "resolv.conf", "nameserver 192.0.2.53\n")
	ssl := filepath.Join(outside, "ssl")
	writeFile(t, ssl, "marker.txt", "ns-etc-marker\n")
	view := nsSEtcSSLView(t, filepath.Join(outside, "resolv.conf"), ssl)
	pre := icExec(t, time.Minute, f.project, f.icEnv(), append(append([]string{}, view...), "sh", "-c", "readlink /etc/ssl; cat /etc/ssl/marker.txt")...)
	if pre.code != 0 || !strings.Contains(pre.stdout, ssl) || !strings.Contains(pre.stdout, "ns-etc-marker") {
		t.Fatalf("infra: the rebuilt /etc view does not hold /etc/ssl -> %s: %s", ssl, pre)
	}
	probe := "test -S /etc/ssl/ns.sock && echo SOCK-SEEN; test -e /etc/ssl/marker.txt && echo MARKER-SEEN; true"
	f.scenario(map[string][]map[string]any{
		// 1.a holds its launch open (heartbeats keep it from stalling)
		// while the test puts a socket into the directory.
		"1.a": {shStep("before", probe), {"op": "sleep", "seconds": 6, "heartbeat": true}, commitStep},
		"2.a": {shStep("after", probe), commitStep},
	})
	argv := append(append([]string{}, view...), append([]string{nrBin}, f.args(f.icFlags("none", "none")...)...)...)
	p := icStart(t, f.project, f.icEnv(), argv...)
	t.Cleanup(func() { p.wait(0) })
	if !eventually(60*time.Second, func() bool { _, ok := f.sh("before"); return ok }) {
		t.Fatalf("infra: 1.a's worker never ran its /etc probe: %s", p.wait(0))
	}
	nsSListen(t, filepath.Join(ssl, "ns.sock"))
	res := p.wait(5 * time.Minute)
	if res.timedOut || res.code != 0 {
		t.Fatalf("infra: gosplan run --sandbox on in the rebuilt /etc view: want exit 0, got %s", res)
	}
	before, _ := f.sh("before")
	after, ok := f.sh("after")
	if !ok {
		t.Fatalf("infra: 2.a's worker never ran its /etc probe")
	}
	// A directory without a socket stays in the view.
	if !strings.Contains(before.Out, "MARKER-SEEN") || strings.Contains(before.Out, "SOCK-SEEN") {
		nsFail(t, clause, "1.a was launched while %s (the target of /etc/ssl) held no socket, but its view of /etc/ssl is not that directory: %q", ssl, before.Out)
	}
	if strings.Contains(after.Out, "SOCK-SEEN") {
		nsFail(t, clause, "2.a was launched after a unix socket appeared in the target of /etc/ssl, and its worker sees /etc/ssl/ns.sock: the /etc socket check ran only at run start")
	}
	if strings.Contains(after.Out, "MARKER-SEEN") {
		nsFail(t, clause, "2.a's view still holds /etc/ssl (without the socket): a directory that holds a socket at launch must be left out of that launch's view: %q", after.Out)
	}
}

// ---------- NS-EFFORT, NS-SCOPE-MOUNT, NS-RESULT-ENV (task 1.a) ----------

// nsSEffortFix is a 1.a -> 2.a fixture whose 1.a sidecar sets effort (no
// key when level is "").
func nsSEffortFix(t *testing.T, level string) *runFix {
	t.Helper()
	f := newRunFix(t, "1.a -> 2.a", nil)
	if level != "" {
		p := filepath.Join(f.spec, "prompts", "1.a.task.toml")
		writeFile(t, f.spec, "prompts/1.a.task.toml", readFile(t, p)+"effort = \""+level+"\"\n")
	}
	return f
}

// nsSClaudeScript writes a `claude` that is Claude Code by its --version,
// whose --help lists flags, and that otherwise is the suite's fake.
func nsSClaudeScript(t *testing.T, flags ...string) string {
	t.Helper()
	dir := t.TempDir()
	help := "Usage: claude [options] [prompt]\\n"
	for _, fl := range flags {
		help += "  " + fl + "\\n"
	}
	writeFile(t, dir, "claude", "#!/bin/sh\ncase \"$1\" in\n--version) echo '2.1.0 (Claude Code)'; exit 0 ;;\n--help) printf '"+help+"'; exit 0 ;;\nesac\nexec '"+fakeClaude+"' \"$@\"\n")
	p := filepath.Join(dir, "claude")
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// nsSFlags is a worker argv without the prompt text (for messages).
func nsSFlags(argv []string) []string {
	out := slices.Clone(argv)
	if i := slices.Index(out, "-p"); i >= 0 && i+1 < len(out) {
		out[i+1] = "<prompt>"
	}
	return out
}

// nsSEffortAfterModel says whether argv has "--effort level" right after
// "--model <m>".
func nsSEffortAfterModel(argv []string, level string) bool {
	i := slices.Index(argv, "--model")
	return i >= 0 && i+3 < len(argv) && argv[i+2] == "--effort" && argv[i+3] == level
}

// TestStaminaEffort: a task whose sidecar sets effort is launched with
// `--effort <level>` after `--model <m>` on every attempt, a task without
// the key is not, and the launch event's argv_sha256 and claude-argv.json
// cover it. An unknown level is a load error naming the file. Preflight
// refuses a Claude Code whose --help does not list --effort when a task
// sets it.
// Clause: OPERATION_STAMINA/spec.md#NS-EFFORT
func TestStaminaEffort(t *testing.T) {
	const clause = "NS-EFFORT"
	f := nsSEffortFix(t, "high")
	f.scenario(map[string][]map[string]any{"1.a.1": {{"op": "commit", "content": "BAD\n"}}})
	mustExit(t, "infra: gosplan run", f.runNR(), 0)
	run1 := f.onlyRun()
	for _, att := range []string{"1", "2"} {
		st, ok := f.find("start", "1.a", att)
		if !ok {
			t.Fatalf("infra: no ledger start for 1.a attempt %s", att)
		}
		if !nsSEffortAfterModel(st.Argv, "high") {
			nsFail(t, clause, "task 1.a (sidecar effort = \"high\"), attempt %s: the claude argv does not have \"--effort high\" after \"--model %s\": %q", att, st.Model, nsSFlags(st.Argv))
		}
	}
	a1, _ := f.find("start", "1.a", "1")
	a2, _ := f.find("start", "1.a", "2")
	if a1.Model == a2.Model {
		t.Fatalf("infra: 1.a's retry should use the retry model, both attempts ran %q", a1.Model)
	}
	st, ok := f.find("start", "2.a", "1")
	if !ok {
		t.Fatalf("infra: no ledger start for 2.a")
	}
	if slices.Contains(st.Argv, "--effort") {
		nsFail(t, clause, "task 2.a has no effort key, but its claude argv has --effort: %q", nsSFlags(st.Argv))
	}
	// The recorded argv covers the flag (and is the launched one: preview
	// and launch agree).
	launches := 0
	for _, ev := range nsEventsOf(t, f.state, run1, "launch") {
		var d struct {
			Attempt    int    `json:"attempt"`
			ArgvSHA256 string `json:"argv_sha256"`
		}
		if err := json.Unmarshal(ev.Data, &d); err != nil {
			t.Fatalf("infra: launch data: %v", err)
		}
		launches++
		st, ok := f.find("start", ev.Task, fmt.Sprint(d.Attempt))
		if !ok {
			t.Fatalf("infra: no ledger start for %s attempt %d", ev.Task, d.Attempt)
		}
		argv := append([]string{fakeClaude}, st.Argv...)
		if want := nsSSHA256([]byte(strings.Join(argv, "\x00"))); d.ArgvSHA256 != want {
			nsFail(t, clause, "%s attempt %d: launch argv_sha256 = %q, want %s (sha256 of the launched argv, --effort included)", ev.Task, d.Attempt, d.ArgvSHA256, want)
		}
		var saved []string
		path := filepath.Join(f.state, "runs", run1, "attempts", fmt.Sprintf("%s.%d.claude-argv.json", ev.Task, d.Attempt))
		if err := json.Unmarshal([]byte(readFile(t, path)), &saved); err != nil || strings.Join(saved, "\x00") != strings.Join(argv, "\x00") {
			nsFail(t, clause, "%s does not hold the launched argv (%v): %q", path, err, saved)
		}
	}
	if launches != 3 {
		t.Fatalf("infra: want 3 launch events (1.a twice, 2.a once), got %d", launches)
	}

	// An unknown level is a load error naming the file.
	bad := nsSEffortFix(t, "extreme")
	res := bad.runNR()
	side := filepath.Join(bad.spec, "prompts", "1.a.task.toml")
	if res.timedOut || res.code != 2 || !strings.Contains(res.stderr, side) || !strings.Contains(res.stderr, "effort must be one of") {
		nsFail(t, clause, "effort = \"extreme\": want exit 2 naming %s and \"effort must be one of\", got %s", side, res)
	}
	if n := len(bad.starts("")); n != 0 {
		nsFail(t, clause, "effort = \"extreme\": %d worker(s) were launched", n)
	}

	// Preflight. Control: a Claude Code without --effort in its help is
	// fine while no task sets effort.
	base := []string{"-p", "--output-format", "--verbose", "--permission-mode", "--session-id", "--model"}
	old := nsSClaudeScript(t, base...)
	plain := nsSEffortFix(t, "")
	if res := plain.runNR("--claude", old); res.timedOut || res.code != 0 {
		t.Fatalf("control: a Claude Code whose help has no --effort, no task with effort: want exit 0, got %s", res)
	}
	g := nsSEffortFix(t, "high")
	res = g.runNR("--claude", old)
	want := "(2.1.0 (Claude Code)) does not list --effort, which 1.a set (sidecar effort)"
	if res.timedOut || res.code != 2 || !strings.Contains(res.stderr, "claude: "+old+" "+want) {
		nsFail(t, clause, "a Claude Code whose --help does not list --effort, with 1.a setting effort: want preflight to refuse (exit 2) with %q, got %s", "claude: "+old+" "+want, res)
	}
	if n := len(g.starts("")); n != 0 {
		nsFail(t, clause, "the refused run launched %d worker(s)", n)
	}
	if res := g.runNR("--claude", nsSClaudeScript(t, append(base, "--effort <level>")...)); res.timedOut || res.code != 0 {
		nsFail(t, clause, "a Claude Code whose --help lists --effort: want exit 0, got %s", res)
	}
}

// nsSScopeFix is a one-task sbFix whose project has src/keep.txt and
// other/keep.txt, whose gate wants src/work.txt, and whose sidecar is
// sidecar.
func nsSScopeFix(t *testing.T, sidecar string) *sbFix {
	t.Helper()
	f := newSbFix(t, "1.a")
	writeFile(t, f.project, "nightrunner.toml", "[verify]\ntest = \"test -f src/work.txt\"\n")
	writeFile(t, f.project, "src/keep.txt", "keep\n")
	writeFile(t, f.project, "other/keep.txt", "keep\n")
	nsSCommit(t, f.runFix, "src and other")
	writeFile(t, f.spec, "prompts/1.a.task.toml", sidecar)
	return f
}

const (
	nsSScoped   = "scope = [\"src/**\"]\nallow_new_protected = true\n"
	nsSUnscoped = "allow_new_protected = true\n"
	nsSEROFS    = "Read-only file system"
)

var nsSWorkCommit = map[string]any{"op": "commit", "file": "src/work.txt", "content": "work\n"}

// TestStaminaScopeMount: with the sandbox on, a task with a scope has its
// workspace read-only except .git and the directories of its scope globs:
// a write elsewhere fails at once with EROFS, a new file and a new
// directory under a scope directory work, and commits work. A task without
// a scope, and every task with the sandbox off, keeps a writable workspace.
// Clause: OPERATION_STAMINA/spec.md#NS-SCOPE-MOUNT
func TestStaminaScopeMount(t *testing.T) {
	icNeed(t, "bwrap")
	const clause = "NS-SCOPE-MOUNT"
	steps := []map[string]any{
		shStep("other-new", "echo x > other/new.txt"),
		shStep("other-append", "echo x >> other/keep.txt"),
		shStep("root-new", "echo x > root-new.txt"),
		shStep("src-new", "echo x > src/new.txt"),
		// replace by rename, as editors and git write
		shStep("src-rename", "echo y > src/new.txt.tmp && mv src/new.txt.tmp src/new.txt && cat src/new.txt"),
		shStep("src-sub", "mkdir src/sub && echo x > src/sub/f.txt"),
		shStep("tidy", "rm -rf src/new.txt src/sub other/new.txt root-new.txt; git checkout -q -- other/keep.txt; true"),
		nsSWorkCommit,
	}
	f := nsSScopeFix(t, nsSScoped)
	f.scenario(map[string][]map[string]any{"1.a": steps})
	res := f.icRunSB()
	denied := func(name, what string) {
		t.Helper()
		r, ok := f.sh(name)
		if !ok {
			t.Fatalf("infra: the worker never ran %q: %s", name, res)
		}
		if r.Code == 0 || !strings.Contains(r.Out, nsSEROFS) {
			nsFail(t, clause, "a sandboxed task with scope [\"src/**\"] %s: want the write to fail with %q, got exit %d, output %q", what, nsSEROFS, r.Code, r.Out)
		}
	}
	denied("other-new", "created other/new.txt, outside its scope")
	denied("other-append", "appended to other/keep.txt, outside its scope")
	denied("root-new", "created root-new.txt in the workspace root, outside its scope")
	for _, c := range []struct{ name, what string }{
		{"src-new", "create src/new.txt"},
		{"src-rename", "replace src/new.txt by rename"},
		{"src-sub", "make src/sub and a file in it"},
	} {
		if r, ok := f.sh(c.name); !ok || r.Code != 0 {
			nsFail(t, clause, "a sandboxed task with scope [\"src/**\"] could not %s (ran=%v, exit %d): %q", c.what, ok, r.Code, r.Out)
		}
	}
	// .git stays writable: the commit works and the task passes.
	if res.timedOut || res.code != 0 {
		nsFail(t, clause, "the scoped task commits src/work.txt: want the run to exit 0, got %s", res)
	}
	if r, _ := f.status(); r.task(t, "1.a").Status != "passed" || len(r.task(t, "1.a").Attempts) != 1 {
		nsFail(t, clause, "the scoped task: want passed on attempt 1, got %s after %d attempt(s)", r.task(t, "1.a").Status, len(r.task(t, "1.a").Attempts))
	}

	// A task without a scope keeps a fully writable workspace.
	u := nsSScopeFix(t, nsSUnscoped)
	u.scenario(map[string][]map[string]any{"1.a": steps})
	res = u.icRunSB()
	for _, name := range []string{"other-new", "other-append", "root-new", "src-new", "src-sub"} {
		if r, ok := u.sh(name); !ok || r.Code != 0 {
			nsFail(t, clause, "a sandboxed task without a scope could not write its workspace (%s: ran=%v, exit %d): %q; run: %s", name, ok, r.Code, r.Out, res)
		}
	}
	if res.timedOut || res.code != 0 {
		nsFail(t, clause, "the unscoped task: want the run to exit 0, got %s", res)
	}

	// Sandbox off: the write works, and the verifier's scope gate (not a
	// mount) fails the task that commits it.
	o := nsSScopeFix(t, nsSScoped)
	o.scenario(map[string][]map[string]any{"1.a": {
		shStep("other-new", "echo x > other/new.txt"),
		{"op": "commit", "file": "other/new.txt", "content": "x\n"},
		nsSWorkCommit,
	}})
	res = o.icRun(o.icEnv(), "--max-attempts", "1")
	if r, ok := o.sh("other-new"); !ok || r.Code != 0 {
		nsFail(t, clause, "with the sandbox off a scoped task could not write outside its scope (ran=%v, exit %d): %q", ok, r.Code, r.Out)
	}
	r, _ := o.status()
	a := r.task(t, "1.a").Attempts
	if res.code != 1 || len(a) != 1 || a[0].Verdict == nil || !slices.Contains(a[0].Verdict.FailedGates, "scope") {
		nsFail(t, clause, "with the sandbox off, a commit outside the scope must fail verify at the scope gate (exit 1); got exit %d, attempts %+v", res.code, a)
	}
}

// nsSResult is a valid gosplan.result/v1 file that changes nothing: "done"
// leaves the decision to the exit code, the commits and verify (§3.10).
func nsSResult(n int) string {
	return fmt.Sprintf(`{"schema":"gosplan.result/v1","status":"done","reason":"ns attempt %d"}`, n)
}

// TestStaminaResultFileEnv: every worker, sandboxed or not, has
// GOSPLAN_RESULT_FILE = <state>/runs/<run>/results/<task>.<attempt>/result.json,
// outside its worktree, in a directory that exists and is empty; what it
// writes there is at that path after it exits. Sandboxed, that directory
// is the only part of the state dir's run directory the worker sees. A
// second attempt gets its own path and does not find the first's file.
// Clause: OPERATION_STAMINA/spec.md#NS-RESULT-ENV
func TestStaminaResultFileEnv(t *testing.T) {
	icNeed(t, "bwrap")
	const clause = "NS-RESULT-ENV"
	for _, mode := range []string{"off", "on"} {
		f := newSbFix(t, "1.a")
		attempt := func(n int, commit map[string]any) []map[string]any {
			s := fmt.Sprint(n)
			return []map[string]any{
				shStep("path"+s, `printf '%s' "$GOSPLAN_RESULT_FILE"`),
				shStep("view"+s, `d=$(dirname "$GOSPLAN_RESULT_FILE")
test -e "$GOSPLAN_RESULT_FILE" && echo PRESENT
test -e '`+f.db()+`' && echo DB-SEEN
echo "OWN:$(ls -A "$d" | tr '\n' ' ')"
echo "RESULTS:$(ls -A "$d/.." | tr '\n' ' ')"
echo "RUN:$(ls -A "$d/../.." | tr '\n' ' ')"
true`),
				shStep("write"+s, `printf '%s' '`+nsSResult(n)+`' > "$GOSPLAN_RESULT_FILE"`),
				commit,
			}
		}
		f.scenario(map[string][]map[string]any{
			"1.a.1": attempt(1, map[string]any{"op": "commit", "content": "BAD\n"}),
			"1.a.2": attempt(2, commitStep),
		})
		var res result
		if mode == "on" {
			res = f.icRunSB()
		} else {
			res = f.icRunPlain()
		}
		if res.timedOut || res.code != 0 {
			t.Fatalf("infra: sandbox %s: gosplan run (1.a fails verify once, then passes): want exit 0, got %s", mode, res)
		}
		run1 := f.onlyRun()
		for n := 1; n <= 2; n++ {
			s := fmt.Sprint(n)
			want := filepath.Join(f.state, "runs", run1, "results", "1.a."+s, "result.json")
			got, ok := f.sh("path" + s)
			if !ok {
				t.Fatalf("infra: sandbox %s: 1.a attempt %d never printed its GOSPLAN_RESULT_FILE", mode, n)
			}
			if got.Out != want {
				nsFail(t, clause, "sandbox %s: task 1.a attempt %d: GOSPLAN_RESULT_FILE is %q, want %s", mode, n, got.Out, want)
			}
			st, _ := f.find("start", "1.a", s)
			if st.Cwd == "" || strings.HasPrefix(want, st.Cwd+string(os.PathSeparator)) {
				nsFail(t, clause, "sandbox %s: attempt %d: the result file %s is inside the worker's worktree %q", mode, n, want, st.Cwd)
			}
			view, _ := f.sh("view" + s)
			if strings.Contains(view.Out, "PRESENT") {
				nsFail(t, clause, "sandbox %s: attempt %d found a result file at its path before it wrote one: %q", mode, n, view.Out)
			}
			if !strings.Contains(view.Out, "OWN:\n") {
				nsFail(t, clause, "sandbox %s: attempt %d: the result directory does not exist or is not empty at launch: %q", mode, n, view.Out)
			}
			if mode == "on" {
				// The one directory of the state dir's run directory in the
				// worker's view, at its host path.
				if strings.Contains(view.Out, "DB-SEEN") || !strings.Contains(view.Out, "RESULTS:1.a."+s+" \n") || !strings.Contains(view.Out, "RUN:results \n") {
					nsFail(t, clause, "sandbox on: attempt %d sees more of the state dir than its own result directory (want RESULTS:1.a.%d, RUN:results, no gosplan.db): %q", n, n, view.Out)
				}
			}
			if w, _ := f.sh("write" + s); w.Code != 0 {
				nsFail(t, clause, "sandbox %s: attempt %d could not write its result file (exit %d): %q", mode, n, w.Code, w.Out)
			}
			if b, err := os.ReadFile(want); err != nil || string(b) != nsSResult(n) {
				nsFail(t, clause, "sandbox %s: after attempt %d, %s does not hold what the worker wrote (%v): %q", mode, n, want, err, b)
			}
		}
	}
}

// ---------- NS-MEM-PEAK (task 1.c) ----------

// nsSPeakGate holds about 64 MiB in the gate's own shell for a second (the
// peak that is measured), then is the usual check.
const nsSPeakGate = `x=$(head -c 67108864 /dev/zero | tr -c a a); sleep 1; ls fake-*.txt >/dev/null 2>&1 && ! grep -q BAD fake-*.txt`

const nsSMiB = 1 << 20

// nsSPeakFiles lists the peaks.jsonl files under dir, sorted.
func nsSPeakFiles(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "peaks.jsonl" {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

// nsSPeak returns the one gosplan.peak/v1 record of the verify of task's
// attempt in run, after checking what every record must hold; source is
// the wanted "rusage" (a lower bound) or "cgroup".
func nsSPeak(t *testing.T, f *runFix, run, task string, attempt int, source string) map[string]any {
	t.Helper()
	const clause = "NS-MEM-PEAK"
	dir := filepath.Join(f.state, "runs", run, "verify-logs", task, fmt.Sprint(attempt))
	files, _ := filepath.Glob(filepath.Join(dir, "*", "peaks.jsonl"))
	if len(files) == 0 {
		nsFail(t, clause, "the verify of %s attempt %d ran its gate command and left no peaks.jsonl beside the gate's log (%s/<seq>/peaks.jsonl)", task, attempt, dir)
	}
	if len(files) != 1 {
		t.Fatalf("infra: want one verify of %s attempt %d, got peaks files %v", task, attempt, files)
	}
	recs := nsJSONL(t, files[0])
	if len(recs) != 1 {
		nsFail(t, clause, "%s: want one record (the verify ran one command), got %d", files[0], len(recs))
	}
	m := recs[0]
	if nsStr(m, "schema") != "gosplan.peak/v1" || nsStr(m, "gate") != "cmd:test" {
		nsFail(t, clause, "%s: want schema gosplan.peak/v1 and gate \"cmd:test\", got %v", files[0], m)
	}
	if want := nsSSHA256([]byte(nsSPeakGate)); nsStr(m, "cmd_sha256") != want {
		nsFail(t, clause, "%s: cmd_sha256 = %q, want %s (the SHA-256 of the gate's shell text)", files[0], nsStr(m, "cmd_sha256"), want)
	}
	if _, err := time.Parse(time.RFC3339, nsStr(m, "ts")); err != nil {
		nsFail(t, clause, "%s: ts %q is not RFC 3339", files[0], nsStr(m, "ts"))
	}
	if to, ok := m["timed_out"].(bool); !ok || to {
		nsFail(t, clause, "%s: timed_out = %v, want false", files[0], m["timed_out"])
	}
	// The gate sleeps for a second: the recorded duration cannot be less.
	if d, ok := m["duration_ms"].(float64); !ok || d < 1000 {
		nsFail(t, clause, "%s: duration_ms = %v, want at least 1000", files[0], m["duration_ms"])
	}
	lb, ok := m["lower_bound"].(bool)
	if nsStr(m, "source") != source || !ok || lb != (source == "rusage") {
		nsFail(t, clause, "%s: source = %q, lower_bound = %v; want source %q, lower_bound %v", files[0], nsStr(m, "source"), m["lower_bound"], source, source == "rusage")
	}
	if p, ok := m["peak_bytes"].(float64); !ok || p < 48*nsSMiB || p > 4096*nsSMiB {
		nsFail(t, clause, "%s: peak_bytes = %v for a gate that holds 64 MiB, want between 48 MiB and 4 GiB", files[0], m["peak_bytes"])
	}
	if _, ok := m["exit_code"].(float64); !ok {
		nsFail(t, clause, "%s: exit_code = %v, want a number", files[0], m["exit_code"])
	}
	return m
}

// TestStaminaPeakRecorded: every gate command that runs leaves one
// gosplan.peak/v1 line in peaks.jsonl beside its log, a failing command
// included; a verify served from the cache leaves none. Unsandboxed the
// source is rusage, marked a lower bound; in a systemd scope
// (--sandbox-memory-max) it is the cgroup's memory.peak.
// Clause: OPERATION_STAMINA/spec.md#NS-MEM-PEAK
func TestStaminaPeakRecorded(t *testing.T) {
	const clause = "NS-MEM-PEAK"
	gate := func(f *runFix) {
		writeFile(t, f.project, "nightrunner.toml", "[verify]\ntest = \""+nsSPeakGate+"\"\n")
		nsSCommit(t, f, "gate: holds 64 MiB")
	}
	good := map[string]any{"op": "commit", "content": "good\n"}
	f := newRunFix(t, "1.a", nil)
	gate(f)
	f.scenario(map[string][]map[string]any{"1.a.1": {{"op": "commit", "content": "BAD\n"}}, "1.a.2": {good}})
	mustExit(t, "infra: gosplan run (1.a fails verify once, then passes)", f.runNR("--verify-cache", "on"), 0)
	run1 := f.onlyRun()
	// A command that failed is recorded like any other.
	if m := nsSPeak(t, f, run1, "1.a", 1, "rusage"); m["exit_code"].(float64) == 0 {
		nsFail(t, clause, "attempt 1's gate command failed, its record has exit_code 0: %v", m)
	}
	if m := nsSPeak(t, f, run1, "1.a", 2, "rusage"); m["exit_code"].(float64) != 0 {
		nsFail(t, clause, "attempt 2's gate command passed, its record has exit_code %v", m["exit_code"])
	}
	// A verify served from the cache ran nothing and records nothing.
	f.scenario(map[string][]map[string]any{"1.a": {good}})
	mustExit(t, "infra: second gosplan run", f.runNR("--verify-cache", "on"), 0)
	run2 := tcOtherRun(t, f, run1)
	r, _ := f.status("--run", run2)
	if a := r.task(t, "1.a").Attempts; len(a) != 1 || a[0].Verdict == nil || !a[0].Verdict.CacheHit {
		t.Fatalf("control: with --verify-cache on, the second run's verify of the tree the first run passed should be a cache hit: %+v", a)
	}
	if got := nsSPeakFiles(filepath.Join(f.state, "runs", run2)); len(got) != 0 {
		nsFail(t, clause, "a verify served from the cache ran no command, but the run has peak records: %v", got)
	}

	// In a systemd scope the peak is the cgroup's.
	icNeed(t, "bwrap", "systemd-run")
	var extraEnv []string
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		rd := fmt.Sprintf("/run/user/%d", os.Getuid())
		if st, err := os.Stat(rd); err != nil || !st.IsDir() {
			t.Fatalf("infra: XDG_RUNTIME_DIR is unset and %s does not exist (systemd-run --user needs a user manager)", rd)
		}
		extraEnv = append(extraEnv, "XDG_RUNTIME_DIR="+rd)
	}
	s := newSbFix(t, "1.a")
	gate(s.runFix)
	s.scenario(map[string][]map[string]any{"1.a": {good}})
	if res := s.icRun(s.icEnv(extraEnv...), s.icFlags("none", "host", "--sandbox-memory-max", "1G")...); res.timedOut || res.code != 0 {
		t.Fatalf("infra: gosplan run --sandbox on --sandbox-memory-max 1G: want exit 0, got %s", res)
	}
	// Inside gosplan's own verify sandbox no /sys is mounted, so the nested
	// run cannot read its scope's memory.peak and the documented fallback
	// applies (spec §3.5: rusage, a lower bound). The cgroup reading is then
	// checked by running this test on the host (README "After the run").
	// Amended 2026-12-09, by hand, with the STAMINA base.
	want := "cgroup"
	if _, err := os.ReadFile("/sys/fs/cgroup/cgroup.controllers"); err != nil {
		t.Logf("no cgroup v2 filesystem readable here (%v): asserting the rusage fallback", err)
		want = "rusage"
	}
	nsSPeak(t, s.runFix, s.onlyRun(), "1.a", 1, want)
}

// ---------- NS-SEAM-RESULT-SANDBOX, NS-DOCS (task 4.a) ----------

// TestStaminaSeamResultSandbox: the result path, the result read and the
// scope mount together: a sandboxed, scoped worker whose out-of-scope
// write fails with EROFS writes a "blocked" result file, commits nothing
// and ends with a plain message; the task is blocked with its question,
// on that attempt.
// Clause: OPERATION_STAMINA/spec.md#NS-SEAM-RESULT-SANDBOX
func TestStaminaSeamResultSandbox(t *testing.T) {
	icNeed(t, "bwrap")
	const clause = "NS-SEAM-RESULT-SANDBOX"
	const result = `{"schema":"gosplan.result/v1","status":"blocked","question":"which port?"}`
	f := nsSScopeFix(t, nsSScoped)
	f.scenario(map[string][]map[string]any{"1.a": {
		shStep("oos", "echo x > other/new.txt"),
		shStep("result", `printf '%s' '`+result+`' > "$GOSPLAN_RESULT_FILE"`),
		{"op": "result", "text": "I stopped: the task does not say which port to use."},
	}})
	res := f.icRunSB()
	if res.timedOut {
		t.Fatalf("infra: gosplan run --sandbox on did not end: %s", res)
	}
	run1 := f.onlyRun()
	r, _ := f.status()
	task := r.task(t, "1.a")
	if task.Status != "blocked" || task.BlockedReason != "GOSPLAN_BLOCKED: which port?" {
		nsFail(t, clause, "a sandboxed, scoped worker wrote a blocked result file and committed nothing: want task 1.a blocked with reason %q, got status %q, reason %q after %d attempt(s)",
			"GOSPLAN_BLOCKED: which port?", task.Status, task.BlockedReason, len(task.Attempts))
	}
	if len(task.Attempts) != 1 {
		nsFail(t, clause, "the task was blocked by its result file after %d attempts, want 1 (no retry)", len(task.Attempts))
	}
	if res.code != 1 || r.Status == "complete" {
		nsFail(t, clause, "a run whose only task is blocked (GOSPLAN_ANSWER_WAIT=0): want exit 1 and not complete, got exit %d, status %q", res.code, r.Status)
	}
	oos, ok := f.sh("oos")
	if !ok || oos.Code == 0 || !strings.Contains(oos.Out, nsSEROFS) {
		nsFail(t, clause, "the worker's write outside its scope: want it to fail with %q, got ran=%v, exit %d, output %q", nsSEROFS, ok, oos.Code, oos.Out)
	}
	if w, _ := f.sh("result"); w.Code != 0 {
		nsFail(t, clause, "the worker could not write its result file (exit %d): %q", w.Code, w.Out)
	}
	path := filepath.Join(f.state, "runs", run1, "results", "1.a.1", "result.json")
	if b, err := os.ReadFile(path); err != nil || string(b) != result {
		nsFail(t, clause, "%s does not hold what the worker wrote (%v): %q", path, err, b)
	}
}

// nsSNightFlags are the flags of OPERATION_STAMINA (spec §3.0), in the
// order they are checked.
var nsSNightFlags = []string{"verify-slots", "mem-reserve", "mem-quantile", "progress-timeout", "disk-soft-floor",
	"infra-backoff-base", "infra-backoff-cap", "infra-budget", "max-park", "answer-wait", "answer-wait-kind",
	"notify-cmd", "notify-after", "notify-timeout", "sandbox-verify-socket", "sandbox-verify-env"}

// nsSParkKinds are the park kinds of spec §3.0.
var nsSParkKinds = []string{"disk", "memory", "credential", "infrastructure", "verifier", "usage_limit", "answer"}

// nsSNames says whether doc names the flag --name (not only a longer flag
// that starts with it).
func nsSNames(doc, name string) bool {
	return regexp.MustCompile(`--` + regexp.QuoteMeta(name) + `([^a-z0-9-]|$)`).MatchString(doc)
}

// TestStaminaDocs: the docs are checked against the binary: every flag
// `gosplan run --help` lists is named in docs/gosplan-run.md, every park
// kind and the halt reason parked_too_long in docs/CONTEXT.md, and
// docs/night-shift.md exists and names the commands of the answer loop,
// the notifier and the self-hosting launch.
// Clause: OPERATION_STAMINA/spec.md#NS-DOCS
func TestStaminaDocs(t *testing.T) {
	const clause = "NS-DOCS"
	res := gosplan(t, moduleRoot, nil, "run", "--help")
	help := res.stdout + res.stderr
	var flags []string
	for _, m := range regexp.MustCompile(`(?m)^\s+--?([a-z][a-z0-9-]*)`).FindAllStringSubmatch(help, -1) {
		flags = append(flags, m[1])
	}
	for _, fl := range append([]string{"spec", "sandbox", "max-parallel"}, nsSNightFlags...) {
		if !slices.Contains(flags, fl) {
			t.Fatalf("control: `gosplan run --help` does not list --%s (parsed %d flags):\n%s", fl, len(flags), clip(help))
		}
	}
	runDoc := readFile(t, filepath.Join(moduleRoot, "docs", "gosplan-run.md"))
	for _, fl := range nsSNightFlags {
		if !nsSNames(runDoc, fl) {
			nsFail(t, clause, "docs/gosplan-run.md does not name --%s, a flag of `gosplan run`", fl)
		}
	}
	for _, fl := range flags {
		if !nsSNames(runDoc, fl) {
			nsFail(t, clause, "docs/gosplan-run.md does not name --%s, which `gosplan run --help` lists", fl)
		}
	}
	ctx := readFile(t, filepath.Join(moduleRoot, "docs", "CONTEXT.md"))
	for _, k := range nsSParkKinds {
		if !strings.Contains(ctx, "`"+k+"`") {
			nsFail(t, clause, "docs/CONTEXT.md does not name the park kind `%s`", k)
		}
	}
	if !strings.Contains(ctx, "parked_too_long") {
		nsFail(t, clause, "docs/CONTEXT.md does not name the halt reason parked_too_long")
	}
	b, err := os.ReadFile(filepath.Join(moduleRoot, "docs", "night-shift.md"))
	if err != nil {
		nsFail(t, clause, "docs/night-shift.md does not exist: %v", err)
	}
	for _, want := range []string{"gosplan unblock", "--notify-cmd", "--sandbox-verify-socket"} {
		if !strings.Contains(string(b), want) {
			nsFail(t, clause, "docs/night-shift.md does not name %s", want)
		}
	}
}
