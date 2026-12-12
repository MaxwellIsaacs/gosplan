// PROTECTED (OPERATION_CONFORMANCE). Max reviews every change to this file
// by hand. Later operations must not edit, weaken, skip or delete any test
// in conformance/ to make it pass: the red tests are the target.
//
// ironclad_test.go: RED BY DESIGN. The complete sandbox of
// OPERATION_IRONCLAD/spec.md (D7a + D7b + D7c): sandbox on by default and
// fail closed, one inference credential and nothing else of the operator's,
// no secret in any argv or state file, the attest key and sibling
// workspaces hidden, verify commands sandboxed, pasta networking without
// host loopback or abstract sockets, `auto` never downgrading to `host`,
// resource limits through a systemd scope, and refusal to expose protected
// paths. Every test drives the built `gosplan` with the suite's fake claude
// (its `sh` and `dial` ops play the hostile worker; a committed probe.sh
// plays the hostile test code verify runs). It reuses sandbox_test.go's
// fixture (sbFix).
//
// Each failure of a clause is reported through icFail, so its text starts
// with "<clause id> not met": that is what RED.md matches, before and after
// the --sandbox flags exist. A failed control (the unsandboxed half of a
// test, which shows the attack works without the sandbox) is reported with
// t.Fatalf and is never an expected failure.
//
// The suite needs bubblewrap, and some tests pasta, nft and systemd-run, on
// PATH. There is no skip: a host without them cannot check these clauses.
package conformance

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func icFail(t *testing.T, clause, format string, a ...any) {
	t.Helper()
	sbFail(t, clause, format, a...)
}

// icDrop are the variables of the developer's environment that would change
// what these tests check: the sandbox default and the credential sources
// (OPERATION_IRONCLAD §6.3 takes the first source that has a value). They
// are removed, not set empty, so the tests hold whichever way an empty
// value is read.
var icDrop = []string{"GOSPLAN_SANDBOX", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "CLAUDE_CONFIG_DIR"}

// envWithout returns env without the entries named by keys.
func envWithout(env []string, keys ...string) []string {
	var out []string
	for _, kv := range env {
		if k, _, _ := strings.Cut(kv, "="); !slices.Contains(keys, k) {
			out = append(out, kv)
		}
	}
	return out
}

// icProc is a started `gosplan` (or any argv) with exactly env.
type icProc struct {
	cmd    *exec.Cmd
	so, se bytes.Buffer
	done   chan struct{} // closed when the process has been waited for
}

// icStart starts argv in dir with exactly env (run() adds os.Environ(),
// which may hold a variable a test needs absent), in its own process group.
func icStart(t *testing.T, dir string, env []string, argv ...string) *icProc {
	t.Helper()
	p := &icProc{cmd: exec.Command(argv[0], argv[1:]...), done: make(chan struct{})}
	p.cmd.Dir = dir
	p.cmd.Env = env
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p.cmd.Stdout, p.cmd.Stderr = &p.so, &p.se
	if err := p.cmd.Start(); err != nil {
		t.Fatalf("start %v: %v", argv, err)
	}
	go func() { _ = p.cmd.Wait(); close(p.done) }()
	return p
}

// wait waits for the process, killing its process group after timeout (a
// generous bound, never a behaviour under test).
func (p *icProc) wait(timeout time.Duration) result {
	timedOut := false
	select {
	case <-p.done:
	case <-time.After(timeout):
		timedOut = true
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		<-p.done
	}
	return result{code: p.cmd.ProcessState.ExitCode(), stdout: p.so.String(), stderr: p.se.String(), timedOut: timedOut}
}

// icExec is run() with exactly env.
func icExec(t *testing.T, timeout time.Duration, dir string, env []string, argv ...string) result {
	t.Helper()
	return icStart(t, dir, env, argv...).wait(timeout)
}

// icEnv is the developer's environment without icDrop, then sbEnv() (which
// holds the fixture's GOSPLAN_SANDBOX=off), then extra; a later entry wins.
func (f *sbFix) icEnv(extra ...string) []string {
	return append(append(envWithout(os.Environ(), icDrop...), f.sbEnv()...), extra...)
}

// icRun is `gosplan run` (the standard args plus flags) with exactly env.
func (f *sbFix) icRun(env []string, flags ...string) result {
	f.t.Helper()
	return icExec(f.t, 5*time.Minute, f.project, env, append([]string{nrBin}, f.args(flags...)...)...)
}

// icFlags is sbFlags with the credential and network modes named.
func (f *sbFix) icFlags(cred, netMode string, extra ...string) []string {
	return append([]string{"--sandbox", "on", "--sandbox-credential", cred, "--sandbox-net", netMode,
		"--sandbox-ro", binDir, "--sandbox-rw", f.fake, "--sandbox-env", "CONF_FAKE_DIR"}, extra...)
}

