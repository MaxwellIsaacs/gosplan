package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
)

// scopeWorkspace is a workspace with .git (a real directory), some
// directories, files and two symlinks: what a worker can find in a
// workspace at its launch.
func scopeWorkspace(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	for _, d := range []string{".git", "cmd/gosplan", "docs", "internal/runner", "internal/linked-parent", "src", "other"} {
		if err := os.MkdirAll(filepath.Join(ws, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"README.md", "cmd/gosplan/cmd_run.go", "internal/runner/effort_x_test.go", "src/keep.txt", "other/keep.txt"} {
		if err := os.WriteFile(filepath.Join(ws, f), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range []string{"docs-link", "internal/linked"} {
		if err := os.Symlink(t.TempDir(), filepath.Join(ws, link)); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}

// relDirs are dirs relative to ws.
func relDirs(ws string, dirs []string) []string {
	var out []string
	for _, d := range dirs {
		out = append(out, strings.TrimPrefix(strings.TrimPrefix(d, ws), "/"))
	}
	return out
}

// TestScopeWriteDirs: the prefix rule, its resolution in the workspace
// (missing directory, symlink, file where a directory is expected), .git
// always present, duplicates and nested directories dropped, and a root
// prefix meaning the whole workspace.
func TestScopeWriteDirs(t *testing.T) {
	for glob, want := range map[string]string{
		"internal/runner/**":              "internal/runner",
		"cmd/gosplan/cmd_run.go":          "cmd/gosplan",
		"internal/runner/effort*_test.go": "internal/runner",
		"src/**":                          "src",
		"README.md":                       "",
		"**/*.go":                         "",
		"docs/*.md":                       "docs",
	} {
		if got := scopePrefix(glob); got != want {
			t.Errorf("scopePrefix(%q) = %q, want %q", glob, got, want)
		}
	}

	ws := scopeWorkspace(t)
	git := filepath.Join(ws, ".git")
	for _, c := range []struct {
		name  string
		globs []string
		dirs  []string // relative to ws, .git included; nil with all
		all   bool
	}{
		{"one directory", []string{"src/**"}, []string{".git", "src"}, false},
		{"a file names its directory", []string{"cmd/gosplan/cmd_run.go"}, []string{".git", "cmd/gosplan"}, false},
		{"a wildcard before the last segment", []string{"internal/runner/effort*_test.go"}, []string{".git", "internal/runner"}, false},
		{"the wildcard in the last segment", []string{"docs/*.md"}, []string{".git", "docs"}, false},
		{"a file at the root is the root", []string{"README.md"}, nil, true},
		{"wildcards from the first segment are the root", []string{"**/*.go"}, nil, true},
		{"duplicates", []string{"src/**", "src/*", "src/sub/*.txt"}, []string{".git", "src"}, false},
		{"nested directories are dropped", []string{"src/sub/**", "src/**"}, []string{".git", "src"}, false},
		{"a directory inside .git is covered by .git", []string{".git/hooks/**"}, []string{".git"}, false},
		{"a missing directory resolves to its nearest existing ancestor", []string{"src/newdir/deeper/**"}, []string{".git", "src"}, false},
		{"a directory missing at the root resolves to the root", []string{"newdir/deeper/**"}, nil, true},
		{"a symlinked directory resolves to its parent", []string{"internal/linked/**"}, []string{".git", "internal"}, false},
		{"a file where a directory is expected resolves to its parent", []string{"internal/runner/effort_x_test.go/*.go"}, []string{".git", "internal/runner"}, false},
		{"a symlink at the root resolves to the root", []string{"docs-link/**"}, nil, true},
		{"one root prefix among others is the whole workspace", []string{"src/**", "README.md"}, nil, true},
		// The walk never leaves the workspace: `..` stops it like a link.
		{"a glob that leaves the workspace is its root", []string{"../**"}, nil, true},
		{"a glob that leaves the workspace is its root", []string{"../sibling/**", "src/**"}, nil, true},
		{"a glob that climbs out of a directory stops at that directory", []string{"src/../other/**"}, []string{".git", "src"}, false},
	} {
		dirs, all, err := scopeWritableDirs(ws, c.globs)
		if err != nil {
			t.Errorf("%s (%q): %v", c.name, c.globs, err)
			continue
		}
		if all != c.all {
			t.Errorf("%s (%q): whole workspace writable = %v, want %v", c.name, c.globs, all, c.all)
		}
		if got := relDirs(ws, dirs); !slices.Equal(got, c.dirs) {
			t.Errorf("%s (%q): dirs %q, want %q", c.name, c.globs, got, c.dirs)
		}
		if !all {
			if !slices.IsSorted(dirs) || !slices.Contains(dirs, git) {
				t.Errorf("%s (%q): dirs %q are not sorted or lack %s", c.name, c.globs, dirs, git)
			}
			for _, d := range dirs {
				if fi, err := os.Lstat(d); err != nil || !fi.IsDir() {
					t.Errorf("%s: %s to be bound is not a real directory (%v)", c.name, d, err)
				}
			}
		}
	}
}

// TestScopeWriteDirsGit: .git must be a real directory when the scope does
// not cover the whole workspace.
func TestScopeWriteDirsGit(t *testing.T) {
	for name, make := range map[string]func(t *testing.T, ws string){
		"missing": func(t *testing.T, ws string) { osRemoveAll(t, filepath.Join(ws, ".git")) },
		"a symlink": func(t *testing.T, ws string) {
			osRemoveAll(t, filepath.Join(ws, ".git"))
			if err := os.Symlink(t.TempDir(), filepath.Join(ws, ".git")); err != nil {
				t.Fatal(err)
			}
		},
		"a file": func(t *testing.T, ws string) {
			osRemoveAll(t, filepath.Join(ws, ".git"))
			if err := os.WriteFile(filepath.Join(ws, ".git"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	} {
		ws := scopeWorkspace(t)
		make(t, ws)
		dirs, all, err := scopeWritableDirs(ws, []string{"src/**"})
		git := filepath.Join(ws, ".git")
		switch {
		case err == nil || !strings.HasPrefix(err.Error(), "sandbox: scope mount: "+git):
			t.Errorf(".git %s: want an error naming %s, got %v", name, git, err)
		case name == "missing" && !errors.Is(err, os.ErrNotExist):
			t.Errorf(".git missing: %v does not wrap os.ErrNotExist", err)
		case name != "missing" && !strings.HasSuffix(err.Error(), "is not a directory"):
			t.Errorf(".git %s: want \"is not a directory\", got %v", name, err)
		}
		if all || dirs != nil {
			t.Errorf(".git %s: dirs %q all %v returned with the error", name, dirs, all)
		}
	}
	// A scope that is the whole workspace does not look at .git.
	ws := scopeWorkspace(t)
	osRemoveAll(t, filepath.Join(ws, ".git"))
	if _, all, err := scopeWritableDirs(ws, []string{"README.md"}); err != nil || !all {
		t.Errorf("root prefix without .git: all = %v err = %v, want the whole workspace and no error", all, err)
	}
}

func osRemoveAll(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}

// scopeSidecar is the sidecar text of task 1.a for this scope (nil: no
// scope key).
func scopeSidecar(globs []string) string {
	if globs == nil {
		return ""
	}
	quoted := make([]string, len(globs))
	for i, g := range globs {
		quoted[i] = `"` + g + `"`
	}
	return "scope = [" + strings.Join(quoted, ", ") + "]\n"
}

// scopeLaunch launches task 1.a of a spec with this scope through the
// sandbox launcher over ws (next is a fake) and returns the profile it
// built for the attempt.
func scopeLaunch(t *testing.T, opt Options, sb *sandboxSetup, ws string, globs []string) (sandbox.Profile, error) {
	t.Helper()
	opt.spec = budgetTestSpec(t, map[string]string{"1.a": scopeSidecar(globs)})
	runDir := filepath.Join(opt.StateDir, "runs", "R1")
	l := newSandboxLauncher(opt, sb, "R1", runDir, &sbflagNext{}, nil)
	l.cred = func(context.Context) (sandbox.Credential, error) { return sandbox.Credential{}, nil } // no credential here
	var got sandbox.Profile
	l.argv = func(p sandbox.Profile, inner []string) ([]string, error) {
		got = p
		return sandbox.Argv(p, inner)
	}
	h, err := l.Launch(context.Background(), core.LaunchRequest{
		Ref: core.AttemptRef{Run: "R1", Task: "1.a", Attempt: 1}, Argv: []string{"claude", "-p", "prompt"},
		Dir: ws, Env: []string{"PATH=/x", "GOSPLAN_RUN=R1", "GOSPLAN_TASK=1.a", "GOSPLAN_ATTEMPT=1"},
		StreamPath: filepath.Join(t.TempDir(), "1.a.1.stream.jsonl"),
	})
	if h != nil {
		h.Wait()
	}
	return got, err
}

// scopeProfile is scopeProfile: the profile of a launch that succeeded.
func scopeProfile(t *testing.T, globs []string) (sandbox.Profile, string) {
	t.Helper()
	opt, sb := sbflagSetup(t, false)
	ws := scopeWorkspace(t)
	p, err := scopeLaunch(t, opt, sb, ws, globs)
	if err != nil {
		t.Fatalf("launch with scope %q: %v", globs, err)
	}
	return p, ws
}

func scopeArgv(t *testing.T, p sandbox.Profile) []string {
	t.Helper()
	argv, err := sandbox.Argv(p, []string{"/opt/claude/bin/claude", "-p", "prompt"})
	if err != nil {
		t.Fatal(err)
	}
	return argv
}

// TestScopeMountLauncher: a task with a scope gets a read-only workspace
// with .git and its scope's directories bound read-write; a task without a
// scope, or whose scope is the whole workspace, keeps a fully writable
// workspace; a launch whose .git is not a real directory fails, naming it.
func TestScopeMountLauncher(t *testing.T) {
	p, ws := scopeProfile(t, []string{"src/**"})
	argv := scopeArgv(t, p)
	if !p.WorkdirRO {
		t.Fatal("a task with scope [\"src/**\"] has a writable workspace: WorkdirRO is false")
	}
	if want := []string{filepath.Join(ws, ".git"), filepath.Join(ws, "src")}; !slices.Equal(p.RWBinds, want) {
		t.Fatalf("RWBinds = %q, want %q", p.RWBinds, want)
	}
	// Each mount option is three argv elements; compare them as a string.
	flat := strings.Join(argv, " ")
	if !strings.Contains(flat, "--ro-bind "+ws+" "+ws+" ") || !strings.Contains(flat, "--bind "+filepath.Join(ws, ".git")+" "+filepath.Join(ws, ".git")+" --bind "+filepath.Join(ws, "src")+" "+filepath.Join(ws, "src")+" ") {
		t.Fatalf("the argv does not bind the workspace read-only and then .git and src read-write: %q", argv)
	}
	if strings.Contains(flat, "--bind "+ws+" "+ws+" ") {
		t.Fatalf("the workspace is also bound read-write: %q", argv)
	}

	for _, globs := range [][]string{nil, {"README.md"}, {"**/*.go", "src/**"}, {"docs-link/**"}} {
		opt, sb := sbflagSetup(t, false)
		p, err := scopeLaunch(t, opt, sb, scopeWorkspace(t), globs)
		if err != nil {
			t.Fatalf("scope %q: %v", globs, err)
		}
		if p.WorkdirRO || len(p.RWBinds) != 0 {
			t.Errorf("scope %q is the whole workspace or no scope: WorkdirRO = %v, RWBinds = %q; want a writable workspace and none", globs, p.WorkdirRO, p.RWBinds)
		}
		if flat := strings.Join(scopeArgv(t, p), " "); !strings.Contains(flat, "--bind "+p.Workdir+" "+p.Workdir+" ") || strings.Contains(flat, "--ro-bind "+p.Workdir+" "+p.Workdir+" ") {
			t.Errorf("scope %q: the workspace is not bound read-write: %s", globs, flat)
		}
	}

	// A symlink is never bound: its parent is the scope's directory.
	p, ws = scopeProfile(t, []string{"internal/linked/**", "src/**"})
	want := []string{filepath.Join(ws, ".git"), filepath.Join(ws, "internal"), filepath.Join(ws, "src")}
	if !slices.Equal(p.RWBinds, want) {
		t.Fatalf("RWBinds = %q, want %q (internal/linked is not among them)", p.RWBinds, want)
	}
	if slices.Contains(scopeArgv(t, p), filepath.Join(ws, "internal", "linked")) {
		t.Fatalf("the symlink is in the argv: %q", argv)
	}

	// .git not a real directory fails the launch naming it.
	for name, make := range map[string]func(t *testing.T, ws string){
		"a symlink": func(t *testing.T, ws string) {
			osRemoveAll(t, filepath.Join(ws, ".git"))
			if err := os.Symlink(t.TempDir(), filepath.Join(ws, ".git")); err != nil {
				t.Fatal(err)
			}
		},
		"missing": func(t *testing.T, ws string) { osRemoveAll(t, filepath.Join(ws, ".git")) },
	} {
		opt, sb := sbflagSetup(t, false)
		ws := scopeWorkspace(t)
		make(t, ws)
		git := filepath.Join(ws, ".git")
		_, err := scopeLaunch(t, opt, sb, ws, []string{"src/**"})
		switch {
		case name == "a symlink" && (err == nil || err.Error() != "sandbox: scope mount: "+git+" is not a directory"):
			t.Errorf(".git a symlink: want %q, got %v", "sandbox: scope mount: "+git+" is not a directory", err)
		case name == "missing" && (err == nil || !strings.HasPrefix(err.Error(), "sandbox: scope mount: "+git+": ") || !errors.Is(err, os.ErrNotExist)):
			t.Errorf(".git missing: want an error naming it that wraps os.ErrNotExist, got %v", err)
		}
		// A task without a scope is not asked for .git.
		opt2, sb2 := sbflagSetup(t, false) // a fresh launcher: an attempt's home is never reused
		if _, err := scopeLaunch(t, opt2, sb2, ws, nil); err != nil {
			t.Errorf("an unscoped task needs no .git (%s): %v", name, err)
		}
	}
}

// scopeNeedBwrap skips the test where bwrap is missing or cannot start.
func scopeNeedBwrap(t *testing.T) string {
	t.Helper()
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not found on PATH: sandbox test skipped")
	}
	if out, err := exec.Command(bwrap, "--ro-bind", "/", "/", "true").CombinedOutput(); err != nil {
		t.Skipf("bwrap cannot start a sandbox on this host (%v: %s): sandbox test skipped", err, strings.TrimSpace(string(out)))
	}
	return bwrap
}

// scopeInView runs script with sh inside the view p describes (in the
// workspace, with the worker's HOME and PATH) and returns what it printed,
// stdout and stderr.
func scopeInView(t *testing.T, p sandbox.Profile, script string) string {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	view := append(append([]sandbox.Mount(nil), p.System...), p.Mounts...)
	argv, err := sandbox.Argv(p, []string{sh, "-c", script})
	if err != nil {
		t.Fatal("Argv: ", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = sandbox.WorkerEnv(os.Environ(), nil, []string{
		"HOME=" + sandbox.DefaultHomeDst, "PATH=" + sandbox.ViewPath(os.Getenv("PATH"), view)})
	out, _ := cmd.CombinedOutput()
	return string(out)
}

// scopeRealSetup is a launcher setup that can really run: bwrap from PATH,
// this host's detected system view and the test binary as the shim.
func scopeRealSetup(t *testing.T) (Options, *sandboxSetup) {
	t.Helper()
	opt, sb := sbflagSetup(t, false)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sb.bwrap, sb.shim = scopeNeedBwrap(t), exe
	sb.system = sandbox.SystemMounts()
	return opt, sb
}

// scopeGit is git inside the view, with its identity and ownership rule on
// the command line (the view holds no config for it).
const scopeGit = "git -c user.name=t -c user.email=t@example.invalid -c safe.directory=*"

// scopeSteps are writes a worker tries in its workspace. Those outside the
// scope directory src must fail with EROFS; those inside must work.
var scopeSteps = []struct{ name, cmd string }{
	{"other-new", `echo x > other/new.txt`},
	{"other-append", `echo x >> other/keep.txt`},
	{"other-mkdir", `mkdir other/sub`},
	{"root-new", `echo x > root-new.txt`},
	{"readme-append", `echo x >> README.md`},
	{"src-new", `echo x > src/new.txt`},
	// replace a file by rename, as editors and git write
	{"src-rename", `echo y > src/new.txt.tmp && mv src/new.txt.tmp src/new.txt`},
	{"src-sub", `mkdir -p src/sub/deep && echo x > src/sub/deep/f.txt`},
	{"src-edit", `echo e >> src/edit.txt`},
}

// scopeScript reports each step as `OK <name>` or `DENIED <name>: <error>`.
func scopeScript() string {
	var b strings.Builder
	b.WriteString(`w() { n=$1; shift; if "$@" >/dev/null 2>/tmp/e; then echo "OK $n"; else echo "DENIED $n: $(tr '\n' ' ' </tmp/e)"; fi; }` + "\n")
	for _, s := range scopeSteps {
		fmt.Fprintf(&b, "w %s sh -c '%s'\n", s.name, s.cmd)
	}
	fmt.Fprintf(&b, "w commit sh -c '%s add -A && %s commit -q -m work'\n", scopeGit, scopeGit)
	b.WriteString("true\n")
	return b.String()
}

// TestScopeMountWrites, with a real bwrap: in the view of a scoped task a
// write outside the scope fails with "Read-only file system", a new file,
// a new directory under the scope directory, a rename over a file there
// and `git commit` in the workspace work; a task without a scope writes
// anywhere in its workspace.
func TestScopeMountWrites(t *testing.T) {
	scopeNeedBwrap(t)
	const erofs = "Read-only file system"
	git := func(t *testing.T, ws string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", ws}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	for _, c := range []struct {
		name   string
		globs  []string
		inSrc  bool // steps in src/ succeed
		commit bool
	}{
		{"scoped", []string{"src/**"}, true, true},
		{"scoped, two globs of one directory", []string{"src/**", "src/*.txt"}, true, true},
		{"unscoped", nil, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ws := t.TempDir()
			for _, d := range []string{"src/sub", "other"} {
				if err := os.MkdirAll(filepath.Join(ws, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			gitInit(t, ws, map[string]string{"README.md": "r\n", "src/edit.txt": "base\n", "src/sub/keep.txt": "keep\n", "other/keep.txt": "keep\n"})
			opt, sb := scopeRealSetup(t)
			if err := os.MkdirAll(filepath.Join(opt.Project, ".git", "objects"), 0o755); err != nil { // the object store the profile binds
				t.Fatal(err)
			}
			p, err := scopeLaunch(t, opt, sb, ws, c.globs)
			if err != nil {
				t.Fatalf("launch: %v", err)
			}
			// scopeLaunch's Wait removed the attempt's home once the (fake)
			// worker exited: the view below gets a home of its own.
			p.Home = t.TempDir()
			out := scopeInView(t, p, scopeScript())
			reported := map[string]string{}
			for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
				// `OK <name>` or `DENIED <name>: <error text>`
				status, rest, _ := strings.Cut(line, " ")
				name, text, _ := strings.Cut(rest, ":")
				if status == "OK" && text != "" {
					name, text = "", ""
				}
				reported[name] = status + " " + text
			}
			for _, s := range scopeSteps {
				line, ok := reported[s.name]
				switch inScope := strings.HasPrefix(s.name, "src-"); {
				case !ok:
					t.Fatalf("the view never reported %s:\n%s", s.name, out)
				case inScope || c.globs == nil:
					if line != "OK " {
						t.Errorf("step %s (%s) must work in this view, got %q:\n%s", s.name, s.cmd, line, out)
					}
				default:
					if !strings.HasPrefix(line, "DENIED") || !strings.Contains(line, erofs) {
						t.Errorf("step %s (%s) is outside the scope [\"src/**\"]: want it to fail with %q, got %q", s.name, s.cmd, erofs, line)
					}
				}
			}
			// .git is writable: the commit works and holds the in-scope files.
			if reported["commit"] != "OK " {
				t.Fatalf("git commit in the workspace failed: %q (RWBinds %q, WorkdirRO %v):\n%s", reported["commit"], p.RWBinds, p.WorkdirRO, out)
			}
			if got := strings.TrimSpace(git(t, ws, "log", "-1", "--format=%s")); got != "work" {
				t.Fatalf("last commit is %q, want the worker's \"work\"", got)
			}
			tree := strings.Split(git(t, ws, "ls-tree", "-r", "--name-only", "HEAD"), "\n")
			for _, f := range []string{"src/new.txt", "src/sub/deep/f.txt", "src/edit.txt"} {
				if !slices.Contains(tree, f) {
					t.Errorf("the commit lacks %s: %q", f, tree)
				}
			}
			if b, err := os.ReadFile(filepath.Join(ws, "src", "new.txt")); err != nil || string(b) != "y\n" {
				t.Errorf("src/new.txt = %q (%v), want what the rename left", b, err)
			}
			if b, err := os.ReadFile(filepath.Join(ws, "src", "edit.txt")); err != nil || string(b) != "base\ne\n" {
				t.Errorf("src/edit.txt = %q (%v), want the appended text", b, err)
			}
			// What the scope does not cover is as it was.
			if c.globs == nil {
				for _, f := range []string{"other/new.txt", "root-new.txt"} {
					if _, err := os.Stat(filepath.Join(ws, f)); err != nil {
						t.Errorf("an unscoped task could not create %s: %v", f, err)
					}
				}
			} else {
				for _, f := range []string{"other/new.txt", "root-new.txt", "other/sub"} {
					if _, err := os.Lstat(filepath.Join(ws, f)); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("%s is outside the scope [\"src/**\"] but exists on the host: %v", f, err)
					}
				}
				for f, want := range map[string]string{"other/keep.txt": "keep\n", "README.md": "r\n"} {
					if b, err := os.ReadFile(filepath.Join(ws, f)); err != nil || string(b) != want {
						t.Errorf("%s = %q (%v), want %q: a write outside the scope reached the host", f, b, err, want)
					}
				}
			}
		})
	}
}
