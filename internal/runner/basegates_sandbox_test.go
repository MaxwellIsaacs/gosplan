package runner

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
	"github.com/MaxwellIsaacs/gosplan/internal/verify"
)

// TestMain lets this package's test binary be the sandbox's shim: a real
// decision (decideSandbox) binds the running binary and runs inner commands
// as `<binary> sandbox-exec -- <argv>`, as the gosplan binary does.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == sandbox.ShimCommand && os.Args[2] == "--" {
		err := sandbox.Exec(os.Args[3:])
		fmt.Fprintf(os.Stderr, "runner.test sandbox-exec: %v\n", err)
		os.Exit(125)
	}
	os.Exit(m.Run())
}

// bsNeedBwrap skips the test where bwrap is missing or cannot start a
// sandbox, as the sandbox tests of internal/verify do.
func bsNeedBwrap(t *testing.T) {
	t.Helper()
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not found on PATH: sandbox integration test skipped")
	}
	if out, err := exec.Command(bwrap, "--ro-bind", "/", "/", "true").CombinedOutput(); err != nil {
		t.Skipf("bwrap cannot start a sandbox on this host (%v: %s): sandbox integration test skipped", err, strings.TrimSpace(string(out)))
	}
}

// bsOpt is a sandbox-on Options for project: no credential, the host
// network, `true` standing in for claude. Nothing is decided yet.
func bsOpt(t *testing.T, project string) Options {
	t.Helper()
	opt := sbflagOpt(t)
	opt.Project = project
	opt.StateDir = filepath.Join(t.TempDir(), "state")
	tr, err := lookTool("true")
	if err != nil {
		t.Skipf("true not on PATH: %v", err)
	}
	opt.Claude = tr
	opt.SandboxOpts.Credential = CredentialNone
	opt.SandboxOpts.Net = sandbox.NetHost
	return opt
}

// bsDecide is bsOpt with the sandbox decided.
func bsDecide(t *testing.T, opt Options) Options {
	t.Helper()
	if err := decideSandbox(context.Background(), &opt); err != nil {
		t.Fatalf("infra: decideSandbox: %v", err)
	}
	return opt
}

// bsOff is opt with the sandbox off.
func bsOff(opt Options) Options {
	opt.Sandbox, opt.sb = SandboxOff, nil
	return opt
}