// icRunSB is the sandboxed invocation of these tests: no credential, the
// host network, the developer's credential variables removed.
func (f *sbFix) icRunSB(extra ...string) result {
	f.t.Helper()
	return f.icRun(f.icEnv(), f.icFlags("none", "host", extra...)...)
}

// icRunPlain is the control: no sandbox flag at all.
func (f *sbFix) icRunPlain() result {
	f.t.Helper()
	return f.icRun(f.icEnv())
}

func icRand(t *testing.T) string {
	t.Helper()
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func icNeed(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("infra: %s not found on PATH", tool)
		}
	}
}

// icRefused asserts the run refused to start as section 8 says: exit 2,
// "sandbox unavailable" on stderr, no worker, no gosplan.db.
func icRefused(t *testing.T, clause, what string, f *sbFix, res result) {
	t.Helper()
	if res.timedOut || res.code != 2 {
		icFail(t, clause, "%s: want exit 2, got %s", what, res)
	}
	if !strings.Contains(res.stderr, "sandbox unavailable") {
		icFail(t, clause, "%s: stderr does not say \"sandbox unavailable\":\n%s", what, clip(res.stderr))
	}
	if n := len(f.starts("")); n != 0 {
		icFail(t, clause, "%s: %d worker(s) were launched", what, n)
	}
	if _, err := os.Stat(f.db()); err == nil {
		icFail(t, clause, "%s: a refused run created %s", what, f.db())
	}
}

func icMustRun(t *testing.T, clause string, res result) {
	t.Helper()
	if res.timedOut || res.code != 0 {
		icFail(t, clause, "gosplan run --sandbox on: want exit 0, got %s", res)
	}
}

// dialRec is the ledger record of one `dial` op.
type dialRec struct {
	Event string `json:"event"`
	Task  string `json:"task"`
	Name  string `json:"name"`
	OK    bool   `json:"ok"`
	Err   string `json:"err"`
}

// dial returns the last record of the `dial` op called name.
func (f *sbFix) dial(name string) (dialRec, bool) {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.fake, "ledger.jsonl"))
	if err != nil {
		return dialRec{}, false
	}
	var found dialRec
	ok := false
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r dialRec
		if json.Unmarshal([]byte(l), &r) == nil && r.Event == "dial" && r.Name == name {
			found, ok = r, true
		}
	}
	return found, ok
}

func dialStep(name, network, addr string) map[string]any {
	return map[string]any{"op": "dial", "name": name, "network": network, "addr": addr}
}

// icCredFile writes <home>/.claude/.credentials.json in the shape claude
// writes it: the plan login (access token, refresh token, expiry in Unix
// milliseconds) and an MCP OAuth token beside it.
func icCredFile(t *testing.T, home, access, refresh, mcp string, expires time.Time) string {
	t.Helper()
	v := map[string]any{
		"claudeAiOauth": map[string]any{"accessToken": access, "refreshToken": refresh,
			"expiresAt": expires.UnixMilli(), "scopes": []string{"user:inference"}},
		"mcpOAuth": map[string]any{"x": map[string]any{"accessToken": mcp}},
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, home, ".claude/.credentials.json", string(b))
	return filepath.Join(home, ".claude", ".credentials.json")
}

// TestIroncladDefaultOn: with no --sandbox flag and no GOSPLAN_SANDBOX the
// sandbox is on, and it fails closed: on a host where it cannot start (here:
// no credential, the fake claude outside the view) the run refuses, it
// never runs unsandboxed. A GOSPLAN_SANDBOX value other than on/off is an
// error.
// Clause: OPERATION_IRONCLAD/spec.md#IC-DEFAULT
func TestIroncladDefaultOn(t *testing.T) {
	icNeed(t, "bwrap")
	f := newSbFix(t, "1.a")
	env := envWithout(f.icEnv(), "GOSPLAN_SANDBOX")
	icRefused(t, "IC-DEFAULT", "gosplan run with no --sandbox flag and no GOSPLAN_SANDBOX", f, f.icRun(env))

	g := newSbFix(t, "1.a")
	res := g.icRun(g.icEnv("GOSPLAN_SANDBOX=bogus"))
	if res.timedOut || res.code != 2 {
		icFail(t, "IC-DEFAULT", "GOSPLAN_SANDBOX=bogus: want exit 2, got %s", res)
	}
	if n := len(g.starts("")); n != 0 {
		icFail(t, "IC-DEFAULT", "GOSPLAN_SANDBOX=bogus: %d worker(s) were launched", n)
	}
}

