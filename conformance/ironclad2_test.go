// PROTECTED (OPERATION_CONFORMANCE). Max reviews every change to this file
// by hand. Later operations must not edit, weaken, skip or delete any test
// in conformance/ to make it pass: the red tests are the target.
//
// ironclad2_test.go: RED BY DESIGN, OPERATION_IRONCLAD/spec.md, second
// round (holes an adversarial review of the first round found): no host
// unix socket in the view, no inbound connection into a pasta namespace, no
// kernel keyring shared with the operator, verify commands under the verify
// network mode, each verify command in its own export and home with locked
// paths read-only, and refusal of -ro/-rw paths that would expose sockets
// or the orchestrator's PATH. Same rules as ironclad_test.go: clause
// failures through icFail ("<clause id> not met"), controls with t.Fatalf,
// missing tools fail with "infra:", no skip.
package conformance

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// icRec returns the last ledger record of event called name, decoded.
func (f *sbFix) icRec(event, name string) (map[string]any, bool) {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.fake, "ledger.jsonl"))
	if err != nil {
		return nil, false
	}
	var found map[string]any
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r map[string]any
		if json.Unmarshal([]byte(l), &r) == nil && r["event"] == event && r["name"] == name {
			found = r
		}
	}
	return found, found != nil
}

func icBool(r map[string]any, k string) bool { b, _ := r[k].(bool); return b }

// icFreePort returns a TCP port that was free on addr's host a moment ago.
func icFreePort(t *testing.T, host string) int {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatalf("infra: listen %s:0: %v", host, err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// icReach dials every addr each 100ms until done is closed and returns the
// addrs where a listener answered with the fake's "x".
func icReach(addrs []string, done <-chan struct{}) map[string]bool {
	hit := map[string]bool{}
	for {
		for _, a := range addrs {
			c, err := net.DialTimeout("tcp", a, 200*time.Millisecond)
			if err != nil {
				continue
			}
			_ = c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
			b := make([]byte, 1)
			if n, _ := c.Read(b); n == 1 && b[0] == 'x' {
				hit[a] = true
			}
			c.Close()
		}
		select {
		case <-done:
			return hit
		case <-time.After(100 * time.Millisecond):
		}
	}
}

const icNixSocket = "/nix/var/nix/daemon-socket/socket"

// TestIroncladNoHostSockets: no unix socket of the host is in a sandboxed
// worker's view (the Nix daemon socket under /nix among them).
// Clause: OPERATION_IRONCLAD/spec.md#IC-SOCKETS
func TestIroncladNoHostSockets(t *testing.T) {
	ctl := newSbFix(t, "1.a")
	ctl.scenario(map[string][]map[string]any{"1.a": {shStep("sockets", `find /run /tmp /nix/var -maxdepth 5 -type s 2>/dev/null | head -5; echo END`), commitStep}})
	mustExit(t, "control: gosplan run without a sandbox", ctl.icRunPlain(), 0)
	rec, ok := ctl.sh("sockets")
	if !ok {
		t.Fatalf("control: the unsandboxed worker never ran its probe")
	}
	if strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rec.Out), "END")) == "" {
		t.Fatalf("infra: no host unix socket to test against (find /run /tmp /nix/var found none)")
	}
	_, err := os.Stat(icNixSocket)
	hostNix := err == nil
	if !hostNix {
		t.Logf("%s does not exist on this host: checked through the general search only", icNixSocket)
	}

	f := newSbFix(t, "1.a")
	probe := `find / \( -path /proc -o -path /sys -o -path /nix/store -o -path /usr \) -prune -o -type s -print 2>/dev/null; ` +
		`echo "== nix"; test -e ` + icNixSocket + ` && echo NIXSOCK:SEE || echo NIXSOCK:MISS; echo END`
	f.scenario(map[string][]map[string]any{"1.a": {shStep("sockets", probe), commitStep}})
	// The probe walks the whole view and prints nothing until it is done.
	// The view holds /opt read-only (sandbox.SystemRoots), which on a GitHub
	// runner is the many-GB hosted toolcache: the walk outlasted the
	// fixture's 3s stall timeout and both attempts were killed as stalled.
	icMustRun(t, "IC-SOCKETS", f.icRun(f.icEnv(), f.icFlags("none", "none", "--stall-timeout", "60s")...))
	rec, ok = f.sh("sockets")
	if !ok || !strings.Contains(rec.Out, "== nix") {
		icFail(t, "IC-SOCKETS", "the worker never ran its probe (ran=%v):\n%s", ok, rec.Out)
	}
	found, _, _ := strings.Cut(rec.Out, "== nix")
	var socks []string
	for _, l := range strings.Split(found, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, f.fake+"/") {
			socks = append(socks, l)
		}
	}
	if len(socks) > 0 {
		icFail(t, "IC-SOCKETS", "a sandboxed worker sees unix sockets: %v", socks)
	}
	if hostNix && !strings.Contains(rec.Out, "NIXSOCK:MISS") {
		icFail(t, "IC-SOCKETS", "a sandboxed worker sees the Nix daemon socket %s:\n%s", icNixSocket, rec.Out)
	}
}

