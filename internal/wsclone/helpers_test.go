package wsclone

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
)

// needTool resolves name on PATH. A missing or unusable bwrap skips the
// test (a machine without the sandbox tools cannot run these); a missing go
// or git fails it as an infrastructure error.
func needTool(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		if name != "bwrap" {
			t.Fatalf("infra: %s not found on PATH", name)
		}
		t.Skipf("%s not found on PATH: sandbox integration test skipped", name)
	}
	if name == "bwrap" {
		bwrapOnce.Do(func() {
			if out, err := exec.Command(p, "--ro-bind", "/", "/", "true").CombinedOutput(); err != nil {
				bwrapErr = fmt.Sprintf("%v: %s", err, strings.TrimSpace(string(out)))
			}
		})
		if bwrapErr != "" {
			t.Skipf("bwrap cannot start a sandbox on this host (%s): sandbox integration test skipped", bwrapErr)
		}
	}
	return p
}

var (
	bwrapOnce sync.Once
	bwrapErr  string
)

var (
	shimOnce sync.Once
	shimPath string
	shimOut  []byte
	shimErr  error
)

func testShim(t *testing.T) string {
	t.Helper()
	goBin := needTool(t, "go")
	shimOnce.Do(func() {
		dir, err := os.MkdirTemp("", "wsclone-shim-*")
		if err == nil {
			dir, err = filepath.EvalSymlinks(dir)
		}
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

func realTemp(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// gitIn runs git (through gitx) and fails the test on error.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := gitx.Repo{Dir: dir}.Command(append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func newProject(t *testing.T) (dir, head string) {
	t.Helper()
	needTool(t, "git")
	dir = filepath.Join(realTemp(t), "project")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "init", "-q", "-b", "main")
	writeFile(t, filepath.Join(dir, "a.txt"), "a\n")
	gitIn(t, dir, "add", "a.txt")
	gitIn(t, dir, "commit", "-q", "-m", "base")
	return dir, gitIn(t, dir, "rev-parse", "HEAD")
}

func writeFile(t *testing.T, path, s string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

type fixture struct {
	project, base, root, extract string
	opts                         Options
	w                            *Workspace
}

// newFixture builds a project plus Options with a real extract profile.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	bwrap := needTool(t, "bwrap")
	shim := testShim(t)
	project, base := newProject(t)
	tmp := realTemp(t)
	f := &fixture{project: project, base: base, root: filepath.Join(tmp, "ws"), extract: filepath.Join(tmp, "extract")}
	if err := os.MkdirAll(f.extract, 0o700); err != nil {
		t.Fatal(err)
	}
	objects := filepath.Join(project, ".git", "objects")
	f.opts = Options{
		ExtractTimeout: 30 * time.Second,
		ExtractRoot:    f.extract,
		Root:           f.root,
		Env: []string{"HOME=/home/worker", "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0"},
		Sandbox: func(workdir, out string) (sandbox.Profile, error) {
			home, err := os.MkdirTemp(tmp, "home-*")
			if err != nil {
				return sandbox.Profile{}, err
			}
			return sandbox.Profile{
				Bwrap: bwrap, System: sandbox.SystemMounts(), Shim: shim,
				Mounts:  []sandbox.Mount{{Src: objects, Dst: objects}, {Src: out, Dst: out, RW: true}},
				Workdir: workdir, WorkdirRO: true, Home: home, Net: sandbox.NetNone,
				UID: os.Getuid(), GID: os.Getgid(),
			}, nil
		},
	}
	f.w = New(f.opts)
	return f
}

func (f *fixture) prepare(t *testing.T, task string, heads ...string) core.Prepared {
	t.Helper()
	p, err := f.w.Prepare(context.Background(), core.PrepareRequest{
		Project: f.project, Run: "r1", Task: task, BaseSHA: f.base, DepHeads: heads, Root: f.root})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	return p
}

// commit makes a worker commit inside the workspace (test plays the worker).
func commit(t *testing.T, dir, file string) string {
	t.Helper()
	writeFile(t, filepath.Join(dir, file), file+"\n")
	gitIn(t, dir, "add", file)
	gitIn(t, dir, "commit", "-q", "-m", file)
	return gitIn(t, dir, "rev-parse", "HEAD")
}

func refs(t *testing.T, project string) string {
	return gitIn(t, project, "for-each-ref", "--format=%(refname) %(objectname)")
}

func noMarker(t *testing.T, marker string) {
	t.Helper()
	if _, err := os.Lstat(marker); err == nil {
		t.Fatalf("host marker %s exists: hostile config ran on the host", marker)
	}
}