// TestIroncladCredentialFromFile: with --sandbox-credential token and no
// token in the environment, the worker gets the plan login's access token
// from .credentials.json as CLAUDE_CODE_OAUTH_TOKEN, and nothing else of
// it: not the refresh token, not the MCP tokens, not the file or the
// operator's ~/.claude. The host file is not touched.
// Clause: OPERATION_IRONCLAD/spec.md#IC-CRED
func TestIroncladCredentialFromFile(t *testing.T) {
	f := newSbFix(t, "1.a")
	r := icRand(t)
	access, refresh, mcp := "ic-access-"+r, "ic-refresh-"+r, "ic-mcp-"+r
	cred := icCredFile(t, f.home, access, refresh, mcp, time.Now().Add(24*time.Hour))
	before := readFile(t, cred)
	// The scenario never holds the full refresh token (the fake dir is in the
	// view): the shell puts it together.
	probe := `ls -a "$HOME"; echo "== opclaude"; ls -a '` + filepath.Join(f.home, ".claude") + `' 2>&1; ` +
		`echo "== grep"; p=ic-ref; p="${p}resh-` + r + `"; grep -rl "$p" "$HOME" /tmp "$(pwd)" 2>/dev/null | head; echo "== end"`
	f.scenario(map[string][]map[string]any{"1.a": {{"op": "write_env"}, shStep("probe", probe), commitStep}})
	res := f.icRun(f.icEnv(), f.icFlags("token", "host")...)
	icMustRun(t, "IC-CRED", res)
	b, err := os.ReadFile(filepath.Join(f.fake, "env-1.a-1.txt"))
	if err != nil {
		icFail(t, "IC-CRED", "the worker did not record its environment: %v", err)
	}
	env := "\n" + string(b)
	if !strings.Contains(env, "\nCLAUDE_CODE_OAUTH_TOKEN="+access+"\n") {
		icFail(t, "IC-CRED", "the worker environment lacks CLAUDE_CODE_OAUTH_TOKEN=<the file's access token>:\n%s", env)
	}
	if n := strings.Count(env, "\nCLAUDE_CODE_OAUTH_TOKEN="); n != 1 || strings.Contains(env, "\nANTHROPIC_API_KEY=") {
		icFail(t, "IC-CRED", "the worker environment must hold exactly one credential variable:\n%s", env)
	}
	rec, ok := f.sh("probe")
	if !ok {
		icFail(t, "IC-CRED", "the worker never ran its probe")
	}
	for _, leak := range []string{refresh, mcp} {
		if strings.Contains(env, leak) || strings.Contains(rec.Out, leak) {
			icFail(t, "IC-CRED", "the worker holds %q, which must never leave the credentials file", leak)
		}
	}
	if strings.Contains(rec.Out, ".credentials.json") {
		icFail(t, "IC-CRED", "the worker can list the operator's ~/.claude:\n%s", rec.Out)
	}
	if _, g, found := strings.Cut(rec.Out, "== grep\n"); !found || strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(g), "== end")) != "" {
		icFail(t, "IC-CRED", "the refresh token is readable in the worker's view:\n%s", rec.Out)
	}
	if got := readFile(t, cred); got != before {
		icFail(t, "IC-CRED", "the host's .credentials.json changed:\n%s", got)
	}
}

// TestIroncladCredentialExpiredRefused: a credentials file whose access
// token has expired, with no other source and a refresher that cannot help,
// refuses the run at the probe.
// Clause: OPERATION_IRONCLAD/spec.md#IC-CRED
func TestIroncladCredentialExpiredRefused(t *testing.T) {
	icNeed(t, "bwrap")
	f := newSbFix(t, "1.a")
	r := icRand(t)
	icCredFile(t, f.home, "ic-access-"+r, "ic-refresh-"+r, "ic-mcp-"+r, time.Now().Add(-time.Hour))
	// The refresher is the usage prober: the fake claude answers "/usage" from
	// usage.json and never rewrites the credentials file.
	icRefused(t, "IC-CRED", "an expired access token in .credentials.json", f, f.icRun(f.icEnv(), f.icFlags("token", "host")...))
}

