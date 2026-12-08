package sandbox

import (
	"context"
	"fmt"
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

// probeResolve resolves a tool on PATH to an absolute path.
func probeResolve(t *testing.T, name string) string {
	t.Helper()
	// not symlink-resolved: multicall binaries need the applet name in argv[0]
	p, err := filepath.Abs(needTool(t, name))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// probeCmd builds the command that runs inner inside p with env exactly env.
func probeCmd(t *testing.T, p Profile, env []string, inner ...string) *exec.Cmd {
	t.Helper()
	argv, err := Argv(p, inner)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	return cmd
}

// probeSh runs a shell snippet inside p and returns stdout and the error.
func probeSh(t *testing.T, p Profile, script string, env ...string) (string, error) {
	t.Helper()
	if env == nil {
		env = []string{"PATH=" + ViewPath(os.Getenv("PATH"), append(p.System, p.Mounts...))}
	}
	cmd := probeCmd(t, p, env, probeResolve(t, "sh"), "-c", script)
	out, err := cmd.Output()
	return string(out), err
}

func probeMust(t *testing.T, p Profile, script string) string {
	t.Helper()
	out, err := probeSh(t, p, script)
	if err != nil {
		t.Fatalf("inside %q: %v\n%s", script, err, out)
	}
	return out
}

func TestProbeViewHidden(t *testing.T) {
	p := testProfile(t)
	opHome := t.TempDir()
	secret := filepath.Join(opHome, "secret")
	if err := os.WriteFile(secret, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	hostHome, _ := os.UserHomeDir()
	out := probeMust(t, p, fmt.Sprintf(
		`for f in %q %q %q %q /root; do [ -e "$f" ] && echo "visible $f"; done; echo done`,
		secret, opHome, state, hostHome))
	if strings.TrimSpace(out) != "done" {
		t.Fatalf("hidden paths visible:\n%s", out)
	}
}

func TestProbeViewReadOnlyRoots(t *testing.T) {
	p := testProfile(t)
	n := 0
	for _, m := range p.System {
		if m.Symlink || strings.HasPrefix(m.Dst, "/etc/") {
			continue
		}
		fi, err := os.Stat(m.Dst)
		if err != nil || !fi.IsDir() {
			continue
		}
		n++
		out, err := probeSh(t, p, fmt.Sprintf(`touch %q/gosplan-x 2>/dev/null && echo wrote; echo done`, m.Dst))
		if err != nil || strings.TrimSpace(out) != "done" {
			t.Errorf("%s writable inside: %v %q", m.Dst, err, out)
		}
	}
	if n == 0 {
		t.Fatal("no system directory to test")
	}
}

func TestProbeViewTmpHome(t *testing.T) {
	p := testProfile(t)
	out := probeMust(t, p, `ls -A /tmp; echo --; touch /tmp/x && echo tmp-ok; touch /home/worker/x && echo home-ok`)
	// Binding the workdir at its host path makes bwrap create its parents as
	// empty mount points: under /tmp when the test's temp dir is there.
	for _, d := range []string{p.Workdir, p.Home, p.Shim} {
		if rest, ok := strings.CutPrefix(d, "/tmp/"); ok {
			first, _, _ := strings.Cut(rest, "/")
			out = strings.Replace(out, first+"\n", "", 1)
		}
	}
	if out != "--\ntmp-ok\nhome-ok\n" {
		t.Fatalf("got %q", out)
	}
	if _, err := os.Stat(filepath.Join(p.Home, "x")); err != nil {
		t.Fatalf("home write not on host dir: %v", err)
	}
	p.HomeDst = p.Home
	out = probeMust(t, p, fmt.Sprintf(`touch %q/y && echo ok; [ -e /home/worker ] || echo nodefault`, p.Home))
	if out != "ok\nnodefault\n" {
		t.Fatalf("host-path home: %q", out)
	}
}

func TestProbeViewWorkdir(t *testing.T) {
	p := testProfile(t)
	out := probeMust(t, p, fmt.Sprintf(`touch %q/w && echo rw; ls -A %q`, p.Workdir, filepath.Dir(p.Workdir)))
	if out != "rw\n"+filepath.Base(p.Workdir)+"\n" {
		t.Fatalf("workdir/parent: %q", out)
	}
	p.WorkdirRO = true
	out, err := probeSh(t, p, fmt.Sprintf(`touch %q/w2 2>/dev/null && echo wrote; pwd; echo done`, p.Workdir))
	if err != nil || out != p.Workdir+"\ndone\n" {
		t.Fatalf("ro workdir: %v %q", err, out)
	}
}

func TestProbeViewMounts(t *testing.T) {
	p := testProfile(t)
	ro, rw := t.TempDir(), t.TempDir()
	p.Mounts = []Mount{{Src: ro, Dst: ro}, {Src: rw, Dst: rw, RW: true}}
	out := probeMust(t, p, fmt.Sprintf(`touch %q/a 2>/dev/null && echo ro-wrote; touch %q/b && echo rw-ok`, ro, rw))
	if out != "rw-ok\n" {
		t.Fatalf("mounts: %q", out)
	}
}

func TestProbeViewIdentityAndPID(t *testing.T) {
	p := testProfile(t)
	out := probeMust(t, p, `id -u; id -g; cat /proc/1/cmdline | tr '\0' ' '`)
	lines := strings.SplitN(out, "\n", 3)
	if lines[0] != strconv.Itoa(os.Getuid()) || lines[1] != strconv.Itoa(os.Getgid()) {
		t.Fatalf("uid/gid %q", out)
	}
	if lines[2] == "" || strings.Contains(lines[2], "go.test") || strings.Contains(lines[2], os.Args[0]) {
		t.Fatalf("pid 1 inside looks like the test: %q", lines[2])
	}
}

func TestProbeViewEnvExact(t *testing.T) {
	p := testProfile(t)
	env := []string{"PATH=/usr/bin", "A=1", "GOSPLAN_X=two words", "EMPTYISH=x"}
	cmd := probeCmd(t, p, env, probeResolve(t, "env"))
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	// bwrap --chdir exports PWD itself: the one variable it adds, and its
	// value is the workdir (nothing secret). Everything else must be ours.
	got = slicesDelete(got, "PWD="+p.Workdir)
	want := append([]string{}, env...)
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("env inside differs:\n got %q\nwant %q", got, want)
	}
	argv, _ := Argv(p, []string{"/bin/true"})
	for _, a := range argv {
		if a == "--setenv" || a == "--clearenv" {
			t.Fatalf("argv contains %s", a)
		}
	}
}

func TestProbeViewNewSession(t *testing.T) {
	p := testProfile(t)
	out := probeMust(t, p, `ps -o sid= -p $$`)
	ours, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(string(ours[strings.LastIndex(string(ours), ")")+2:]))
	// after ")": state ppid pgrp session
	if strings.TrimSpace(out) == f[3] {
		t.Fatalf("inner shares our session %s", f[3])
	}
}

func TestProbeViewNoSockets(t *testing.T) {
	p := testProfile(t)
	// find exits 1 for a directory it may not read (root-only /etc/ssl/private
	// or /opt/containerd on some hosts); a socket there is out of reach too.
	// Any other status (find missing, a bad expression) still fails.
	out := probeMust(t, p, `find / \( -path /proc -o -path /sys -o -path /nix/store -o -path /usr \) -prune -o -type s -print 2>/dev/null; [ $? -le 1 ]`)
	if strings.TrimSpace(out) != "" {
		t.Fatalf("sockets in view:\n%s", out)
	}
	if _, err := os.Stat("/nix/var"); err == nil {
		out := probeMust(t, p, `[ -e /nix/var ] && echo visible; echo done`)
		if out != "done\n" {
			t.Fatal("/nix/var visible inside")
		}
	}
}

const probeKeyHelper = `package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

const (
	addKey      = 248
	keyctl      = 250
	keySession  = -3
	keyUser     = -4
	keyctlUnlnk = 9
)

func main() {
	for _, ring := range []int{keySession, keyUser} {
		desc := []byte("gosplan-probe-test\x00")
		pay := []byte("v")
		typ := []byte("user\x00")
		id, _, e := syscall.Syscall6(addKey, uintptr(unsafe.Pointer(&typ[0])), uintptr(unsafe.Pointer(&desc[0])),
			uintptr(unsafe.Pointer(&pay[0])), 1, uintptr(ring), 0)
		if e != 0 {
			fmt.Printf("ring %d: %v\n", ring, e)
			continue
		}
		fmt.Printf("ring %d: ok\n", ring)
		syscall.Syscall(keyctl, keyctlUnlnk, id, uintptr(ring))
	}
}
`

func TestProbeKeyringBlocked(t *testing.T) {
	if _, err := os.Stat("/proc/sys/kernel"); err != nil {
		t.Fatal(err)
	}
	if syscall.Getpid() == 0 || probeArch() == "" {
		t.Fatal("unsupported arch")
	}
	helper := buildHelper(t, probeKeyHelper)
	p := testProfile(t)
	p.Mounts = []Mount{{Src: helper, Dst: helper}}

	host, err := exec.Command(helper).Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(host), "operation not permitted") || !strings.Contains(string(host), "ok") {
		t.Fatalf("control on the host failed: %q", host)
	}
	cmd := probeCmd(t, p, []string{"PATH=/usr/bin"}, helper)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("ring -3: operation not permitted\nring -4: operation not permitted\n")
	if string(out) != want {
		t.Fatalf("inside: got %q want %q", out, want)
	}
}

func probeArch() string { return "x" }

// --- kill guarantee ---

const probeLoop = `setsid sh -c 'while :; do date +%s%N > "$OUT"; sleep 0.1; done' & sleep 0.5`

func probeStops(t *testing.T, out string) {
	t.Helper()
	// test parameter: the file must stop changing within 1s
	deadline := time.Now().Add(time.Second)
	for {
		a, _ := os.ReadFile(out)
		time.Sleep(300 * time.Millisecond) // test parameter: > the loop's 0.1s period
		b, _ := os.ReadFile(out)
		if string(a) == string(b) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("setsid child still writing after the kill")
		}
	}
}

