//go:build linux && (amd64 || arm64)

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// shimHelperSrc tries to add a key to the session (@s) and user (@u)
// keyrings and reads its session keyring id, printing one JSON object.
const shimHelperSrc = `package main

import (
	"encoding/json"
	"os"
	"syscall"
	"unsafe"
)

func errStr(e syscall.Errno) string {
	if e == 0 {
		return ""
	}
	return e.Error()
}

func addKey(ring int32) string {
	typ, _ := syscall.BytePtrFromString("user")
	desc, _ := syscall.BytePtrFromString("gosplan-shim-test")
	payload := []byte("x")
	key, _, e := syscall.Syscall6(syscall.SYS_ADD_KEY, uintptr(unsafe.Pointer(typ)), uintptr(unsafe.Pointer(desc)),
		uintptr(unsafe.Pointer(&payload[0])), uintptr(len(payload)), uintptr(ring), 0)
	if e == 0 {
		syscall.Syscall(syscall.SYS_KEYCTL, 9, key, uintptr(ring)) // KEYCTL_UNLINK
	}
	return errStr(e)
}

func main() {
	var s int32 = -3 // KEY_SPEC_SESSION_KEYRING
	var u int32 = -4 // KEY_SPEC_USER_KEYRING
	id, _, e := syscall.Syscall(syscall.SYS_KEYCTL, 0, uintptr(s), 0) // KEYCTL_GET_KEYRING_ID
	json.NewEncoder(os.Stdout).Encode(map[string]any{
		"session": addKey(s), "user": addKey(u),
		"id": int32(id), "id_err": errStr(e),
	})
}
`

var (
	shimOnce sync.Once
	shimBin  string
	shimHelp string
	shimErr  error
)

// shimBuild builds this gosplan and the keyring helper once per test binary.
func shimBuild(t *testing.T) (gosplan, helper string) {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("infra: go not found on PATH")
	}
	shimOnce.Do(func() {
		dir, err := os.MkdirTemp("", "gosplan-shim-test-*")
		if err != nil {
			shimErr = err
			return
		}
		shimBin = filepath.Join(dir, "gosplan")
		shimHelp = filepath.Join(dir, "keyhelper")
		if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(shimHelperSrc), 0o644); err != nil {
			shimErr = err
			return
		}
		for _, b := range []struct{ out, pkg, dir string }{{shimBin, ".", ""}, {shimHelp, "main.go", dir}} {
			cmd := exec.Command(goBin, "build", "-o", b.out, b.pkg)
			cmd.Dir = b.dir
			cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off")
			if out, err := cmd.CombinedOutput(); err != nil {
				shimErr = errors.New(err.Error() + "\n" + string(out))
				return
			}
		}
	})
	if shimErr != nil {
		t.Fatalf("build: %v", shimErr)
	}
	return shimBin, shimHelp
}

type shimResult struct {
	Session string `json:"session"`
	User    string `json:"user"`
	ID      int32  `json:"id"`
	IDErr   string `json:"id_err"`
}

func shimRunHelper(t *testing.T, argv ...string) shimResult {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%q: %v\n%s", argv, err, stderr.String())
	}
	var r shimResult
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("helper output %q: %v", out, err)
	}
	return r
}

func TestShimBlocksKeyrings(t *testing.T) {
	gosplan, helper := shimBuild(t)

	// Control: without the shim the helper reaches the keyrings.
	ctl := shimRunHelper(t, helper)
	if ctl.Session != "" || ctl.IDErr != "" {
		t.Fatalf("infra: the host has no usable session keyring (add_key: %q, keyctl: %q)", ctl.Session, ctl.IDErr)
	}
	spec := shimKeySpecSession
	mine, _, e := syscall.Syscall(syscall.SYS_KEYCTL, 0, uintptr(spec), 0)
	if e != 0 {
		t.Fatalf("infra: keyctl(KEYCTL_GET_KEYRING_ID, @s): %v", e)
	}

	r := shimRunHelper(t, gosplan, "sandbox-exec", "--", helper)
	eperm := syscall.EPERM.Error()
	if r.Session != eperm || r.User != eperm {
		t.Fatalf("add_key under the shim: session %q, user %q; want %q for both", r.Session, r.User, eperm)
	}
	// keyctl itself is filtered (EPERM); if it ever answers, the id must
	// not be the test process's own session keyring.
	if r.IDErr == "" && r.ID == int32(mine) {
		t.Fatalf("the shim's session keyring %d is the caller's", r.ID)
	}
	if r.IDErr != "" && r.IDErr != eperm {
		t.Fatalf("keyctl under the shim: %q, want %q", r.IDErr, eperm)
	}
}

// shimKeySpecSession is KEY_SPEC_SESSION_KEYRING (include/uapi/linux/keyctl.h).
const shimKeySpecSession int32 = -3

func TestShimRefusesBadArgv(t *testing.T) {
	gosplan, _ := shimBuild(t)
	for _, args := range [][]string{
		{"sandbox-exec", "--", "true"},
		{"sandbox-exec", "--"},
		{"sandbox-exec", "/bin/true"},
		{"sandbox-exec"},
	} {
		cmd := exec.Command(gosplan, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err := cmd.Run()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != exitShim {
			t.Fatalf("%q: %v, want exit %d", args, err, exitShim)
		}
		if msg := stderr.String(); !strings.HasPrefix(msg, "gosplan sandbox-exec: ") || strings.Count(msg, "\n") != 1 {
			t.Fatalf("%q: stderr %q, want one gosplan sandbox-exec: line", args, msg)
		}
	}
}

func TestShimExecFailureExits125(t *testing.T) {
	gosplan, _ := shimBuild(t)
	err := exec.Command(gosplan, "sandbox-exec", "--", filepath.Join(t.TempDir(), "missing")).Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != exitShim {
		t.Fatalf("exec of a missing binary: %v, want exit %d", err, exitShim)
	}
}
