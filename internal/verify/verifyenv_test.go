package verify

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
)

// veCount returns how many entries of env name, and the last value.
func veCount(env []string, name string) (int, string) {
	n, v := 0, ""
	for _, kv := range env {
		if k, val, _ := strings.Cut(kv, "="); k == name {
			n++
			v = val
		}
	}
	return n, v
}

// veCommand builds (never runs) the sandboxed command of tmpl and returns
// its environment and argv.
func veCommand(t *testing.T, tmpl sandbox.Profile) ([]string, []string) {
	t.Helper()
	home := t.TempDir()
	cmd, r, w, err := sandboxedCommand(tmpl, t.TempDir(), commandEnv(home), "true", filepath.Join(t.TempDir(), "out.log"), nil)
	if err != nil {
		t.Fatal(err)
	}
	syscall.Close(r)
	w.Close()
	return cmd.Env, cmd.Args
}

func veTemplate() sandbox.Profile {
	return sandbox.Profile{Bwrap: "/usr/bin/bwrap", System: []sandbox.Mount{{Src: "/usr", Dst: "/usr"}},
		Net: sandbox.NetHost, Shim: "/opt/gosplan/bin/gosplan", RootRO: true}
}

// TestSandboxedCommandPassEnv: a PassEnv variable set in this process
// reaches the command's environment once with its value; an unset or empty
// one does not; with a scope a passed DBUS_SESSION_BUS_ADDRESS appears once
// and is not unset inside.
func TestSandboxedCommandPassEnv(t *testing.T) {
	t.Setenv("VE_SET", "value-1")
	t.Setenv("VE_EMPTY", "")
	os.Unsetenv("VE_UNSET")
	tmpl := veTemplate()
	tmpl.PassEnv = []string{"VE_SET", "VE_EMPTY", "VE_UNSET"}
	env, argv := veCommand(t, tmpl)
	if n, v := veCount(env, "VE_SET"); n != 1 || v != "value-1" {
		t.Fatalf("VE_SET appears %d time(s) with %q in %q, want once with value-1", n, v, env)
	}
	for _, name := range []string{"VE_EMPTY", "VE_UNSET"} {
		if n, _ := veCount(env, name); n != 0 {
			t.Fatalf("%s (empty or unset here) is in the command's environment: %q", name, env)
		}
	}
	if strings.Contains(strings.Join(argv, " "), "value-1") {
		t.Fatalf("the value is in the argv: %q", argv)
	}
	if n, _ := veCount(env, "HOME"); n != 1 {
		t.Fatalf("HOME appears %d times", n)
	}

	// Control: without PassEnv the variable does not reach the command.
	env, _ = veCommand(t, veTemplate())
	if n, _ := veCount(env, "VE_SET"); n != 0 {
		t.Fatalf("control: without PassEnv VE_SET reached the command: %q", env)
	}

	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/run/user/1/bus")
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1")
	scoped := veTemplate()
	scoped.Scope = &sandbox.Scope{SystemdRun: "/usr/bin/systemd-run", Unit: "gosplan-R-run-0-verify", TasksMax: "40"}
	scoped.PassEnv = []string{"DBUS_SESSION_BUS_ADDRESS"}
	env, argv = veCommand(t, scoped)
	if n, v := veCount(env, "DBUS_SESSION_BUS_ADDRESS"); n != 1 || v != "unix:path=/run/user/1/bus" {
		t.Fatalf("with a scope DBUS_SESSION_BUS_ADDRESS appears %d time(s) (%q): %q", n, v, env)
	}
	s := strings.Join(argv, " ")
	if strings.Contains(s, "--unsetenv DBUS_SESSION_BUS_ADDRESS") || !strings.Contains(s, "--unsetenv XDG_RUNTIME_DIR") {
		t.Fatalf("scope argv unsets the wrong names: %s", s)
	}
}