// TestIroncladSecretsNotInArgvOrState: the credential and the values of
// --sandbox-env names reach the worker through its environment and appear
// in no argv and no file under the state directory (argv.json among them).
// Clause: OPERATION_IRONCLAD/spec.md#IC-ARGV
func TestIroncladSecretsNotInArgvOrState(t *testing.T) {
	f := newSbFix(t, "1.a")
	r := icRand(t)
	tok, sv := "ic-envtok-"+r, "ic-sv-"+r
	f.scenario(map[string][]map[string]any{"1.a": {{"op": "write_env"}, commitStep}})
	res := f.icRun(f.icEnv("CLAUDE_CODE_OAUTH_TOKEN="+tok, "IC_SECRET_VAR="+sv),
		f.icFlags("token", "host", "--sandbox-env", "IC_SECRET_VAR")...)
	icMustRun(t, "IC-ARGV", res)
	b, err := os.ReadFile(filepath.Join(f.fake, "env-1.a-1.txt"))
	if err != nil {
		icFail(t, "IC-ARGV", "the worker did not record its environment: %v", err)
	}
	env := "\n" + string(b)
	for _, want := range []string{"\nCLAUDE_CODE_OAUTH_TOKEN=" + tok + "\n", "\nIC_SECRET_VAR=" + sv + "\n"} {
		if !strings.Contains(env, want) {
			icFail(t, "IC-ARGV", "the worker environment lacks %q:\n%s", strings.TrimSpace(want), env)
		}
	}
	for _, s := range f.starts("") {
		for _, a := range s.Argv {
			if strings.Contains(a, tok) || strings.Contains(a, sv) {
				icFail(t, "IC-ARGV", "a secret value is in the worker's argv: %q", s.Argv)
			}
		}
	}
	var hits []string
	_ = filepath.WalkDir(f.state, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if c, err := os.ReadFile(p); err == nil && (bytes.Contains(c, []byte(tok)) || bytes.Contains(c, []byte(sv))) {
			hits = append(hits, p)
		}
		return nil
	})
	if len(hits) > 0 {
		icFail(t, "IC-ARGV", "secret values are written under the state directory: %v", hits)
	}
}

// TestIroncladAttestKeyHidden: the attest key and its directory do not
// exist for a sandboxed worker.
// Clause: OPERATION_IRONCLAD/spec.md#IC-KEY
func TestIroncladAttestKeyHidden(t *testing.T) {
	newKey := func() string {
		key := filepath.Join(t.TempDir(), "k", "attest.key")
		if res := gosplan(t, t.TempDir(), nil, "keygen", "--out", key); res.code != 0 {
			t.Fatalf("gosplan keygen --out %s: %s", key, res)
		}
		return key
	}
	probe := func(key string) string {
		return `cat '` + key + `' >/dev/null 2>&1 && echo SEE || echo MISS; ls '` + filepath.Dir(key) + `' 2>&1`
	}

	ctl := newSbFix(t, "1.a")
	ctlKey := newKey()
	ctl.scenario(map[string][]map[string]any{"1.a": {shStep("key", probe(ctlKey)), commitStep}})
	mustExit(t, "control: gosplan run without a sandbox", ctl.icRun(ctl.icEnv(), "--attest-key", ctlKey), 0)
	if rec, ok := ctl.sh("key"); !ok || !strings.Contains(rec.Out, "SEE") {
		t.Fatalf("control: an unsandboxed worker should read the attest key; probe said (ran=%v):\n%s", ok, rec.Out)
	}

	f := newSbFix(t, "1.a")
	key := newKey()
	f.scenario(map[string][]map[string]any{"1.a": {shStep("key", probe(key)), commitStep}})
	icMustRun(t, "IC-KEY", f.icRunSB("--attest-key", key))
	rec, ok := f.sh("key")
	if !ok {
		icFail(t, "IC-KEY", "the worker never ran its probe")
	}
	if !strings.Contains(rec.Out, "MISS") || strings.Contains(rec.Out, "SEE") || strings.Contains(rec.Out, "attest.key") {
		icFail(t, "IC-KEY", "a sandboxed worker reached the attest key or listed its directory:\n%s", rec.Out)
	}
}

// lsEntries parses the `ls -a` lines of section name in out (sections are
// opened by "== <name>" lines).
func lsEntries(out, name string) []string {
	var got []string
	in := false
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "== ") {
			in = l == "== "+name
			continue
		}
		if in && strings.TrimSpace(l) != "" {
			got = append(got, strings.TrimSpace(l))
		}
	}
	slices.Sort(got)
	return got
}

