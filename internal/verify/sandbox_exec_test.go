package verify

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
)

var (
	vsbGosplanOnce sync.Once
	vsbGosplanBin  string
	vsbGosplanErr  error
)

// vsbGosplan builds the real gosplan binary once: it is the sandbox shim.
func vsbGosplan(t *testing.T) string {
	t.Helper()
	vsbGosplanOnce.Do(func() {
		dir, err := os.MkdirTemp("", "vsb-gosplan-")
		if err != nil {
			vsbGosplanErr = err
			return
		}
		vsbGosplanBin = filepath.Join(dir, "gosplan")
		out, err := exec.Command("go", "build", "-o", vsbGosplanBin, "github.com/MaxwellIsaacs/gosplan/cmd/gosplan").CombinedOutput()
		if err != nil {
			vsbGosplanErr = &exec.ExitError{Stderr: out}
			t.Logf("go build: %v\n%s", err, out)
		}
	})
	if vsbGosplanErr != nil {
		t.Fatalf("infra: cannot build gosplan: %v", vsbGosplanErr)
	}
	return vsbGosplanBin
}

// vsbProfile is a working sandbox template; it skips the test when bwrap is
// missing or cannot start (a machine without the sandbox tools).
func vsbProfile(t *testing.T) *sandbox.Profile {
	t.Helper()
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not found on PATH: sandbox integration test skipped")
	}
	if out, err := exec.Command(bwrap, "--ro-bind", "/", "/", "true").CombinedOutput(); err != nil {
		t.Skipf("bwrap cannot start a sandbox on this host (%v: %s): sandbox integration test skipped", err, strings.TrimSpace(string(out)))
	}
	return &sandbox.Profile{
		Bwrap:  bwrap,
		System: sandbox.SystemMounts(),
		Net:    sandbox.NetHost,
		UID:    os.Getuid(), GID: os.Getgid(),
		Shim: vsbGosplan(t),
	}
}

func vsbUse(t *testing.T, p *sandbox.Profile) {
	t.Helper()
	UseSandbox(p)
	t.Cleanup(func() { UseSandbox(nil) })
}

// vsbRun runs shell in a fresh dir with a fresh home.
func vsbRun(t *testing.T, shell string, timeout time.Duration) (cmdOutcome, string, string) {
	t.Helper()
	dir, home := t.TempDir(), t.TempDir()
	out := runCommand(context.Background(), dir, commandEnv(home), shell, timeout,
		filepath.Join(t.TempDir(), "out.log"), nil)
	return out, dir, home
}

func TestVsbSandboxedCommandMatchesUnsandboxed(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
	snippet := "echo hi > out.txt; cat '" + secret + "'"

	// Control: unsandboxed reads the secret.
	UseSandbox(nil)
	out, dir, _ := vsbRun(t, snippet, time.Minute)
	if out.ExitCode != 0 || out.SandboxErr != nil {
		t.Fatalf("control: %+v", out)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "out.txt")); string(b) != "hi\n" {
		t.Fatalf("control out.txt = %q", b)
	}

	vsbUse(t, vsbProfile(t))
	out, dir, _ = vsbRun(t, snippet, time.Minute)
	if out.SandboxErr != nil || out.Err != nil {
		t.Fatalf("sandbox error: %+v", out)
	}
	if out.ExitCode == 0 {
		t.Errorf("secret outside the view was readable")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "out.txt")); string(b) != "hi\n" {
		t.Errorf("out.txt = %q", b)
	}

	out, _, _ = vsbRun(t, "echo hi > out.txt", time.Minute)
	if out.ExitCode != 0 || out.SandboxErr != nil {
		t.Errorf("plain command: %+v", out)
	}

	UseSandbox(nil)
	out, _, _ = vsbRun(t, snippet, time.Minute)
	if out.ExitCode != 0 {
		t.Errorf("UseSandbox(nil) did not restore unsandboxed behaviour: %+v", out)
	}
}