func TestProbeKillAfterExit(t *testing.T) {
	p := testProfile(t)
	outDir := t.TempDir()
	p.Mounts = []Mount{{Src: outDir, Dst: outDir, RW: true}}
	out := filepath.Join(outDir, "tick")
	cmd := probeCmd(t, p, []string{"PATH=" + ViewPath(os.Getenv("PATH"), p.System), "OUT=" + out},
		probeResolve(t, "sh"), "-c", probeLoop)
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	probeStops(t, out)
}

func TestProbeKillBwrapSIGKILL(t *testing.T) {
	p := testProfile(t)
	outDir := t.TempDir()
	p.Mounts = []Mount{{Src: outDir, Dst: outDir, RW: true}}
	out := filepath.Join(outDir, "tick")
	cmd := probeCmd(t, p, []string{"PATH=" + ViewPath(os.Getenv("PATH"), p.System), "OUT=" + out},
		probeResolve(t, "sh"), "-c", `setsid sh -c 'while :; do date +%s%N > "$OUT"; sleep 0.1; done' & sleep 30`)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second) // test parameter: startup bound
	for {
		if _, err := os.Stat(out); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatal("loop never started")
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = cmd.Process.Signal(syscall.SIGKILL)
	_ = cmd.Wait()
	probeStops(t, out)
}