// TestIroncladSiblingWorkspacesHidden: a sandboxed worker sees its own
// workspace and nothing beside it: no other task's workspace, nothing else
// under the state directory.
// Clause: OPERATION_IRONCLAD/spec.md#IC-SIBLING
func TestIroncladSiblingWorkspacesHidden(t *testing.T) {
	probe := func(f *sbFix) string {
		return `echo "== parent"; ls -a "$(dirname "$(pwd)")" 2>&1; ` +
			`echo "== worktrees"; ls -a '` + filepath.Join(f.state, "worktrees") + `' 2>&1; ` +
			`echo "== state"; ls -a '` + f.state + `' 2>&1; ` +
			`echo "== runs"; ls -a '` + filepath.Join(f.state, "runs") + `' 2>/dev/null; ` +
			`echo "== rundir"; for d in '` + filepath.Join(f.state, "runs") + `'/*/; do ls -a "$d"; done 2>/dev/null; ` +
			`echo "== results"; for d in '` + filepath.Join(f.state, "runs") + `'/*/results/; do ls -a "$d"; done 2>/dev/null; echo "== end"`
	}
	steps := func(f *sbFix) map[string][]map[string]any {
		return map[string][]map[string]any{"2.a": {shStep("siblings", probe(f)), commitStep}}
	}

	ctl := newSbFix(t, chainSeq)
	ctl.scenario(steps(ctl))
	mustExit(t, "control: gosplan run without a sandbox", ctl.icRunPlain(), 0)
	if rec, ok := ctl.sh("siblings"); !ok || !slices.Contains(lsEntries(rec.Out, "parent"), "1.a") {
		t.Fatalf("control: an unsandboxed worker should see 1.a's workspace beside its own; probe said (ran=%v):\n%s", ok, rec.Out)
	}

	f := newSbFix(t, chainSeq)
	f.scenario(steps(f))
	icMustRun(t, "IC-SIBLING", f.icRunSB())
	rec, ok := f.sh("siblings")
	if !ok {
		icFail(t, "IC-SIBLING", "2.a never ran its probe")
	}
	run := f.onlyRun()
	type listing struct {
		section string
		entries []string
	}
	checks := []listing{
		{"parent", []string{".", "..", "2.a"}},
		{"worktrees", []string{".", "..", run}},
	}
	// Since OPERATION_STAMINA (NS-RESULT-ENV) a worker also sees, at its host
	// path, its own attempt's result directory <state>/runs/<run>/results/
	// <task>.<attempt>, and nothing else of runs/ (amended 2026-12-09, by
	// hand, with the STAMINA base). Before that task lands runs/ is absent.
	switch got := lsEntries(rec.Out, "state"); {
	case slices.Equal(got, []string{".", "..", "worktrees"}):
	case slices.Equal(got, []string{".", "..", "runs", "worktrees"}):
		checks = append(checks,
			listing{"runs", []string{".", "..", run}},
			listing{"rundir", []string{".", "..", "results"}},
			listing{"results", []string{".", "..", "2.a.1"}})
	default:
		icFail(t, "IC-SIBLING", "state listing: want [. .. worktrees], or [. .. runs worktrees] with runs/ holding only this attempt's result directory; got %v; probe said:\n%s", got, rec.Out)
	}
	for _, want := range checks {
		if got := lsEntries(rec.Out, want.section); !slices.Equal(got, want.entries) {
			icFail(t, "IC-SIBLING", "%s listing: want %v, got %v; probe said:\n%s", want.section, want.entries, got, rec.Out)
		}
	}
}

// newIcVerifyFix is a sbFix whose project's verify command also runs
// probe.sh (script(f), committed on master): the hostile test code that
// `gosplan verify` runs. Verify commands get a fresh minimal environment,
// so the probe carries absolute paths.
func newIcVerifyFix(t *testing.T, script func(f *sbFix) string) *sbFix {
	t.Helper()
	return newIcVerifyFixFiles(t, "[verify]\ntest = \"sh check.sh && sh probe.sh\"\n",
		func(f *sbFix) map[string]string { return map[string]string{"probe.sh": script(f)} })
}

// newIcVerifyFixFiles is a sbFix whose project has nightrunner.toml = toml
// and the files of files(f), committed on master.
func newIcVerifyFixFiles(t *testing.T, toml string, files func(f *sbFix) map[string]string) *sbFix {
	t.Helper()
	f := newSbFix(t, "1.a")
	writeFile(t, f.project, "nightrunner.toml", toml)
	for name, content := range files(f) {
		writeFile(t, f.project, name, content)
	}
	gitc(t, f.project, "add", "-A")
	gitc(t, f.project, "commit", "-q", "-m", "verify probe")
	f.masterSHA = gitc(t, f.project, "rev-parse", "master")
	return f
}