// TestRunCommandUnsandboxedNoPassEnv: an unsandboxed command's environment
// is commandEnv, untouched by any variable of this process.
func TestRunCommandUnsandboxedNoPassEnv(t *testing.T) {
	t.Setenv("VE_SET", "value-2")
	dir, home := t.TempDir(), t.TempDir()
	out := filepath.Join(t.TempDir(), "out.log")
	r := runCommandIn(context.Background(), nil, dir, commandEnv(home), "env", time.Minute, out, nil)
	if r.ExitCode != 0 || r.Err != nil || r.SandboxErr != nil {
		t.Fatalf("%+v", r)
	}
	b, _ := os.ReadFile(out)
	if strings.Contains(string(b), "VE_SET") {
		t.Fatalf("an unsandboxed command sees VE_SET:\n%s", b)
	}
	if !strings.Contains(string(b), "HOME="+home) {
		t.Fatalf("unsandboxed env lacks its HOME:\n%s", b)
	}
}

// veSockprobe builds conformance/sockprobe into a directory of its own.
func veSockprobe(t *testing.T) (dir, bin string) {
	t.Helper()
	dir = t.TempDir()
	bin = filepath.Join(dir, "sockprobe")
	cmd := exec.Command("go", "build", "-o", bin, "github.com/MaxwellIsaacs/gosplan/conformance/sockprobe")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("infra: build sockprobe: %v\n%s", err, out)
	}
	return dir, bin
}

// veListen answers every connection on a unix socket at path with one byte.
func veListen(t *testing.T, path string) {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("infra: listen %s: %v", path, err)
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
}

// veRun runs shell in tmpl with a fresh export dir and home.
func veRun(t *testing.T, tmpl *sandbox.Profile, shell string) (cmdOutcome, string) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out.log")
	r := runCommandIn(context.Background(), tmpl, t.TempDir(), commandEnv(t.TempDir()), shell, time.Minute, out, nil)
	b, _ := os.ReadFile(out)
	return r, string(b)
}

// TestVerifySocketReachable: a command connects to a socket bound by a
// read-write mount at its host path; without the mount the path does not
// exist inside.
func TestVerifySocketReachable(t *testing.T) {
	base := vsbProfile(t)
	probeDir, probe := veSockprobe(t)
	sock := filepath.Join(t.TempDir(), "v.sock")
	veListen(t, sock)
	tmpl := *base
	tmpl.Mounts = []sandbox.Mount{{Src: probeDir, Dst: probeDir}, {Src: sock, Dst: sock, RW: true}}
	r, out := veRun(t, &tmpl, "'"+probe+"' dial '"+sock+"'")
	if r.SandboxErr != nil || r.ExitCode != 0 {
		t.Fatalf("dial through the socket mount: %+v\n%s", r, out)
	}

	ctl := *base
	ctl.Mounts = []sandbox.Mount{{Src: probeDir, Dst: probeDir}}
	r, out = veRun(t, &ctl, "test -e '"+sock+"' && echo SEEN; '"+probe+"' dial '"+sock+"'")
	if r.SandboxErr != nil || r.ExitCode == 0 || strings.Contains(out, "SEEN") {
		t.Fatalf("control: without the mount the socket must not exist inside and the dial fail: %+v\n%s", r, out)
	}
}

// TestVerifySocketVanished: a socket removed before the command makes the
// sandbox fail to start it: a SandboxErr (could not verify), never an exit
// code.
func TestVerifySocketVanished(t *testing.T) {
	base := vsbProfile(t)
	sock := filepath.Join(t.TempDir(), "gone.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	os.Remove(sock)
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Fatalf("infra: socket still there: %v", err)
	}
	tmpl := *base
	tmpl.Mounts = []sandbox.Mount{{Src: sock, Dst: sock, RW: true}}
	r, out := veRun(t, &tmpl, "exit 0")
	if r.SandboxErr == nil {
		t.Fatalf("a vanished verify socket must be a SandboxErr, got %+v\n%s", r, out)
	}
	if r.ExitCode != -1 || !strings.Contains(r.SandboxErr.Error(), "sandbox did not start the command") {
		t.Fatalf("want exit -1 and \"sandbox did not start the command\", got %+v", r)
	}
}