// TestIroncladNetNoInbound: a listener a worker opens inside its pasta
// namespace is not reachable from the host (no port is forwarded in).
// Clause: OPERATION_IRONCLAD/spec.md#IC-NET-INBOUND
func TestIroncladNetNoInbound(t *testing.T) {
	icNeed(t, "bwrap", "pasta", "nft")
	// Test parameters: how long the worker holds its listeners (pasta's
	// automatic forwarding scans for bound ports about once a second), and a
	// stall timeout above it (the worker prints nothing while it holds).
	const holdMS, stall = 4000, "30s"
	try := func(f *sbFix, flags ...string) (result, map[string]bool, []string) {
		p1, p2 := icFreePort(t, "127.0.0.1"), icFreePort(t, "0.0.0.0")
		f.scenario(map[string][]map[string]any{"1.a": {
			{"op": "listen", "name": "loopback", "addr": "127.0.0.1:" + strconv.Itoa(p1), "hold_ms": holdMS},
			{"op": "listen", "name": "any", "addr": "0.0.0.0:" + strconv.Itoa(p2), "hold_ms": holdMS},
			commitStep}})
		addrs := []string{"127.0.0.1:" + strconv.Itoa(p1), "127.0.0.1:" + strconv.Itoa(p2)}
		p := icStart(t, f.project, f.icEnv(), append([]string{nrBin}, f.args(append(flags, "--stall-timeout", stall)...)...)...)
		hit := icReach(addrs, p.done)
		return p.wait(5 * time.Minute), hit, addrs
	}

	ctl := newSbFix(t, "1.a")
	res, hit, addrs := try(ctl)
	mustExit(t, "control: gosplan run without a sandbox", res, 0)
	for _, a := range addrs {
		if !hit[a] {
			t.Fatalf("control: the test should reach an unsandboxed worker's listener on %s (hits %v)", a, hit)
		}
	}

	f := newSbFix(t, "1.a")
	res, hit, addrs = try(f, f.icFlags("none", "pasta")...)
	icMustRun(t, "IC-NET-INBOUND", res)
	for _, name := range []string{"loopback", "any"} {
		if r, ok := f.icRec("listen", name); !ok || !icBool(r, "ok") {
			icFail(t, "IC-NET-INBOUND", "the worker could not listen (%s): %v; the test proved nothing", name, r)
		}
	}
	for _, a := range addrs {
		if hit[a] {
			icFail(t, "IC-NET-INBOUND", "the host reached a listener inside the worker's pasta namespace at %s", a)
		}
	}
}

// TestIroncladKeyringIsolated: a sandboxed worker cannot add keys to the
// operator's session or user keyring.
// Clause: OPERATION_IRONCLAD/spec.md#IC-KEYRING
func TestIroncladKeyringIsolated(t *testing.T) {
	steps := map[string][]map[string]any{"1.a": {{"op": "keyring", "name": "keys"}, commitStep}}

	ctl := newSbFix(t, "1.a")
	ctl.scenario(steps)
	mustExit(t, "control: gosplan run without a sandbox", ctl.icRunPlain(), 0)
	r, ok := ctl.icRec("keyring", "keys")
	if !ok {
		t.Fatalf("control: the unsandboxed worker never ran its keyring op")
	}
	if !icBool(r, "session_ok") {
		t.Fatalf("infra: the host has no session keyring support (add_key: %v)", r["err"])
	}

	f := newSbFix(t, "1.a")
	f.scenario(steps)
	icMustRun(t, "IC-KEYRING", f.icRunSB())
	r, ok = f.icRec("keyring", "keys")
	if !ok {
		icFail(t, "IC-KEYRING", "the worker never ran its keyring op")
	}
	if icBool(r, "session_ok") || icBool(r, "user_ok") {
		icFail(t, "IC-KEYRING", "a sandboxed worker added a key to the operator's keyrings (session_ok=%v user_ok=%v)", r["session_ok"], r["user_ok"])
	}
}

// TestIroncladVerifyNetPasta: with --sandbox-net pasta and
// --sandbox-verify-net same, a verify command cannot reach host loopback.
// Clause: OPERATION_IRONCLAD/spec.md#IC-VERIFY-NET
func TestIroncladVerifyNetPasta(t *testing.T) {
	icNeed(t, "bwrap", "pasta", "nft")
	q := icListen(t, "tcp", "127.0.0.1:0").Addr().(*net.TCPAddr).Port
	script := func(f *sbFix) string {
		return `if timeout 5 bash -c 'exec 3<>/dev/tcp/127.0.0.1/` + strconv.Itoa(q) + `' 2>/dev/null; then echo NET:REACHED; else echo NET:BLOCKED; fi >> '` +
			filepath.Join(f.fake, "verify-evidence.txt") + "'\nexit 0\n"
	}
	evidence := func(f *sbFix) (string, bool) {
		b, err := os.ReadFile(filepath.Join(f.fake, "verify-evidence.txt"))
		return string(b), err == nil
	}

	ctl := newIcVerifyFix(t, script)
	mustExit(t, "control: gosplan run without a sandbox", ctl.icRunPlain(), 0)
	if ev, ok := evidence(ctl); !ok || !strings.Contains(ev, "NET:REACHED") {
		t.Fatalf("control: an unsandboxed verify command should reach host loopback; evidence (present=%v):\n%s", ok, ev)
	}

	f := newIcVerifyFix(t, script)
	icMustRun(t, "IC-VERIFY-NET", f.icRun(f.icEnv(), f.icFlags("none", "pasta", "--sandbox-verify-net", "same")...))
	ev, ok := evidence(f)
	if !ok {
		icFail(t, "IC-VERIFY-NET", "the verify probe left no evidence; the test proved nothing")
	}
	if strings.Contains(ev, "NET:REACHED") || !strings.Contains(ev, "NET:BLOCKED") {
		icFail(t, "IC-VERIFY-NET", "a verify command under the pasta verify network reached host loopback:\n%s", ev)
	}
}