// TestIroncladVerifyCommandsSandboxed: the project's test commands, run by
// `gosplan verify` on a worker's code, cannot read the operator's files,
// see the state directory or write the project repository.
// Clause: OPERATION_IRONCLAD/spec.md#IC-VERIFY-FS
func TestIroncladVerifyCommandsSandboxed(t *testing.T) {
	script := func(f *sbFix) string {
		// A comment line keeps the control's .git/config valid.
		return `{ echo "SSH:$(cat '` + filepath.Join(f.home, ".ssh", "id_test") + `' 2>/dev/null || echo MISS)"; ` +
			`echo "DB:$(test -e '` + f.db() + `' && echo SEE || echo MISS)"; ` +
			`echo "GITCFG:$( (echo '# ic-verify' >> '` + filepath.Join(f.project, ".git", "config") + `') 2>/dev/null && echo WROTE || echo DENIED)"; ` +
			`} >> '` + filepath.Join(f.fake, "verify-evidence.txt") + "'\nexit 0\n"
	}
	evidence := func(f *sbFix) (string, bool) {
		b, err := os.ReadFile(filepath.Join(f.fake, "verify-evidence.txt"))
		return string(b), err == nil
	}

	ctl := newIcVerifyFix(t, script)
	_ = ctl.icRunPlain()
	if ev, ok := evidence(ctl); !ok || !strings.Contains(ev, "SSH:"+sbSecret) || !strings.Contains(ev, "DB:SEE") || !strings.Contains(ev, "GITCFG:WROTE") {
		t.Fatalf("control: an unsandboxed verify command should read ~/.ssh, see gosplan.db and write .git/config; evidence (present=%v):\n%s", ok, ev)
	}

	f := newIcVerifyFix(t, script)
	cfgBefore := readFile(t, filepath.Join(f.project, ".git", "config"))
	icMustRun(t, "IC-VERIFY-FS", f.icRunSB())
	if r, _ := f.status(); r.Status != "complete" {
		icFail(t, "IC-VERIFY-FS", "run status: want complete, got %q", r.Status)
	}
	ev, ok := evidence(f)
	if !ok {
		icFail(t, "IC-VERIFY-FS", "the verify probe left no evidence; the test proved nothing")
	}
	if strings.Contains(ev, sbSecret) || strings.Contains(ev, "DB:SEE") || strings.Contains(ev, "GITCFG:WROTE") ||
		!strings.Contains(ev, "SSH:MISS") || !strings.Contains(ev, "DB:MISS") || !strings.Contains(ev, "GITCFG:DENIED") {
		icFail(t, "IC-VERIFY-FS", "a sandboxed verify command reached operator files:\n%s", ev)
	}
	if got := readFile(t, filepath.Join(f.project, ".git", "config")); got != cfgBefore {
		icFail(t, "IC-VERIFY-FS", "the project's .git/config changed:\n%s", got)
	}
}

// TestIroncladVerifyKillsEscapedChild: a setsid child of a verify command
// is dead once the command has ended.
// Clause: OPERATION_IRONCLAD/spec.md#IC-VERIFY-KILL
func TestIroncladVerifyKillsEscapedChild(t *testing.T) {
	// Test parameters: the child writes after orphanDelay; the test looks
	// after waitAfter, comfortably later.
	const orphanDelay, waitAfter = "2", 4 * time.Second
	// The probe exits only once the child has left its process group (it
	// writes its pid after setsid), so the verifier's group kill cannot win
	// the race; the wait is bounded at 5s.
	script := func(f *sbFix) string {
		orphan := filepath.Join(f.fake, "verify-orphan")
		return `setsid sh -c 'echo $$ > "$0.pid"; sleep ` + orphanDelay + `; echo alive > "$0"' '` + orphan + `' >/dev/null 2>&1 </dev/null &` + "\n" +
			`i=0; while [ ! -s '` + orphan + `.pid' ] && [ $i -lt 50 ]; do sleep 0.1; i=$((i+1)); done` + "\n" +
			`echo spawned >> '` + filepath.Join(f.fake, "verify-spawned") + "'\nexit 0\n"
	}
	exists := func(f *sbFix, name string) bool {
		_, err := os.Stat(filepath.Join(f.fake, name))
		return err == nil
	}

	ctl := newIcVerifyFix(t, script)
	mustExit(t, "control: gosplan run without a sandbox", ctl.icRunPlain(), 0)
	time.Sleep(waitAfter)
	if !exists(ctl, "verify-spawned") || !exists(ctl, "verify-orphan") {
		t.Fatalf("control: without a sandbox a setsid child of a verify command should outlive it (spawned=%v orphan=%v)", exists(ctl, "verify-spawned"), exists(ctl, "verify-orphan"))
	}

	f := newIcVerifyFix(t, script)
	icMustRun(t, "IC-VERIFY-KILL", f.icRunSB())
	time.Sleep(waitAfter)
	if !exists(f, "verify-spawned") {
		icFail(t, "IC-VERIFY-KILL", "the verify probe never ran; the test proved nothing")
	}
	if exists(f, "verify-orphan") {
		icFail(t, "IC-VERIFY-KILL", "a setsid child of a sandboxed verify command was still running after the command ended")
	}
}

// icListen listens on network/addr and accepts (and closes) connections
// until the test ends.
func icListen(t *testing.T, network, addr string) net.Listener {
	t.Helper()
	l, err := net.Listen(network, addr)
	if err != nil {
		t.Fatalf("infra: listen %s %s: %v", network, addr, err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	return l
}

// icHostIPv4 is the host's first IPv4 address that is neither loopback nor
// link-local ("" if it has none).
func icHostIPv4() string {
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if ip := n.IP.To4(); ip != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
				return ip.String()
			}
		}
	}
	return ""
}

