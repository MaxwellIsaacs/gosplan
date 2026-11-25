package sandbox

// Shared test helpers of package sandbox (OPERATION_IRONCLAD task 1.a).
// Every task adding tests to this package uses these and never redefines
// them.

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// needTool resolves name on PATH or fails the test as an infrastructure
// error. Never a skip.
func needTool(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("infra: %s not found on PATH", name)
	}
	return p
}

// buildHelper writes src as a main package to a temp dir, builds it with
// CGO_ENABLED=0 and returns the binary's path. src is built as a single
// file outside any module, so it may import the standard library only.
func buildHelper(t *testing.T, src string) string {
	t.Helper()
	goBin := needTool(t, "go")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "helper")
	cmd := exec.Command(goBin, "build", "-o", bin, "main.go")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build helper: %v\n%s", err, out)
	}
	return bin
}

var (
	shimOnce sync.Once
	shimPath string
	shimErr  error
	shimOut  []byte
)

// testGosplan builds ./cmd/gosplan once per test binary and returns its
// absolute, symlink-free path.
func testGosplan(t *testing.T) string {
	t.Helper()
	goBin := needTool(t, "go")
	shimOnce.Do(func() {
		dir, err := os.MkdirTemp("", "gosplan-sandbox-test-*")
		if err != nil {
			shimErr = err
			return
		}
		dir, err = filepath.EvalSymlinks(dir)
		if err != nil {
			shimErr = err
			return
		}
		shimPath = filepath.Join(dir, "gosplan")
		cmd := exec.Command(goBin, "build", "-o", shimPath, "../../cmd/gosplan")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		shimOut, shimErr = cmd.CombinedOutput()
	})
	if shimErr != nil {
		t.Fatalf("build gosplan: %v\n%s", shimErr, shimOut)
	}
	return shimPath
}

// testProfile is a runnable worker-shaped profile: the host's system
// mounts, a temp workdir and home, no network, the operator's uid/gid, and
// a gosplan built from ./cmd/gosplan as the shim.
func testProfile(t *testing.T) Profile {
	t.Helper()
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return Profile{
		Bwrap:   needTool(t, "bwrap"),
		System:  SystemMounts(),
		Workdir: work,
		Home:    home,
		Net:     NetNone,
		UID:     os.Getuid(),
		GID:     os.Getgid(),
		Shim:    testGosplan(t),
	}
}