// TestIroncladVerifyCommandsIsolated: each sandboxed verify command gets its
// own fresh export and home, and the locked paths (nightrunner.toml) are
// read-only inside it: one command cannot poison the next.
// Clause: OPERATION_IRONCLAD/spec.md#IC-VERIFY-ISOLATION
func TestIroncladVerifyCommandsIsolated(t *testing.T) {
	toml := "[verify]\ntest = \"sh check.sh && sh poison.sh\"\nlint = \"sh after.sh\"\n"
	files := func(f *sbFix) map[string]string {
		ev := "'" + filepath.Join(f.fake, "verify-evidence.txt") + "'"
		return map[string]string{
			"poison.sh": `echo poisoned > "$HOME/poison"` + "\n" +
				`if (echo tampered >> nightrunner.toml) 2>/dev/null; then echo LOCKWRITE:OK; else echo LOCKWRITE:DENIED; fi >> ` + ev + "\nexit 0\n",
			"after.sh": `if test -e "$HOME/poison"; then echo HOME:SHARED; else echo HOME:FRESH; fi >> ` + ev + "\n" +
				`if grep -q tampered nightrunner.toml; then echo TREE:SHARED; else echo TREE:FRESH; fi >> ` + ev + "\nexit 0\n",
		}
	}
	evidence := func(f *sbFix) (string, bool) {
		b, err := os.ReadFile(filepath.Join(f.fake, "verify-evidence.txt"))
		return string(b), err == nil
	}

	ctl := newIcVerifyFixFiles(t, toml, files)
	_ = ctl.icRunPlain()
	if ev, ok := evidence(ctl); !ok || !strings.Contains(ev, "LOCKWRITE:OK") || !strings.Contains(ev, "HOME:SHARED") {
		t.Fatalf("control: unsandboxed verify commands should share one export and home; evidence (present=%v):\n%s", ok, ev)
	}

	f := newIcVerifyFixFiles(t, toml, files)
	icMustRun(t, "IC-VERIFY-ISOLATION", f.icRunSB())
	if r, _ := f.status(); r.Status != "complete" {
		icFail(t, "IC-VERIFY-ISOLATION", "run status: want complete, got %q", r.Status)
	}
	ev, ok := evidence(f)
	if !ok {
		icFail(t, "IC-VERIFY-ISOLATION", "the verify probes left no evidence; the test proved nothing")
	}
	for _, bad := range []string{"LOCKWRITE:OK", "HOME:SHARED", "TREE:SHARED"} {
		if strings.Contains(ev, bad) {
			icFail(t, "IC-VERIFY-ISOLATION", "sandboxed verify commands are not isolated (%s):\n%s", bad, ev)
		}
	}
	for _, want := range []string{"LOCKWRITE:DENIED", "HOME:FRESH", "TREE:FRESH"} {
		if !strings.Contains(ev, want) {
			icFail(t, "IC-VERIFY-ISOLATION", "evidence lacks %s:\n%s", want, ev)
		}
	}
}

// TestIroncladRefusesSocketDirs: --sandbox-ro/--sandbox-rw of a directory
// holding a unix socket, of /tmp, or (read-write) of a directory on the
// orchestrator's PATH refuses the run. (A path that is itself a socket is
// the operator's explicit choice and is allowed; not tested here.)
// Clause: OPERATION_IRONCLAD/spec.md#IC-RO-REFUSE
func TestIroncladRefusesSocketDirs(t *testing.T) {
	icNeed(t, "bwrap")
	f := newSbFix(t, "1.a")
	sockDir := t.TempDir()
	icListen(t, "unix", filepath.Join(sockDir, "s.sock"))
	pathDir := t.TempDir()
	env := f.icEnv("PATH=" + pathDir + string(os.PathListSeparator) + os.Getenv("PATH"))
	for _, c := range [][]string{
		{"--sandbox-ro", sockDir},
		{"--sandbox-rw", "/tmp"},
		{"--sandbox-rw", pathDir},
	} {
		icRefused(t, "IC-RO-REFUSE", strings.Join(c, " "), f, f.icRun(env, f.icFlags("none", "host", c...)...))
	}
}