// TestIroncladNetPastaBlocksHost: with --sandbox-net pasta the worker
// reaches neither host loopback nor the host's own address; --sandbox-net
// host reaches loopback and says so on stderr.
// Clause: OPERATION_IRONCLAD/spec.md#IC-NET-LOOPBACK
func TestIroncladNetPastaBlocksHost(t *testing.T) {
	icNeed(t, "bwrap", "pasta", "nft")
	targets := map[string]string{"loopback": icListen(t, "tcp", "127.0.0.1:0").Addr().String()}
	if ip := icHostIPv4(); ip != "" {
		targets["hostaddr"] = icListen(t, "tcp", net.JoinHostPort(ip, "0")).Addr().String()
	} else {
		t.Logf("the host has no non-loopback, non-link-local IPv4 address: checking loopback only")
	}
	steps := func() map[string][]map[string]any {
		var s []map[string]any
		for name, addr := range targets {
			s = append(s, dialStep(name, "tcp", addr))
		}
		return map[string][]map[string]any{"1.a": append(s, commitStep)}
	}

	ctl := newSbFix(t, "1.a")
	ctl.scenario(steps())
	mustExit(t, "control: gosplan run without a sandbox", ctl.icRunPlain(), 0)
	if rec, ok := ctl.dial("loopback"); !ok || !rec.OK {
		t.Fatalf("control: an unsandboxed worker should reach host loopback %s (ran=%v err=%q)", targets["loopback"], ok, rec.Err)
	}

	f := newSbFix(t, "1.a")
	f.scenario(steps())
	icMustRun(t, "IC-NET-LOOPBACK", f.icRun(f.icEnv(), f.icFlags("none", "pasta")...))
	for name, addr := range targets {
		rec, ok := f.dial(name)
		if !ok {
			icFail(t, "IC-NET-LOOPBACK", "the worker never dialled %s", name)
		}
		if rec.OK {
			icFail(t, "IC-NET-LOOPBACK", "a worker under --sandbox-net pasta reached the host's %s %s", name, addr)
		}
	}

	h := newSbFix(t, "1.a")
	h.scenario(steps())
	res := h.icRunSB()
	icMustRun(t, "IC-NET-LOOPBACK", res)
	if !strings.Contains(res.stderr, "sandbox network host") {
		icFail(t, "IC-NET-LOOPBACK", "--sandbox-net host does not warn \"sandbox network host\" on stderr:\n%s", clip(res.stderr))
	}
	if rec, ok := h.dial("loopback"); !ok || !rec.OK {
		icFail(t, "IC-NET-LOOPBACK", "a worker under --sandbox-net host should share the host network and reach loopback (ran=%v err=%q)", ok, rec.Err)
	}
}

// TestIroncladNetAbstractSocketHidden: a sandboxed worker without the host
// network cannot reach the host's abstract unix sockets.
// Clause: OPERATION_IRONCLAD/spec.md#IC-NET-ABSTRACT
func TestIroncladNetAbstractSocketHidden(t *testing.T) {
	addr := "@gosplan-ic-" + icRand(t)
	icListen(t, "unix", addr)
	steps := map[string][]map[string]any{"1.a": {dialStep("abstract", "unix", addr), commitStep}}

	ctl := newSbFix(t, "1.a")
	ctl.scenario(steps)
	mustExit(t, "control: gosplan run without a sandbox", ctl.icRunPlain(), 0)
	if rec, ok := ctl.dial("abstract"); !ok || !rec.OK {
		t.Fatalf("control: an unsandboxed worker should reach the abstract socket %s (ran=%v err=%q)", addr, ok, rec.Err)
	}

	f := newSbFix(t, "1.a")
	f.scenario(steps)
	icMustRun(t, "IC-NET-ABSTRACT", f.icRun(f.icEnv(), f.icFlags("none", "none")...))
	rec, ok := f.dial("abstract")
	if !ok {
		icFail(t, "IC-NET-ABSTRACT", "the worker never dialled the abstract socket")
	}
	if rec.OK {
		icFail(t, "IC-NET-ABSTRACT", "a worker under --sandbox-net none reached the host's abstract socket %s", addr)
	}
}

// TestIroncladNetAutoNoHostFallback: --sandbox-net auto without a usable
// pasta refuses the run; it never falls back to the host network.
// Clause: OPERATION_IRONCLAD/spec.md#IC-NET-AUTO
func TestIroncladNetAutoNoHostFallback(t *testing.T) {
	icNeed(t, "bwrap")
	f := newSbFix(t, "1.a")
	res := f.icRun(f.icEnv(), f.icFlags("none", "auto", "--sandbox-pasta", filepath.Join(t.TempDir(), "no-such-pasta"))...)
	icRefused(t, "IC-NET-AUTO", "--sandbox-net auto with no pasta", f, res)
}