// bsSecret is a file the operator can read and the sandbox cannot see.
func bsSecret(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(p, []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// bsNote returns the "base gates at" note, failing on any problem.
func bsNote(t *testing.T, what string, opt Options, base string) string {
	t.Helper()
	p, n := baseGates(context.Background(), opt, base, 0)
	if len(p) != 0 {
		t.Fatalf("%s: problems %q", what, p)
	}
	for _, s := range n {
		if strings.HasPrefix(s, "base gates at ") {
			return s
		}
	}
	t.Fatalf("%s: no base gates note in %q", what, n)
	return ""
}

// TestBaseGatesSandboxKey: the sandboxed key differs from the unsandboxed
// one and changes with a verify socket, a mount and the net mode, not with
// the scope unit or the rules file's path.
func TestBaseGatesSandboxKey(t *testing.T) {
	opt, sb := sbflagSetup(t, true)
	cmds := []verify.Command{{Name: "test", Shell: "go test ./..."}}
	key := func(p sandbox.Profile) string {
		t.Helper()
		k, err := baseGatesSandboxKey("tree1", cmds, "/bin", p)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	tmpl := func(o Options, s *sandboxSetup) sandbox.Profile {
		return verifyProfileTemplate(o, s, "basegates", "1", 0)
	}
	base := key(tmpl(opt, sb))
	if base == baseGatesKey("tree1", cmds, "/bin") {
		t.Fatal("the sandboxed key equals the unsandboxed one")
	}
	if base != key(tmpl(opt, sb)) {
		t.Fatal("the sandboxed key is not stable")
	}
	o := opt
	o.SandboxOpts.VerifySockets = []string{"/run/user/1000/bus"}
	if key(tmpl(o, sb)) == base {
		t.Fatal("a verify socket does not change the key")
	}
	o = opt
	o.SandboxOpts.RO = []string{"/opt/ro"}
	if key(tmpl(o, sb)) == base {
		t.Fatal("an extra mount does not change the key")
	}
	o = opt
	o.SandboxOpts.VerifyEnv = []string{"NS_VAR"}
	withEnv := key(tmpl(o, sb))
	if withEnv == base {
		t.Fatal("a --sandbox-verify-env name does not change the key")
	}
	t.Setenv("NS_VAR", "a-value")
	if key(tmpl(o, sb)) != withEnv {
		t.Fatal("the key depends on a variable's value")
	}
	sb2 := *sb
	sb2.verifyNet = sandbox.NetHost
	if key(tmpl(opt, &sb2)) == base {
		t.Fatal("the verify net mode does not change the key")
	}
	o = opt
	o.SandboxOpts.MemoryMax = "1G"
	if key(tmpl(o, sb)) == base {
		t.Fatal("a limit does not change the key")
	}

	p := tmpl(opt, sb)
	sc := *p.Scope
	sc.Unit = "gosplan-basegates-other"
	p.Scope = &sc
	if key(p) != base {
		t.Fatal("the scope unit name changes the key")
	}

	rules := func(content string) string {
		f := filepath.Join(t.TempDir(), sandboxRulesFile)
		if err := os.WriteFile(f, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return f
	}
	p1, p2, p3 := tmpl(opt, sb), tmpl(opt, sb), tmpl(opt, sb)
	p1.RulesFile, p2.RulesFile, p3.RulesFile = rules("table inet x {}\n"), rules("table inet x {}\n"), rules("table inet y {}\n")
	if key(p1) != key(p2) {
		t.Fatal("the rules file's path changes the key")
	}
	if key(p1) == key(p3) {
		t.Fatal("the rules file's content does not change the key")
	}
}

// TestBaseGatesSandboxChain: a pass is reused only by a preflight of the
// same mode: unsandboxed, then sandboxed (runs again), then sandboxed
// (cached); and the reverse order on a fresh state dir.
func TestBaseGatesSandboxChain(t *testing.T) {
	bsNeedBwrap(t)
	project, base := bgProject(t, "[verify]\ntest = \"true\"\n", nil)
	sbx := bsDecide(t, bsOpt(t, project))
	plain := bsOff(sbx)
	cached := func(note string) bool { return strings.Contains(note, "(cached)") }

	if n := bsNote(t, "unsandboxed 1", plain, base); cached(n) {
		t.Fatalf("first unsandboxed preflight cached: %s", n)
	}
	if n := bsNote(t, "unsandboxed 2", plain, base); !cached(n) {
		t.Fatalf("control: second unsandboxed preflight not cached: %s", n)
	}
	if n := bsNote(t, "sandboxed after unsandboxed", sbx, base); cached(n) {
		t.Fatalf("a sandboxed preflight reused the unsandboxed pass: %s", n)
	}
	if n := bsNote(t, "sandboxed again", sbx, base); !cached(n) {
		t.Fatalf("a second sandboxed preflight with the same profile ran again: %s", n)
	}

	// Reverse order on a fresh state dir.
	sbx.StateDir = filepath.Join(t.TempDir(), "state2")
	plain = bsOff(sbx)
	if n := bsNote(t, "sandboxed first", sbx, base); cached(n) {
		t.Fatalf("first sandboxed preflight cached: %s", n)
	}
	if n := bsNote(t, "unsandboxed after sandboxed", plain, base); cached(n) {
		t.Fatalf("an unsandboxed preflight reused the sandboxed pass: %s", n)
	}
	if n := bsNote(t, "sandboxed second", sbx, base); !cached(n) {
		t.Fatalf("the sandboxed pass was not reused: %s", n)
	}
}

// TestBaseGatesSandboxFailureText: a failure in the sandbox ends with
// " (in the verify sandbox)" (before the escape suffix); unsandboxed it
// does not; an infrastructure failure (a vanished verify socket) gets it
// too.
func TestBaseGatesSandboxFailureText(t *testing.T) {
	bsNeedBwrap(t)
	secret := bsSecret(t)
	// Passes where it can read the secret: only outside the sandbox.
	project, base := bgProject(t, "[verify]\ntest = \"test -r '"+secret+"'\"\n", nil)
	sbx := bsDecide(t, bsOpt(t, project))
	p, _ := baseGates(context.Background(), sbx, base, 0)
	if len(p) != 1 {
		t.Fatalf("sandboxed: want one problem, got %q", p)
	}
	i, j := strings.Index(p[0], "base gate test: exit 1 at base "+short(base)), strings.Index(p[0], inVerifySandbox)
	if i != 0 || j < i || !strings.HasSuffix(p[0], inVerifySandbox+baseGatesEscape) {
		t.Fatalf("sandboxed problem: %q", p[0])
	}
	if strings.Count(p[0], inVerifySandbox) != 1 {
		t.Fatalf("the marker appears more than once: %q", p[0])
	}
	if p, _ := baseGates(context.Background(), bsOff(sbx), base, 0); len(p) != 0 {
		t.Fatalf("control: unsandboxed the gate reads the secret and passes, got %q", p)
	}

	// A gate that fails everywhere: today's text off, the marker on.
	project, base = bgProject(t, "[verify]\ntest = \"exit 3\"\n", nil)
	sbx = bsDecide(t, bsOpt(t, project))
	off, _ := baseGatesRun(context.Background(), bsOff(sbx), base, 0)
	on, _ := baseGatesRun(context.Background(), sbx, base, 0)
	if len(off) != 1 || len(on) != 1 {
		t.Fatalf("off %q, on %q", off, on)
	}
	const want = "base gate test: exit 3 at base "
	if !strings.HasPrefix(off[0], want) || strings.Contains(off[0], "verify sandbox") || !strings.HasSuffix(off[0], "in nightrunner.toml") {
		t.Fatalf("unsandboxed text changed: %q", off[0])
	}
	if !strings.HasPrefix(on[0], want) || !strings.HasSuffix(on[0], "in nightrunner.toml"+inVerifySandbox) {
		t.Fatalf("sandboxed text: %q", on[0])
	}

	// A verify socket that vanished after the decision: the gate does not
	// start (never a pass, never a gate failure).
	project, base = bgProject(t, "[verify]\ntest = \"true\"\n", nil)
	opt := bsOpt(t, project)
	sock := filepath.Join(t.TempDir(), "v.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	opt.SandboxOpts.VerifySockets = []string{sock}
	opt = bsDecide(t, opt)
	l.Close()
	os.Remove(sock)
	p, _ = baseGatesRun(context.Background(), opt, base, 0)
	if len(p) != 1 || !strings.HasPrefix(p[0], "base gates: sandbox for test did not start: ") || !strings.HasSuffix(p[0], inVerifySandbox) {
		t.Fatalf("vanished socket: want \"base gates: sandbox for test did not start: ...%s\", got %q", inVerifySandbox, p)
	}
	if i := strings.Index(p[0], "(log dir: "); i >= 0 {
		os.RemoveAll(strings.TrimSuffix(p[0][i+len("(log dir: "):], ")"+inVerifySandbox))
	}
}

// TestBaseGatesSandboxDryRun: a dry run that has not decided the sandbox
// decides on its own copy and runs the gates sandboxed, writing nothing
// under the state dir; a decision that fails is one problem.
func TestBaseGatesSandboxDryRun(t *testing.T) {
	bsNeedBwrap(t)
	secret := bsSecret(t)
	// Passes only where the secret does not exist: inside the sandbox.
	project, base := bgProject(t, "[verify]\ntest = \"test ! -e '"+secret+"'\"\n", nil)
	opt := bsOpt(t, project)
	opt.dryRun = true
	if n := bsNote(t, "dry run", opt, base); strings.Contains(n, "(cached)") {
		t.Fatalf("dry run: %s", n)
	}
	if opt.sb != nil {
		t.Fatal("the dry run's decision leaked into the caller's Options")
	}
	if _, err := os.Stat(opt.StateDir); err == nil {
		t.Fatalf("a dry run wrote under the state dir %s", opt.StateDir)
	}
	if p, _ := baseGates(context.Background(), bsOff(opt), base, 0); len(p) != 1 || strings.Contains(p[0], inVerifySandbox) {
		t.Fatalf("control: unsandboxed the gate sees the secret and fails without the marker, got %q", p)
	}

	opt.SandboxOpts.Bwrap = filepath.Join(t.TempDir(), "no-such-bwrap")
	p, _ := baseGatesRun(context.Background(), opt, base, 0)
	if len(p) != 1 || !strings.HasPrefix(p[0], "base gates: sandbox unavailable: bwrap: ") || !strings.HasSuffix(p[0], inVerifySandbox) {
		t.Fatalf("a failed dry-run decision: got %q", p)
	}
	if _, err := os.Stat(opt.StateDir); err == nil {
		t.Fatalf("a dry run wrote under the state dir %s", opt.StateDir)
	}
}
