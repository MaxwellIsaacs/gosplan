package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/driver"
	"github.com/MaxwellIsaacs/gosplan/internal/report"
	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
)

// sbflagOpt is an on-mode Options over fresh state, spec and project
// directories, with HOME a fresh directory and no CLAUDE_CONFIG_DIR.
func sbflagOpt(t *testing.T) Options {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	opt := Options{Sandbox: SandboxOn, StateDir: t.TempDir(), SpecDir: t.TempDir(), Project: t.TempDir(), Gremlins: "gremlins"}
	opt.SandboxOpts = SandboxOptions{}.withDefaults(core.StallTimeout)
	return opt
}

func sbflagMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// TestSbflagExtraPathRefusals: the §4 rules for --sandbox-ro/-rw.
func TestSbflagExtraPathRefusals(t *testing.T) {
	opt := sbflagOpt(t)
	opt.SpecDir = filepath.Join(t.TempDir(), "specs", "spec")
	if err := os.MkdirAll(opt.SpecDir, 0o700); err != nil {
		t.Fatal(err)
	}
	home := os.Getenv("HOME")
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	keyDir := t.TempDir()
	opt.AttestKey = filepath.Join(keyDir, "ed25519.key")
	runtime := t.TempDir()
	if err := os.Mkdir(filepath.Join(runtime, "bus"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", runtime)
	pathDir := t.TempDir()
	t.Setenv("PATH", pathDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// A unix socket below a directory (short path: sun_path is bounded).
	sockDir, err := os.MkdirTemp("", "sbs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	if err := os.Mkdir(filepath.Join(sockDir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(sockDir, "sub", "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	inProject := filepath.Join(opt.Project, "sub")
	if err := os.Mkdir(inProject, 0o700); err != nil {
		t.Fatal(err)
	}
	ok := t.TempDir()
	link := filepath.Join(t.TempDir(), "link-to-state")
	if err := os.Symlink(opt.StateDir, link); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		ro, rw  []string
		refused bool
		want    string
	}{
		{ro: []string{ok}},
		{rw: []string{ok}},
		{ro: []string{pathDir}}, // read-only of a PATH entry is fine
		{ro: []string{sock}},    // a socket given by path is an explicit choice
		{ro: []string{"relative/dir"}, refused: true, want: "not an absolute path"},
		{ro: []string{filepath.Join(ok, "missing")}, refused: true, want: "no such file"},
		{ro: []string{opt.StateDir}, refused: true, want: "state directory"},
		{ro: []string{link}, refused: true, want: "state directory"},
		{ro: []string{filepath.Dir(opt.SpecDir)}, refused: true, want: "spec directory"},
		{rw: []string{inProject}, refused: true, want: "project directory"},
		{ro: []string{filepath.Join(home, ".claude")}, refused: true, want: "Claude directory"},
		{rw: []string{home}, refused: true},
		{ro: []string{keyDir}, refused: true, want: "attest key"},
		{ro: []string{"/"}, refused: true},
		{rw: []string{"/tmp"}, refused: true, want: "/tmp"},
		{ro: []string{filepath.Join(runtime, "bus")}, refused: true, want: runtime},
		{ro: []string{sockDir}, refused: true, want: "unix socket"},
		{rw: []string{pathDir}, refused: true, want: "PATH entry"},
	} {
		o := opt
		o.SandboxOpts.RO, o.SandboxOpts.RW = c.ro, c.rw
		err := checkExtraPaths(o)
		if !c.refused {
			if err != nil {
				t.Errorf("ro %q rw %q: want allowed, got %v", c.ro, c.rw, err)
			}
			continue
		}
		var su *SandboxUnavailable
		if !errors.As(err, &su) {
			t.Errorf("ro %q rw %q: want *SandboxUnavailable, got %v", c.ro, c.rw, err)
			continue
		}
		if !strings.HasPrefix(err.Error(), "sandbox unavailable: ") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("ro %q rw %q: error %q lacks %q", c.ro, c.rw, err, c.want)
		}
	}
}

// TestSbflagDecideRefusesMissingBwrap: an unusable bwrap is a refusal.
func TestSbflagDecideRefusesMissingBwrap(t *testing.T) {
	opt := sbflagOpt(t)
	opt.SandboxOpts.Bwrap = filepath.Join(t.TempDir(), "no-such-bwrap")
	opt.SandboxOpts.Credential = CredentialNone
	err := decideSandbox(context.Background(), &opt)
	var su *SandboxUnavailable
	if !errors.As(err, &su) || !strings.Contains(err.Error(), "bwrap") {
		t.Fatalf("want sandbox unavailable naming bwrap, got %v", err)
	}
	if opt.sb != nil {
		t.Fatal("a refused decision left a sandbox setup")
	}
}

func sbflagSetup(t *testing.T, limits bool) (Options, *sandboxSetup) {
	t.Helper()
	opt := sbflagOpt(t)
	if limits {
		opt.SandboxOpts.TasksMax = "40"
	}
	sb := &sandboxSetup{bwrap: "/usr/bin/bwrap", systemdRun: "/usr/bin/systemd-run", claude: "/opt/claude/bin/claude",
		system: []sandbox.Mount{{Src: "/usr", Dst: "/usr"}}, shim: "/opt/gosplan/bin/gosplan",
		net: sandbox.NetHost, verifyNet: sandbox.NetNone, uid: os.Getuid(), gid: os.Getgid()}
	return opt, sb
}

// TestSbflagProfileBuilders: homes and out dirs 0700 and new, object store
// RO at its host path, scope unit names, the per-profile differences.
func TestSbflagProfileBuilders(t *testing.T) {
	opt, sb := sbflagSetup(t, true)
	opt.SandboxOpts.RO = []string{"/opt/ro"}
	opt.SandboxOpts.RW = []string{"/opt/rw"}
	runDir := filepath.Join(opt.StateDir, "runs", "R1")
	ws := t.TempDir()
	objects := filepath.Join(opt.Project, ".git", "objects")
	roMount := sandbox.Mount{Src: "/opt/ro", Dst: "/opt/ro"}
	rwMount := sandbox.Mount{Src: "/opt/rw", Dst: "/opt/rw", RW: true}

	w, err := workerProfile(opt, sb, "R1", runDir, "1.a", 2, ws)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(runDir, "home", "1.a", "2"); w.Home != want {
		t.Fatalf("worker home %s, want %s", w.Home, want)
	}
	if m := sbflagMode(t, w.Home); m != 0o700 {
		t.Fatalf("worker home mode %o", m)
	}
	if want := []sandbox.Mount{{Src: objects, Dst: objects}, roMount, rwMount}; !slices.Equal(w.Mounts, want) {
		t.Fatalf("worker mounts %+v, want %+v", w.Mounts, want)
	}
	if w.Workdir != ws || w.WorkdirRO || w.Net != sandbox.NetHost || w.Shim != sb.shim || w.UID != os.Getuid() || w.GID != os.Getgid() {
		t.Fatalf("worker profile %+v", w)
	}
	if w.Scope == nil || w.Scope.Unit != "gosplan-R1-1.a-2" || w.Scope.TasksMax != "40" || w.Scope.MemoryMax != "" {
		t.Fatalf("worker scope %+v", w.Scope)
	}
	if _, err := workerProfile(opt, sb, "R1", runDir, "1.a", 2, ws); err == nil {
		t.Fatal("a worker home was reused")
	}
	if _, err := sandbox.Argv(w, []string{sb.claude, "-p", "x"}); err != nil {
		t.Fatalf("worker profile does not build an argv: %v", err)
	}

	out := filepath.Join(runDir, "extract", "1.a", "2")
	x, err := extractProfile(opt, sb, "R1", runDir, "1.a", 2, ws, out)
	if err != nil {
		t.Fatal(err)
	}
	if !x.WorkdirRO || x.Net != sandbox.NetNone || x.Home == w.Home || x.Scope == nil || x.Scope.Unit != "gosplan-R1-1.a-2-extract" {
		t.Fatalf("extract profile %+v", x)
	}
	if want := []sandbox.Mount{{Src: objects, Dst: objects}, {Src: out, Dst: out, RW: true}}; !slices.Equal(x.Mounts, want) {
		t.Fatalf("extract mounts %+v, want %+v (no extra mounts)", x.Mounts, want)
	}
	for _, d := range []string{x.Home, out} {
		if m := sbflagMode(t, d); m != 0o700 {
			t.Fatalf("%s mode %o", d, m)
		}
	}
	x2, err := extractProfile(opt, sb, "R1", runDir, "1.a", 2, ws, out)
	if err != nil || x2.Home == x.Home {
		t.Fatalf("second extract: home %s (first %s), err %v", x2.Home, x.Home, err)
	}

	v := verifyProfileTemplate(opt, sb, "R1", "1.a", 2)
	if v.Net != sandbox.NetNone || slices.Contains(v.Mounts, sandbox.Mount{Src: objects, Dst: objects}) ||
		!slices.Equal(v.Mounts, []sandbox.Mount{roMount, rwMount}) || v.Scope == nil || v.Scope.Unit != "gosplan-R1-1.a-2-verify" {
		t.Fatalf("verify template %+v", v)
	}
	if u := verifyUnit("R1", "1.a", 2, 3); u != "gosplan-R1-1.a-2-verify-3" {
		t.Fatalf("verify unit %s", u)
	}

	cfg := filepath.Join(t.TempDir(), "gremlins.yaml")
	mout := filepath.Join(runDir, "mutation", "out")
	m, err := mutationProfile(opt, sb, "R1", runDir, "1.a", 2, ws, cfg, mout)
	if err != nil {
		t.Fatal(err)
	}
	if want := []sandbox.Mount{roMount, rwMount, {Src: cfg, Dst: cfg}, {Src: mout, Dst: mout, RW: true}}; !slices.Equal(m.Mounts, want) {
		t.Fatalf("mutation mounts %+v, want %+v", m.Mounts, want)
	}
	if m.Net != sandbox.NetNone || m.WorkdirRO || m.Scope == nil || m.Scope.Unit != "gosplan-R1-1.a-2-mutation" || sbflagMode(t, m.Home) != 0o700 {
		t.Fatalf("mutation profile %+v", m)
	}

	// Without limits there is no scope.
	opt2, sb2 := sbflagSetup(t, false)
	w2, err := workerProfile(opt2, sb2, "R1", filepath.Join(opt2.StateDir, "runs", "R1"), "1.a", 1, ws)
	if err != nil || w2.Scope != nil {
		t.Fatalf("no limits: scope %+v, err %v", w2.Scope, err)
	}
}

// sbflagNext is a fake core.Launcher.
type sbflagNext struct {
	got   *core.LaunchRequest
	calls int
	err   error
}

func (n *sbflagNext) Launch(ctx context.Context, req core.LaunchRequest) (core.Handle, error) {
	n.calls++
	r := req
	n.got = &r
	if n.err != nil {
		return nil, n.err
	}
	return sbflagHandle{}, nil
}

type sbflagHandle struct{}

func (sbflagHandle) PID() int             { return 1 }
func (sbflagHandle) PGID() int            { return 1 }
func (sbflagHandle) Lines() <-chan []byte { c := make(chan []byte); close(c); return c }
func (sbflagHandle) Wait() core.Exit      { return core.Exit{} }
func (sbflagHandle) Kill() error          { return nil }

const sbflagSecret = "sbflag-secret-value-91c2"

// TestSbflagLauncher: the delegated request has exactly the keep-list
// environment and the sandboxed argv, the recorded argv.json holds no
// secret, the home goes after Wait, and errors come back from Launch.
func TestSbflagLauncher(t *testing.T) {
	opt, sb := sbflagSetup(t, true)
	opt.SandboxOpts.Env = []string{"KEEP_ME", "UNSET_ONE"}
	runDir := filepath.Join(opt.StateDir, "runs", "R1")
	ws := t.TempDir()
	var sources []string
	next := &sbflagNext{}
	// attemptLauncher sits between the sandbox and the driver, so the
	// argv it records is the sandboxed one.
	l := newSandboxLauncher(opt, sb, "R1", runDir, attemptLauncher{next: next}, func(s string) { sources = append(sources, s) })
	l.cred = func(ctx context.Context) (sandbox.Credential, error) {
		return sandbox.Credential{Name: "CLAUDE_CODE_OAUTH_TOKEN", Value: sbflagSecret, Source: "env:CLAUDE_CODE_OAUTH_TOKEN"}, nil
	}
	l.environ = func() []string {
		return []string{"PATH=/usr/bin:/home/u/bin", "HOME=/home/u", "LANG=C.UTF-8", "KEEP_ME=1", "SSH_AUTH_SOCK=/run/x",
			"XDG_RUNTIME_DIR=/run/user/1000", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus", "GOSPLAN_SANDBOX=on",
			"ANTHROPIC_API_KEY=" + sbflagSecret, "GOSPLAN_TASK=stale"}
	}
	streams := t.TempDir()
	req := core.LaunchRequest{
		Ref:        core.AttemptRef{Run: "R1", Task: "1.a", Attempt: 1},
		Argv:       []string{"claude", "-p", "prompt"},
		Dir:        ws,
		Env:        []string{"PATH=/x", "GOSPLAN_RUN=R1", "GOSPLAN_TASK=1.a", "GOSPLAN_ATTEMPT=1", driver.EnvNonce + "=R1.abc", "OTHER=1"},
		StreamPath: filepath.Join(streams, "1.a.1.stream.jsonl"),
	}
	h, err := l.Launch(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	got := next.got
	wantEnv := []string{"HOME=/home/worker", "PATH=" + sandbox.ViewPath("/usr/bin:/home/u/bin", sb.system),
		"GOSPLAN_RUN=R1", "GOSPLAN_TASK=1.a", "GOSPLAN_ATTEMPT=1", driver.EnvNonce + "=R1.abc",
		"CLAUDE_CODE_OAUTH_TOKEN=" + sbflagSecret,
		"XDG_RUNTIME_DIR=/run/user/1000", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus",
		"LANG=C.UTF-8", "KEEP_ME=1"}
	if !slices.Equal(got.Env, wantEnv) {
		t.Fatalf("env:\n got %q\nwant %q", got.Env, wantEnv)
	}
	p := sandbox.Profile{}
	home := filepath.Join(runDir, "home", "1.a", "1")
	if p, err = workerProfileFor(t, opt, sb, home, ws); err != nil {
		t.Fatal(err)
	}
	wantArgv, err := sandbox.Argv(p, []string{sb.claude, "-p", "prompt"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Argv, wantArgv) {
		t.Fatalf("argv:\n got %q\nwant %q", got.Argv, wantArgv)
	}
	if got.Argv[0] != sb.systemdRun || !slices.Contains(got.Argv, sb.claude) || slices.Contains(got.Argv, "claude") {
		t.Fatalf("argv does not wrap the resolved claude: %q", got.Argv)
	}
	if strings.Contains(strings.Join(got.Argv, "\x00"), sbflagSecret) {
		t.Fatal("the credential is in the argv")
	}
	b, err := os.ReadFile(filepath.Join(streams, "1.a.1.argv.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(sbflagSecret)) || !bytes.Contains(b, []byte(sb.bwrap)) {
		t.Fatalf("argv.json is not the secret-free sandboxed argv: %s", b)
	}
	if !slices.Equal(sources, []string{"env:CLAUDE_CODE_OAUTH_TOKEN"}) {
		t.Fatalf("sources %q", sources)
	}
	if _, err := os.Stat(home); err != nil {
		t.Fatalf("home before Wait: %v", err)
	}
	// A 0555 directory inside the home (a Go module cache) does not stop the cleanup.
	ro := filepath.Join(home, "go", "pkg", "mod")
	if err := os.MkdirAll(ro, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ro, "f"), []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(home, "out")); err != nil {
		t.Fatal(err)
	}
	h.Wait()
	if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("home after Wait: %v", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("cleanup followed a symlink: %v", err)
	}

	// Errors: the credential, the argv builder and the next launcher.
	for i, c := range []struct {
		cred func(context.Context) (sandbox.Credential, error)
		argv func(sandbox.Profile, []string) ([]string, error)
		next error
	}{
		{cred: func(context.Context) (sandbox.Credential, error) {
			return sandbox.Credential{}, errors.New("sandbox credential: access token expires")
		}},
		{argv: func(sandbox.Profile, []string) ([]string, error) { return nil, errors.New("sandbox: bad profile") }},
		{next: errors.New("exec failed")},
	} {
		n := &sbflagNext{err: c.next}
		le := newSandboxLauncher(opt, sb, "R1", runDir, n, nil)
		le.environ = l.environ
		le.cred, le.argv = c.cred, c.argv
		r := req
		r.Ref.Attempt = 10 + i
		if _, err := le.Launch(context.Background(), r); err == nil {
			t.Fatalf("case %d: Launch returned no error", i)
		}
		if c.next == nil && n.calls != 0 {
			t.Fatalf("case %d: next launcher called after an error", i)
		}
		if _, err := os.Stat(filepath.Join(runDir, "home", "1.a", fmt.Sprint(10+i))); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("case %d: home left behind: %v", i, err)
		}
	}
}

// testNowSbflag is the status view's clock in these tests.
var testNowSbflag = time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

// workerProfileFor rebuilds the worker profile the launcher used (its home
// already exists, so it is filled in by hand).
func workerProfileFor(t *testing.T, opt Options, sb *sandboxSetup, home, ws string) (sandbox.Profile, error) {
	t.Helper()
	p := sb.baseProfile(opt, sb.net)
	p.Workdir, p.Home = ws, home
	p.Mounts = append([]sandbox.Mount{objectStore(opt)}, extraMounts(opt.SandboxOpts)...)
	p.Scope = sb.scope(opt, scopeUnit("R1", "1.a", 1, ""))
	return p, nil
}

// TestSbflagRecord: sandbox.json is 0600, the off form is minimal, the
// report reads it back, and the source recorder rewrites it.
func TestSbflagRecord(t *testing.T) {
	dir := t.TempDir()
	if s, err := report.ReadSandbox(dir); err != nil || s.Mode != "off" {
		t.Fatalf("missing file: %+v %v", s, err)
	}
	if err := writeSandboxRecord(dir, newSandboxRecord(Options{})); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, report.SandboxFile))
	if strings.TrimSpace(string(b)) != `{"schema":"gosplan.sandbox/v1","mode":"off"}` {
		t.Fatalf("off record %s", b)
	}
	if m := sbflagMode(t, filepath.Join(dir, report.SandboxFile)); m != 0o600 {
		t.Fatalf("record mode %o", m)
	}

	opt, sb := sbflagSetup(t, false)
	opt.SandboxOpts.Env = []string{"KEEP_ME"}
	sb.credSource = "env:CLAUDE_CODE_OAUTH_TOKEN"
	opt.sb = sb
	rec := newSandboxRecord(opt)
	if err := writeSandboxRecord(dir, rec); err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	b, _ = os.ReadFile(filepath.Join(dir, report.SandboxFile))
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"schema", "mode", "net", "verify_net", "credential", "credential_source", "bwrap", "ro", "rw", "env", "net_deny", "memory_max", "tasks_max"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("record lacks %s: %s", k, b)
		}
	}
	s, err := report.ReadSandbox(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := report.Sandbox{Mode: "on", Net: "host", VerifyNet: "none", Credential: "token", CredentialSource: "env:CLAUDE_CODE_OAUTH_TOKEN"}
	if *s != want {
		t.Fatalf("read back %+v, want %+v", *s, want)
	}
	rr := &sourceRecorder{runDir: dir, rec: rec}
	if err := rr.record("file:/x/.credentials.json"); err != nil {
		t.Fatal(err)
	}
	if s, _ = report.ReadSandbox(dir); s.CredentialSource != "file:/x/.credentials.json" {
		t.Fatalf("source not rewritten: %+v", s)
	}
	text := report.Text(report.Report{Sandbox: s}, testNowSbflag)
	if !strings.Contains(text, "sandbox: on (net host, verify net none, credential file:/x/.credentials.json)\n") {
		t.Fatalf("status line:\n%s", text)
	}
}