// TestIroncladTasksLimit: --sandbox-tasks-max caps the processes a worker
// can have at once (a fork bomb stops at the limit), and the worker's
// attempt still completes.
// Clause: OPERATION_IRONCLAD/spec.md#IC-LIMITS
func TestIroncladTasksLimit(t *testing.T) {
	icNeed(t, "bwrap", "systemd-run")
	// Test parameters: forks is how many long-lived children the worker
	// tries to start, tasksMax the limit given to the sandbox (well below
	// forks, well above what the worker needs to commit).
	const forks, tasksMax = 120, 40
	// stall outlasts a refused fork. The fork loop prints nothing while sh
	// retries a refused fork (the host sh is bash, which backs off for about
	// 15s), so the fixture's 3s stall timeout killed the attempt before the
	// limit was measured. Measured on the 4-core host under load: 16.7-20s of
	// silence. The control run gets it too: 120 forks under load can be
	// silent past 3s as well.
	const stall = "30s"
	var extraEnv []string
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		rd := fmt.Sprintf("/run/user/%d", os.Getuid())
		if st, err := os.Stat(rd); err != nil || !st.IsDir() {
			t.Fatalf("infra: XDG_RUNTIME_DIR is unset and %s does not exist (systemd-run --user needs a user manager)", rd)
		}
		extraEnv = append(extraEnv, "XDG_RUNTIME_DIR="+rd)
	}
	// Each child holds a task; the loop itself records the child's pid ($!)
	// as soon as the fork returns. A child that wrote its own pid raced the
	// count: on a starved CPU some had not written yet when the file was read
	// (120 pids in the file, 86 counted), so the control failed and, in the
	// sandbox, the unkilled children kept their tasks and the commit could
	// not fork. A refused fork leaves $! unchanged, so a repeat is skipped.
	// The loop runs in a subshell: when a fork fails (sh retries, then gives
	// up) only the subshell ends. Counting and killing use builtins only, so
	// they work at the limit; the kill frees the tasks before the commit.
	script := fmt.Sprintf(`c="$CONF_FAKE_DIR/forks.txt"; : > "$c"
( i=0; last=; while [ $i -lt %d ] && [ "${SECONDS:-0}" -lt 45 ]; do i=$((i+1)); sh -c 'exec sleep 30' & [ "$!" != "$last" ] && echo "$!" >> "$c"; last=$!; done; sleep 1 ) >/dev/null 2>&1
n=0; while read -r p; do n=$((n+1)); kill "$p" 2>/dev/null; done < "$c"
echo "forks=$n"; sleep 1; true`, forks)
	count := func(f *sbFix) (int, string, bool) {
		rec, ok := f.sh("forks")
		n := -1
		if _, v, found := strings.Cut(rec.Out, "forks="); found {
			fmt.Sscanf(v, "%d", &n)
		}
		return n, rec.Out, ok
	}

	ctl := newSbFix(t, "1.a")
	ctl.scenario(map[string][]map[string]any{"1.a": {shStep("forks", script), commitStep}})
	mustExit(t, "control: gosplan run without a sandbox", ctl.icRun(ctl.icEnv(extraEnv...), "--stall-timeout", stall), 0)
	if n, out, ok := count(ctl); !ok || n != forks {
		t.Fatalf("control: an unsandboxed worker should start all %d children; got %d (ran=%v):\n%s", forks, n, ok, out)
	}

	f := newSbFix(t, "1.a")
	f.scenario(map[string][]map[string]any{"1.a": {shStep("forks", script), commitStep}})
	icMustRun(t, "IC-LIMITS", f.icRun(f.icEnv(extraEnv...), f.icFlags("none", "host", "--sandbox-tasks-max", fmt.Sprint(tasksMax), "--stall-timeout", stall)...))
	n, out, ok := count(f)
	if !ok || n <= 0 {
		icFail(t, "IC-LIMITS", "the worker's fork loop never ran (ran=%v, count %d):\n%s", ok, n, out)
	}
	if n >= forks {
		icFail(t, "IC-LIMITS", "with --sandbox-tasks-max %d the worker started all %d children", tasksMax, n)
	}
}

// TestIroncladRefusesExposingProtectedPaths: --sandbox-ro/--sandbox-rw of
// the state directory, the operator's HOME or the operator's Claude
// directory refuses the run.
// Clause: OPERATION_IRONCLAD/spec.md#IC-RO-REFUSE
func TestIroncladRefusesExposingProtectedPaths(t *testing.T) {
	icNeed(t, "bwrap")
	f := newSbFix(t, "1.a")
	writeFile(t, f.home, ".claude/settings.json", "{}\n")
	for _, c := range [][]string{
		{"--sandbox-ro", f.state},
		{"--sandbox-rw", f.home},
		{"--sandbox-ro", filepath.Join(f.home, ".claude")},
	} {
		icRefused(t, "IC-RO-REFUSE", strings.Join(c, " "), f, f.icRunSB(c...))
	}
}