func TestVsbHomeWritable(t *testing.T) {
	vsbUse(t, vsbProfile(t))
	out, _, home := vsbRun(t, `echo x > "$HOME/f" && test "$(cat $HOME/f)" = x`, time.Minute)
	if out.ExitCode != 0 || out.SandboxErr != nil {
		t.Fatalf("%+v", out)
	}
	if _, err := os.Stat(filepath.Join(home, "f")); err != nil {
		t.Errorf("home write not visible on host: %v", err)
	}
}

func TestVsbSetsidChildDiesWithAttempt(t *testing.T) {
	vsbUse(t, vsbProfile(t))
	out, dir, _ := vsbRun(t, `(setsid sh -c 'sleep 1; echo x > marker' >/dev/null 2>&1 &); exit 0`, time.Minute)
	if out.ExitCode != 0 || out.SandboxErr != nil {
		t.Fatalf("%+v", out)
	}
	time.Sleep(2 * time.Second) // policy: past the child's 1s sleep
	if _, err := os.Stat(filepath.Join(dir, "marker")); err == nil {
		t.Fatal("a setsid child outlived the command")
	}
}

func TestVsbNonZeroExitIsNotSandboxErr(t *testing.T) {
	vsbUse(t, vsbProfile(t))
	out, _, _ := vsbRun(t, "exit 7", time.Minute)
	if out.SandboxErr != nil || out.ExitCode != 7 {
		t.Fatalf("%+v", out)
	}
}

func TestVsbMissingBwrapIsSandboxErr(t *testing.T) {
	p := vsbProfile(t)
	p.Bwrap = "/nonexistent/bwrap"
	vsbUse(t, p)
	out, _, _ := vsbRun(t, "true", time.Minute)
	if out.SandboxErr == nil || out.ExitCode != -1 {
		t.Fatalf("%+v", out)
	}
}

func TestVsbBwrapFailingBeforeCommandIsSandboxErr(t *testing.T) {
	p := vsbProfile(t)
	p.Mounts = []sandbox.Mount{{Src: "/nonexistent/vsb-src", Dst: "/vsb"}}
	vsbUse(t, p)
	out, _, _ := vsbRun(t, "true", time.Minute)
	if out.SandboxErr == nil || out.ExitCode != -1 {
		t.Fatalf("%+v", out)
	}
	if !strings.Contains(out.SandboxErr.Error(), "vsb-src") {
		t.Errorf("error should carry bwrap's first line: %v", out.SandboxErr)
	}
}

func TestVsbArgvErrorIsSandboxErr(t *testing.T) {
	p := vsbProfile(t)
	p.Net = "bogus"
	vsbUse(t, p)
	out, _, _ := vsbRun(t, "true", time.Minute)
	if out.SandboxErr == nil || out.ExitCode != -1 {
		t.Fatalf("%+v", out)
	}
}

func TestVsbReadOnlyBind(t *testing.T) {
	vsbUse(t, vsbProfile(t))
	dir, home := t.TempDir(), t.TempDir()
	locked := filepath.Join(dir, "locked.txt")
	if err := os.WriteFile(locked, []byte("orig"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := runCommand(context.Background(), dir, commandEnv(home), "echo x >> locked.txt", time.Minute,
		filepath.Join(t.TempDir(), "o.log"), []string{locked})
	if out.SandboxErr != nil || out.ExitCode == 0 {
		t.Fatalf("write to a read-only bind should fail: %+v", out)
	}
	if b, _ := os.ReadFile(locked); string(b) != "orig" {
		t.Errorf("locked file changed: %q", b)
	}
}

func TestVsbLoadSandboxProfileErrors(t *testing.T) {
	dir := t.TempDir()
	put := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, path := range map[string]string{
		"missing":     filepath.Join(dir, "nope.json"),
		"bad json":    put("bad.json", "{"),
		"empty bwrap": put("e.json", `{"net":"host"}`),
		"rel bwrap":   put("r.json", `{"bwrap":"bwrap","net":"host"}`),
		"bad net":     put("n.json", `{"bwrap":"/usr/bin/bwrap","net":"lan"}`),
	} {
		if _, err := LoadSandboxProfile(path); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	p, err := LoadSandboxProfile(put("ok.json", `{"bwrap":"/usr/bin/bwrap","net":"none"}`))
	if err != nil || p.Net != "none" {
		t.Errorf("valid profile: %v %+v", err, p)
	}
}