// TestSbflagResumeMode: resuming with another mode than the run's record is
// refused naming both; a run without the record resumes as off.
func TestSbflagResumeMode(t *testing.T) {
	opt := sbflagOpt(t)
	opt.RunID = "R1"
	runDir := filepath.Join(opt.StateDir, "runs", "R1")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	opt.Stderr = &stderr

	// No record: off. Resuming off works, on is refused.
	off := opt
	off.Sandbox = SandboxOff
	if err := startSandbox(context.Background(), &off); err != nil {
		t.Fatalf("resume off of a run without a record: %v", err)
	}
	if !strings.Contains(stderr.String(), UnsandboxedLine) {
		t.Fatalf("off resume did not print the unsandboxed line: %q", stderr.String())
	}
	on := opt
	err := startSandbox(context.Background(), &on)
	if err == nil || !strings.Contains(err.Error(), "--sandbox off") || !strings.Contains(err.Error(), "--sandbox on") {
		t.Fatalf("resume on of an off run: %v", err)
	}

	// Record on: resuming off is refused; library callers ("") are off too.
	rec := sandboxRecord{Schema: report.SandboxSchema, Mode: SandboxOn}
	if err := writeSandboxRecord(runDir, rec); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{SandboxOff, ""} {
		o := opt
		o.Sandbox = mode
		err := startSandbox(context.Background(), &o)
		if err == nil || !strings.Contains(err.Error(), "--sandbox on") || !strings.Contains(err.Error(), "--sandbox off") {
			t.Fatalf("resume %q of an on run: %v", mode, err)
		}
	}
}

