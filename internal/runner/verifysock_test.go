package runner

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/report"
	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
)

// vsListen creates a listening unix socket at path, closed when the test
// ends.
func vsListen(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("infra: listen %s: %v", path, err)
	}
	t.Cleanup(func() { l.Close() })
	return path
}

// vsWantRefusal asserts err is a *SandboxUnavailable whose text is
// "sandbox unavailable: " + want.
func vsWantRefusal(t *testing.T, what string, err error, want string) {
	t.Helper()
	var su *SandboxUnavailable
	if !errors.As(err, &su) {
		t.Fatalf("%s: want *SandboxUnavailable, got %v", what, err)
	}
	if got := err.Error(); got != "sandbox unavailable: "+want {
		t.Fatalf("%s: error %q, want %q", what, got, "sandbox unavailable: "+want)
	}
}

// TestVerifySocketRefusals: what --sandbox-verify-socket refuses and what
// it accepts, and that --sandbox-ro/-rw keep their refusals for the same
// path.
func TestVerifySocketRefusals(t *testing.T) {
	opt := sbflagOpt(t)
	check := func(p string) error {
		o := opt
		o.SandboxOpts.VerifySockets = []string{p}
		return checkVerifySockets(o)
	}
	other := t.TempDir()
	sock := vsListen(t, filepath.Join(t.TempDir(), "s.sock"))
	if err := os.WriteFile(filepath.Join(other, "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sock, filepath.Join(other, "link")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ what, path string }{
		{"a directory", other},
		{"a regular file", filepath.Join(other, "file")},
		{"a symlink to a socket", filepath.Join(other, "link")},
		{"a missing path", filepath.Join(other, "missing")},
	} {
		vsWantRefusal(t, c.what, check(c.path), "--sandbox-verify-socket "+c.path+": not a unix socket")
	}
	vsWantRefusal(t, "a relative path", check("run/s.sock"), "--sandbox-verify-socket run/s.sock: not an absolute path")

	keyDir := t.TempDir()
	opt.AttestKey = filepath.Join(keyDir, "attest.key")
	for _, c := range []struct{ what, path string }{
		{"the state directory", filepath.Join(opt.StateDir, "s.sock")},
		{"the spec directory", filepath.Join(opt.SpecDir, "s.sock")},
		{"the project directory", filepath.Join(opt.Project, "s.sock")},
		{"the operator's Claude directory", filepath.Join(claudeDir(), "s.sock")},
		{"the attest key's directory", filepath.Join(keyDir, "s.sock")},
	} {
		p := vsListen(t, c.path)
		vsWantRefusal(t, "a socket inside "+c.what, check(p), "--sandbox-verify-socket "+p+": is, contains or is inside "+c.what)
	}
	opt.AttestKey = ""

	// Under $XDG_RUNTIME_DIR: accepted for the verify sandbox, refused for
	// --sandbox-ro and --sandbox-rw.
	xdg := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	bus := vsListen(t, filepath.Join(xdg, "bus"))
	if err := check(bus); err != nil {
		t.Fatalf("a socket under XDG_RUNTIME_DIR must be accepted, got %v", err)
	}
	for _, flag := range []string{"--sandbox-ro", "--sandbox-rw"} {
		o := opt
		if flag == "--sandbox-ro" {
			o.SandboxOpts.RO = []string{bus}
		} else {
			o.SandboxOpts.RW = []string{bus}
		}
		vsWantRefusal(t, flag+" of the bus", checkExtraPaths(o), flag+" "+bus+": is or is inside "+xdg)
	}
	// The decision refuses before anything else (here: a missing bwrap).
	o := opt
	o.SandboxOpts.Bwrap = filepath.Join(t.TempDir(), "no-such-bwrap")
	o.SandboxOpts.VerifySockets = []string{filepath.Join(other, "file")}
	vsWantRefusal(t, "decideSandbox", decideSandbox(context.Background(), &o),
		"--sandbox-verify-socket "+filepath.Join(other, "file")+": not a unix socket")
}

// TestVerifySocketRunUserRefusedForExtraPaths: a path under /run/user/<uid>
// stays refused for --sandbox-ro and --sandbox-rw.
func TestVerifySocketRunUserRefusedForExtraPaths(t *testing.T) {
	opt := sbflagOpt(t)
	t.Setenv("XDG_RUNTIME_DIR", "")
	runUser := "/run/user/" + strconv.Itoa(os.Getuid())
	if _, err := os.Lstat(runUser); err != nil {
		t.Skipf("%s does not exist on this host", runUser)
	}
	p := filepath.Join(runUser, "bus")
	if _, err := os.Lstat(p); err != nil {
		p = runUser
	}
	for _, flag := range []string{"--sandbox-ro", "--sandbox-rw"} {
		o := opt
		if flag == "--sandbox-ro" {
			o.SandboxOpts.RO = []string{p}
		} else {
			o.SandboxOpts.RW = []string{p}
		}
		err := checkExtraPaths(o)
		var su *SandboxUnavailable
		if !errors.As(err, &su) || !strings.Contains(err.Error(), flag+" "+p+": is or is inside /run") {
			t.Fatalf("%s %s: want \"is or is inside /run...\", got %v", flag, p, err)
		}
	}
}

// TestVerifySocketProfiles: the verify template and the mutation profile
// hold the socket mount and the PassEnv names; the worker and extract
// profiles, extraMounts and sandboxView hold neither; without the flags
// every profile is what it was.
func TestVerifySocketProfiles(t *testing.T) {
	opt, sb := sbflagSetup(t, true)
	opt.SandboxOpts.RO = []string{"/opt/ro"}
	opt.SandboxOpts.RW = []string{"/opt/rw"}
	runDir := filepath.Join(opt.StateDir, "runs", "R1")
	ws := t.TempDir()
	roMount := sandbox.Mount{Src: "/opt/ro", Dst: "/opt/ro"}
	rwMount := sandbox.Mount{Src: "/opt/rw", Dst: "/opt/rw", RW: true}
	objects := objectStore(opt)
	sockPath := "/run/user/1000/bus"
	sockMount := sandbox.Mount{Src: sockPath, Dst: sockPath, RW: true}
	cfg := filepath.Join(t.TempDir(), "gremlins.yaml")
	out := filepath.Join(t.TempDir(), "out")

	type profiles struct {
		verify, mutation, worker, extract sandbox.Profile
		extra, view                       []sandbox.Mount
	}
	attempt := 0
	build := func(o Options) profiles {
		t.Helper()
		attempt++ // a worker home is new per attempt
		var p profiles
		var err error
		p.verify = verifyProfileTemplate(o, sb, "R1", verifyScopeTaskTag, 0)
		if p.mutation, err = mutationProfile(o, sb, "R1", runDir, "1.a", 1, ws, cfg, out); err != nil {
			t.Fatal(err)
		}
		if p.worker, err = workerProfile(o, sb, "R1", runDir, "1.a", attempt, ws); err != nil {
			t.Fatal(err)
		}
		if p.extract, err = extractProfile(o, sb, "R1", runDir, "1.a", 1, ws, ""); err != nil {
			t.Fatal(err)
		}
		p.extra, p.view = extraMounts(o.SandboxOpts), sandboxView(o, sb)
		return p
	}

	// Without the flags: today's profiles.
	none := build(opt)
	if want := []sandbox.Mount{roMount, rwMount}; !slices.Equal(none.verify.Mounts, want) || none.verify.PassEnv != nil {
		t.Fatalf("verify template without the flags: mounts %+v pass_env %v", none.verify.Mounts, none.verify.PassEnv)
	}
	if want := []sandbox.Mount{roMount, rwMount, {Src: cfg, Dst: cfg}, {Src: out, Dst: out, RW: true}}; !slices.Equal(none.mutation.Mounts, want) || none.mutation.PassEnv != nil {
		t.Fatalf("mutation profile without the flags: mounts %+v pass_env %v", none.mutation.Mounts, none.mutation.PassEnv)
	}
	if want := []sandbox.Mount{objects, roMount, rwMount}; !slices.Equal(none.worker.Mounts, want) || none.worker.PassEnv != nil {
		t.Fatalf("worker profile without the flags: %+v", none.worker)
	}
	if b, _ := json.Marshal(none.verify); strings.Contains(string(b), "pass_env") {
		t.Fatalf("verify-profile.json without the flag has pass_env: %s", b)
	}

	o := opt
	o.SandboxOpts.VerifySockets = []string{sockPath + "/"}
	o.SandboxOpts.VerifyEnv = []string{"DBUS_SESSION_BUS_ADDRESS", "NS_VAR"}
	with := build(o)
	names := []string{"DBUS_SESSION_BUS_ADDRESS", "NS_VAR"}
	if want := []sandbox.Mount{roMount, rwMount, sockMount}; !slices.Equal(with.verify.Mounts, want) || !slices.Equal(with.verify.PassEnv, names) {
		t.Fatalf("verify template: mounts %+v pass_env %v", with.verify.Mounts, with.verify.PassEnv)
	}
	if want := []sandbox.Mount{roMount, rwMount, sockMount, {Src: cfg, Dst: cfg}, {Src: out, Dst: out, RW: true}}; !slices.Equal(with.mutation.Mounts, want) || !slices.Equal(with.mutation.PassEnv, names) {
		t.Fatalf("mutation profile: mounts %+v pass_env %v", with.mutation.Mounts, with.mutation.PassEnv)
	}
	if !slices.Equal(with.worker.Mounts, none.worker.Mounts) || with.worker.PassEnv != nil {
		t.Fatalf("the worker profile changed with the verify flags: %+v", with.worker)
	}
	if !slices.Equal(with.extract.Mounts, []sandbox.Mount{objects, {Src: filepath.Join(runDir, "extract", "1.a", "1"), Dst: filepath.Join(runDir, "extract", "1.a", "1"), RW: true}}) || with.extract.PassEnv != nil {
		t.Fatalf("the extract profile changed with the verify flags: %+v", with.extract)
	}
	if !reflect.DeepEqual(with.extra, none.extra) || !reflect.DeepEqual(with.view, none.view) {
		t.Fatalf("extraMounts or sandboxView changed with the verify flags: %+v / %+v", with.extra, with.view)
	}
	for _, m := range append(append([]sandbox.Mount{}, with.view...), with.worker.Mounts...) {
		if strings.HasPrefix(m.Dst, "/run/user") {
			t.Fatalf("the worker's view holds %s", m.Dst)
		}
	}
	// The JSON of the template holds the names, the value of no variable.
	t.Setenv("NS_VAR", "secret-value-vs")
	b, _ := json.Marshal(with.verify)
	if !strings.Contains(string(b), `"pass_env":["DBUS_SESSION_BUS_ADDRESS","NS_VAR"]`) || strings.Contains(string(b), "secret-value-vs") {
		t.Fatalf("verify-profile.json: %s", b)
	}
}

// TestVerifyEnvName: --sandbox-verify-env refuses what --sandbox-env does.
func TestVerifyEnvName(t *testing.T) {
	for _, c := range []struct{ name, want string }{
		{"", `--sandbox-verify-env "" is not a variable name`},
		{"A=B", `--sandbox-verify-env "A=B" is not a variable name`},
		{"A\x00B", `--sandbox-verify-env "A\x00B" is not a variable name`},
	} {
		s := SandboxOptions{}.withDefaults(core.StallTimeout)
		s.VerifyEnv = []string{"OK_NAME", c.name}
		err := s.validate()
		if err == nil || err.Error() != c.want {
			t.Fatalf("--sandbox-verify-env %q: got %v, want %s", c.name, err, c.want)
		}
	}
	s := SandboxOptions{}.withDefaults(core.StallTimeout)
	s.VerifyEnv = []string{"DBUS_SESSION_BUS_ADDRESS"}
	if err := s.validate(); err != nil {
		t.Fatalf("a valid name refused: %v", err)
	}
}

// TestVerifySandboxRecord: sandbox.json has verify_sockets and verify_env
// ([] when none) and never a variable's value.
func TestVerifySandboxRecord(t *testing.T) {
	opt, sb := sbflagSetup(t, false)
	opt.sb = sb
	read := func(o Options) (map[string]any, string) {
		t.Helper()
		dir := t.TempDir()
		if err := writeSandboxRecord(dir, newSandboxRecord(o)); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir, report.SandboxFile))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m, string(b)
	}
	m, _ := read(opt)
	for _, k := range []string{"verify_sockets", "verify_env"} {
		if v, ok := m[k].([]any); !ok || len(v) != 0 {
			t.Fatalf("%s without the flag = %#v, want []", k, m[k])
		}
	}
	t.Setenv("NS_VAR", "secret-value-rec")
	o := opt
	o.SandboxOpts.VerifySockets = []string{"/run/user/1000/bus"}
	o.SandboxOpts.VerifyEnv = []string{"NS_VAR"}
	m, raw := read(o)
	if got := m["verify_sockets"]; !reflect.DeepEqual(got, []any{"/run/user/1000/bus"}) {
		t.Fatalf("verify_sockets = %#v", got)
	}
	if got := m["verify_env"]; !reflect.DeepEqual(got, []any{"NS_VAR"}) {
		t.Fatalf("verify_env = %#v", got)
	}
	if strings.Contains(raw, "secret-value-rec") {
		t.Fatalf("sandbox.json holds the variable's value: %s", raw)
	}
}