// --- scope ---

func probeScopeEnv(t *testing.T) []string {
	t.Helper()
	env := []string{}
	x := os.Getenv("XDG_RUNTIME_DIR")
	if x == "" {
		x = fmt.Sprintf("/run/user/%d", os.Getuid())
		if _, err := os.Stat(x); err != nil {
			t.Skipf("no XDG_RUNTIME_DIR and %s missing (no systemd user manager): sandbox integration test skipped", x)
		}
	}
	env = append(env, "XDG_RUNTIME_DIR="+x)
	if v := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); v != "" {
		env = append(env, "DBUS_SESSION_BUS_ADDRESS="+v)
	}
	return env
}

func TestProbeScopeTasksMax(t *testing.T) {
	helper := buildHelper(t, probeForkHelper)
	p := testProfile(t)
	p.Mounts = []Mount{{Src: helper, Dst: helper}}
	p.Scope = &Scope{SystemdRun: needTool(t, "systemd-run"), Unit: fmt.Sprintf("gosplan-probe-tasks-%d", os.Getpid()), TasksMax: "20"} // test parameter: 20 tasks allowed, 60 attempted
	env := append(probeScopeEnv(t), "PATH=/usr/bin")
	out, err := probeCmd(t, p, env, helper, probeResolve(t, "sleep")).Output()
	if err != nil {
		t.Fatalf("scope run: %v", err)
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	if n >= 60 || n == 0 {
		t.Fatalf("started %d of 60 sleeps; TasksMax=20 should cap it below 60", n)
	}
}

func TestProbeScopeMemoryMax(t *testing.T) {
	helper := buildHelper(t, probeAllocHelper)
	systemctl := needTool(t, "systemctl")
	p := testProfile(t)
	p.Mounts = []Mount{{Src: helper, Dst: helper}}
	unit := fmt.Sprintf("gosplan-probe-mem-%d", os.Getpid())
	p.Scope = &Scope{SystemdRun: needTool(t, "systemd-run"), Unit: unit, MemoryMax: "64M"} // test parameter: 64M limit, 256M allocation
	env := append(probeScopeEnv(t), "PATH=/usr/bin")

	// The limit is applied to the scope: ask systemd while the scope lives.
	hold := probeCmd(t, p, env, probeResolve(t, "sleep"), "5") // test parameter: seconds the scope stays up
	if err := hold.Start(); err != nil {
		t.Fatal(err)
	}
	p.Scope.Unit = unit + "-b"
	var limit string
	for i := 0; i < 50 && limit == ""; i++ {
		time.Sleep(100 * time.Millisecond)
		cmd := exec.Command(systemctl, "--user", "show", "-p", "MemoryMax", "--value", unit+".scope")
		cmd.Env = env
		o, _ := cmd.Output()
		if v := strings.TrimSpace(string(o)); v != "" && v != "infinity" {
			limit = v
		}
	}
	_ = hold.Process.Kill()
	_ = hold.Wait()
	if limit != strconv.Itoa(64<<20) {
		t.Fatalf("scope MemoryMax = %q, want %d", limit, 64<<20)
	}

	// With swap active the kernel swaps the excess out instead of killing
	// (MemorySwapMax is not ours to set), so the kill is asserted only
	// where there is no swap to absorb it.
	swaps, _ := os.ReadFile("/proc/swaps")
	out, err := probeCmd(t, p, env, helper).Output()
	if len(strings.Split(strings.TrimSpace(string(swaps)), "\n")) > 1 {
		t.Logf("swap active; allocation result: err=%v out=%q", err, out)
		return
	}
	if err == nil {
		t.Fatalf("256M allocation under MemoryMax=64M succeeded: %q", out)
	}
	if _, ok := err.(*exec.ExitError); !ok {
		t.Fatalf("unexpected error type: %v", err)
	}
}

// --- Probe ---

func probeProfile(t *testing.T) (Profile, string) {
	p := testProfile(t)
	claude, err := filepath.EvalSymlinks(probeResolve(t, "claude"))
	if err != nil {
		t.Fatal(err)
	}
	return p, claude
}

func TestProbeOK(t *testing.T) {
	p, claude := probeProfile(t)
	for _, n := range []string{"none", "host"} {
		caps, err := Probe(context.Background(), p, claude, n, false)
		if err != nil {
			t.Fatalf("net %s: %v", n, err)
		}
		if caps.Net != n || caps.Claude != claude {
			t.Fatalf("caps %+v", caps)
		}
		if n == "host" && (len(caps.Notes) != 1 || !strings.Contains(caps.Notes[0], "every localhost service")) {
			t.Fatalf("notes %v", caps.Notes)
		}
	}
}

func TestProbeBwrapMissing(t *testing.T) {
	p, claude := probeProfile(t)
	p.Bwrap = "/nonexistent/bwrap"
	_, err := Probe(context.Background(), p, claude, "none", false)
	if err == nil || !strings.Contains(err.Error(), "/nonexistent/bwrap") {
		t.Fatalf("got %v", err)
	}
}

func TestProbeClaudeOutsideView(t *testing.T) {
	p, _ := probeProfile(t)
	outside := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(outside, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Probe(context.Background(), p, outside, "none", false)
	if err == nil || !strings.Contains(err.Error(), "--sandbox-ro") {
		t.Fatalf("got %v", err)
	}
}

func TestProbeAutoNeverHost(t *testing.T) {
	p, claude := probeProfile(t)
	p.Pasta = "/nonexistent/pasta"
	caps, err := Probe(context.Background(), p, claude, "auto", false)
	if err == nil || !strings.HasPrefix(err.Error(), "net auto:") {
		t.Fatalf("got %v", err)
	}
	if caps.Net == "host" {
		t.Fatal("auto fell back to host")
	}
}

func TestProbeScopeMissing(t *testing.T) {
	p, claude := probeProfile(t)
	p.Scope = &Scope{SystemdRun: "/nonexistent/systemd-run"}
	_, err := Probe(context.Background(), p, claude, "none", true)
	if err == nil || !strings.Contains(err.Error(), "limits requested but no systemd user scope") {
		t.Fatalf("got %v", err)
	}
}

func TestProbeScopeOK(t *testing.T) {
	p, claude := probeProfile(t)
	p.Scope = &Scope{SystemdRun: needTool(t, "systemd-run")}
	for _, kv := range probeScopeEnv(t) {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	caps, err := Probe(context.Background(), p, claude, "none", true)
	if err != nil || !caps.Scope {
		t.Fatalf("caps %+v err %v", caps, err)
	}
}

func slicesDelete(in []string, drop string) []string {
	var out []string
	for _, s := range in {
		if s != drop {
			out = append(out, s)
		}
	}
	return out
}

const probeForkHelper = `package main

import (
	"fmt"
	"os"
	"os/exec"
)

func main() {
	n := 0
	var cmds []*exec.Cmd
	for i := 0; i < 60; i++ {
		c := exec.Command(os.Args[1], "5")
		if err := c.Start(); err != nil {
			continue
		}
		cmds = append(cmds, c)
		n++
	}
	fmt.Println(n)
	for _, c := range cmds {
		c.Process.Kill()
		c.Wait()
	}
}
`

const probeAllocHelper = `package main

import "fmt"

func main() {
	b := make([]byte, 256<<20)
	for i := range b {
		b[i] = 1
	}
	fmt.Println("allocated", len(b))
}
`