// TestSbflagRunRefusesBeforeState: Run with the sandbox on and no usable
// bwrap returns *SandboxUnavailable and creates no gosplan.db and no run
// directory; Sandbox "" prints nothing.
func TestSbflagRunRefusesBeforeState(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatalf("infra: git not found")
	}
	opt := sbflagOpt(t)
	writeSpec := func(dir string) {
		for name, body := range map[string]string{"prompts/sequence.txt": "1.a\n", "prompts/1.a.md": "# 1.a\n\nDo it.\n"} {
			p := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeSpec(opt.SpecDir)
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "base"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = opt.Project
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	opt.SandboxOpts.Bwrap = filepath.Join(t.TempDir(), "no-such-bwrap")
	opt.SandboxOpts.Credential = CredentialNone
	var stderr bytes.Buffer
	opt.Stderr = &stderr
	_, err := Run(context.Background(), opt)
	var su *SandboxUnavailable
	if !errors.As(err, &su) {
		t.Fatalf("want *SandboxUnavailable, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(opt.StateDir, "gosplan.db")); err == nil {
		t.Fatal("a refused run created gosplan.db")
	}
	if _, err := os.Stat(filepath.Join(opt.StateDir, "runs")); err == nil {
		t.Fatal("a refused run created a run directory")
	}
	if strings.Contains(stderr.String(), "unsandboxed") {
		t.Fatalf("a sandboxed run printed the unsandboxed line: %q", stderr.String())
	}
}