// TestVerifyMutationEnv: mutationWrap's environment carries NAME=value for
// a set --sandbox-verify-env variable, once (also over the scope's own
// entry), and nothing for an unset one; the value is in no argv.
func TestVerifyMutationEnv(t *testing.T) {
	opt, sb := sbflagSetup(t, true)
	opt.sb = sb
	opt.SandboxOpts.VerifyEnv = []string{"NS_VAR", "NS_UNSET", "DBUS_SESSION_BUS_ADDRESS"}
	runDir := filepath.Join(opt.StateDir, "runs", "R1")
	t.Setenv("NS_VAR", "mutation-value")
	os.Unsetenv("NS_UNSET")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/run/user/1/bus")
	var home string
	wrap := mutationWrap(opt, "R1", runDir, core.AttemptRef{Task: "1.a", Attempt: 1}, &home)
	argv, env, err := wrap([]string{"/usr/bin/gremlins", "unleash"}, t.TempDir(), "", filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	count := func(name string) (int, string) {
		n, v := 0, ""
		for _, kv := range env {
			if k, val, _ := strings.Cut(kv, "="); k == name {
				n, v = n+1, val
			}
		}
		return n, v
	}
	if n, v := count("NS_VAR"); n != 1 || v != "mutation-value" {
		t.Fatalf("NS_VAR in the mutation env %d time(s) (%q): %q", n, v, env)
	}
	if n, _ := count("NS_UNSET"); n != 0 {
		t.Fatalf("an unset variable is in the mutation env: %q", env)
	}
	if n, _ := count("DBUS_SESSION_BUS_ADDRESS"); n != 1 {
		t.Fatalf("DBUS_SESSION_BUS_ADDRESS in the mutation env %d times: %q", n, env)
	}
	s := strings.Join(argv, " ")
	if strings.Contains(s, "mutation-value") || strings.Contains(s, "--unsetenv DBUS_SESSION_BUS_ADDRESS") {
		t.Fatalf("mutation argv: %s", s)
	}

	// Without the flag nothing of NS_VAR.
	opt.SandboxOpts.VerifyEnv = nil
	wrap = mutationWrap(opt, "R1", runDir, core.AttemptRef{Task: "1.a", Attempt: 2}, &home)
	if _, env, err = wrap([]string{"/usr/bin/gremlins"}, t.TempDir(), "", ""); err != nil {
		t.Fatal(err)
	}
	if n, _ := count("NS_VAR"); n != 0 {
		t.Fatalf("control: without --sandbox-verify-env NS_VAR reached the mutation env: %q", env)
	}
}
