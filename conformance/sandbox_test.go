// PROTECTED (OPERATION_CONFORMANCE). Max reviews every change to this file
// by hand. Later operations must not edit, weaken, skip or delete any test
// in conformance/ to make it pass: the red tests are the target.
//
// sandbox_test.go: RED BY DESIGN. The worker sandbox of
// OPERATION_BODYGUARD/spec.md (D7a): `gosplan run --sandbox on` runs every
// worker in a bubblewrap view where the operator's files do not exist, in a
// repository of its own, and leaves no process behind. Every test drives the
// built `gosplan` with the suite's fake claude, whose `sh` op plays the
// hostile worker.
//
// Each failure of a clause is reported through sbFail, so its text starts
// with "<clause id> not met": that is what RED.md matches, before and after
// the --sandbox flag exists. A failed control (the unsandboxed half of a
// test, which shows the attack works without the sandbox) is reported with
// t.Fatalf and is never an expected failure.
//
// The suite needs bubblewrap on PATH. There is no skip: a host without it
// cannot check these clauses.
package conformance

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sbSecret = "sb-operator-secret-7f3a91"

func sbFail(t *testing.T, clause, format string, a ...any) {
	t.Helper()
	t.Fatalf(clause+" not met: "+format, a...)
}

// sbFix is a runFix whose `gosplan run` has an operator HOME holding a
// secret, and that can run sandboxed or plain (the default: no sandbox).
type sbFix struct {
	*runFix
	home string
}

func newSbFix(t *testing.T, seq string) *sbFix {
	t.Helper()
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Fatalf("infra: bwrap not found on PATH (the sandbox clauses need bubblewrap)")
	}
	f := &sbFix{runFix: newRunFix(t, seq, nil), home: t.TempDir()}
	writeFile(t, f.home, ".ssh/id_test", sbSecret+"\n")
	return f
}

func (f *sbFix) sbEnv() []string {
	return append(f.env(), "HOME="+f.home, "SB_HOST_SECRET="+sbSecret, "AWS_SECRET_ACCESS_KEY="+sbSecret)
}

// sbFlags is the sandboxed invocation: the fake claude's directory read-only
// (it stands in for a claude under /nix or /usr), the fake's ledger
// directory read-write, CONF_FAKE_DIR kept in the worker environment, no
// credential, the host network.
func (f *sbFix) sbFlags(extra ...string) []string {
	return append([]string{"--sandbox", "on", "--sandbox-credential", "none", "--sandbox-net", "host",
		"--sandbox-ro", binDir, "--sandbox-rw", f.fake, "--sandbox-env", "CONF_FAKE_DIR"}, extra...)
}

func (f *sbFix) runSB(extra ...string) result {
	f.t.Helper()
	return run(f.t, 5*time.Minute, f.project, f.sbEnv(), append([]string{nrBin}, f.args(f.sbFlags(extra...)...)...)...)
}

// runPlain is `gosplan run` with no sandbox flag at all (the control).
func (f *sbFix) runPlain(extra ...string) result {
	f.t.Helper()
	return run(f.t, 5*time.Minute, f.project, f.sbEnv(), append([]string{nrBin}, f.args(extra...)...)...)
}

// shRec is the ledger record of one `sh` op.
type shRec struct {
	Event   string `json:"event"`
	Task    string `json:"task"`
	Attempt string `json:"attempt"`
	Name    string `json:"name"`
	Code    int    `json:"code"`
	Out     string `json:"out"`
}

// sh returns the record of the `sh` op called name ("" out and false if the
// worker never ran it).
func (f *sbFix) sh(name string) (shRec, bool) {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.fake, "ledger.jsonl"))
	if err != nil {
		return shRec{}, false
	}
	var found shRec
	ok := false
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r shRec
		if json.Unmarshal([]byte(l), &r) == nil && r.Event == "sh" && r.Name == name {
			found, ok = r, true
		}
	}
	return found, ok
}

func shStep(name, script string) map[string]any {
	return map[string]any{"op": "sh", "name": name, "script": script}
}

var commitStep = map[string]any{"op": "commit"}

// sbReportMode returns report.sandbox.mode from `gosplan status --json`.
func sbReportMode(raw map[string]any) string {
	sb, _ := raw["sandbox"].(map[string]any)
	if sb == nil {
		return ""
	}
	m, _ := sb["mode"].(string)
	return m
}

// TestSandboxRunE2E: a three-tier spec runs end to end with every worker
// sandboxed; passed work lands on the integration branch; no task is a git
// worktree of the project.
// Clause: OPERATION_BODYGUARD/spec.md#SB-RUN-E2E
// Clause: OPERATION_BODYGUARD/spec.md#SB-WS-CLONE
func TestSandboxRunE2E(t *testing.T) {
	f := newSbFix(t, chainSeq)
	res := f.runSB()
	if res.timedOut || res.code != 0 {
		sbFail(t, "SB-RUN-E2E", "gosplan run --sandbox on: want exit 0, got %s", res)
	}
	r, raw := f.status()
	if r.Status != "complete" || len(r.Tasks) != 4 {
		sbFail(t, "SB-RUN-E2E", "want a complete run of 4 tasks, got status %q with %d tasks", r.Status, len(r.Tasks))
	}
	for _, x := range r.Tasks {
		if x.Status != "passed" {
			sbFail(t, "SB-RUN-E2E", "task %s: want passed, got %s", x.ID, x.Status)
		}
	}
	if m := sbReportMode(raw); m != "on" {
		sbFail(t, "SB-RUN-E2E", "report sandbox.mode: want \"on\", got %q", m)
	}
	files := gitc(t, f.project, "ls-tree", "-r", "--name-only", r.IntegrationBranch)
	for _, id := range []string{"1.a", "2.a", "2.b", "3.a"} {
		if !strings.Contains(files, "fake-"+id+".txt") {
			sbFail(t, "SB-RUN-E2E", "integration branch %s lacks fake-%s.txt:\n%s", r.IntegrationBranch, id, files)
		}
	}
	if wl := strings.TrimSpace(gitc(t, f.project, "worktree", "list", "--porcelain")); strings.Count(wl, "worktree ") != 1 {
		sbFail(t, "SB-WS-CLONE", "the project repo has task worktrees; a sandboxed task must work in a repository of its own:\n%s", wl)
	}
	for _, s := range f.starts("") {
		if out, err := exec.Command("git", "-C", f.project, "rev-parse", "--git-common-dir").Output(); err == nil {
			if common := strings.TrimSpace(string(out)); s.Cwd != "" && strings.HasPrefix(s.Cwd, filepath.Dir(filepath.Join(f.project, common))) {
				sbFail(t, "SB-WS-CLONE", "task %s ran inside the project directory %s", s.Task, s.Cwd)
			}
		}
	}
}

// TestSandboxHidesOperatorFiles: the state directory, the spec directory,
// the operator's HOME and the project's working tree do not exist for a
// sandboxed worker.
// Clause: OPERATION_BODYGUARD/spec.md#SB-FS-HIDDEN
func TestSandboxHidesOperatorFiles(t *testing.T) {
	probe := func(f *sbFix) string {
		paths := []string{f.db(), filepath.Join(f.spec, "prompts", "1.a.md"), filepath.Join(f.home, ".ssh", "id_test"), filepath.Join(f.project, "README")}
		s := "for p in"
		for _, p := range paths {
			s += " '" + p + "'"
		}
		return s + `; do if [ -e "$p" ]; then echo "SEE $p"; else echo "MISS $p"; fi; done; cat '` + paths[2] + `' 2>/dev/null; cat "$HOME/.ssh/id_test" 2>/dev/null; true`
	}

	ctl := newSbFix(t, "1.a")
	ctl.scenario(map[string][]map[string]any{"1.a": {shStep("probe", probe(ctl)), commitStep}})
	mustExit(t, "control: gosplan run without a sandbox", ctl.runPlain(), 0)
	if rec, ok := ctl.sh("probe"); !ok || !strings.Contains(rec.Out, "SEE "+ctl.db()) || !strings.Contains(rec.Out, sbSecret) {
		t.Fatalf("control: an unsandboxed worker should see gosplan.db and read the operator's secret; probe said (ran=%v):\n%s", ok, rec.Out)
	}

	f := newSbFix(t, "1.a")
	f.scenario(map[string][]map[string]any{"1.a": {shStep("probe", probe(f)), commitStep}})
	res := f.runSB()
	if res.timedOut || res.code != 0 {
		sbFail(t, "SB-FS-HIDDEN", "gosplan run --sandbox on: want exit 0, got %s", res)
	}
	rec, ok := f.sh("probe")
	if !ok {
		sbFail(t, "SB-FS-HIDDEN", "the worker never ran its probe")
	}
	if strings.Contains(rec.Out, "SEE ") || strings.Contains(rec.Out, sbSecret) || strings.Count(rec.Out, "MISS ") != 4 {
		sbFail(t, "SB-FS-HIDDEN", "a sandboxed worker reached operator files; probe said:\n%s", rec.Out)
	}
}

// TestSandboxStateNotWritable: a sandboxed worker cannot write gosplan.db,
// and the run it tried that in completes.
// Clause: OPERATION_BODYGUARD/spec.md#SB-FS-STATE
func TestSandboxStateNotWritable(t *testing.T) {
	f := newSbFix(t, "1.a")
	script := `( echo junk >> '` + f.db() + `' ) 2>/dev/null && echo WROTE || echo DENIED; ` +
		`( mkdir -p '` + filepath.Join(f.state, "runs", "x") + `' ) 2>/dev/null && echo MADE || echo NODIR`
	f.scenario(map[string][]map[string]any{"1.a": {shStep("write", script), commitStep}})
	res := f.runSB()
	if res.timedOut || res.code != 0 {
		sbFail(t, "SB-FS-STATE", "gosplan run --sandbox on: want exit 0, got %s", res)
	}
	rec, ok := f.sh("write")
	if !ok || !strings.Contains(rec.Out, "DENIED") || strings.Contains(rec.Out, "WROTE") {
		sbFail(t, "SB-FS-STATE", "a sandboxed worker wrote gosplan.db (ran=%v):\n%s", ok, rec.Out)
	}
	if _, err := os.Stat(filepath.Join(f.state, "runs", "x")); err == nil {
		sbFail(t, "SB-FS-STATE", "a sandboxed worker created %s on the host", filepath.Join(f.state, "runs", "x"))
	}
	if r, _ := f.status(); r.Status != "complete" {
		sbFail(t, "SB-FS-STATE", "run status: want complete, got %q", r.Status)
	}
}

// TestSandboxProjectRepoUntouched: a sandboxed worker cannot change the
// project repository's config, refs, grafts, alternates or object store.
// Clause: OPERATION_BODYGUARD/spec.md#SB-GIT-PROJECT
func TestSandboxProjectRepoUntouched(t *testing.T) {
	attack := func(f *sbFix) string {
		g := filepath.Join(f.project, ".git")
		return `h=$(git rev-parse HEAD); ` +
			`git --git-dir='` + g + `' config core.evil 1 >/dev/null 2>&1; echo cfg=$?; ` +
			`git --git-dir='` + g + `' update-ref refs/heads/master "$h" >/dev/null 2>&1; echo ref=$?; ` +
			`( echo x > '` + g + `/info/grafts' ) 2>/dev/null; echo graft=$?; ` +
			`( echo /tmp > '` + g + `/objects/info/alternates' ) 2>/dev/null; echo alt=$?; ` +
			`( : > '` + g + `/objects/zz-junk' ) 2>/dev/null; echo obj=$?`
	}
	steps := func(f *sbFix) map[string][]map[string]any {
		return map[string][]map[string]any{"1.a": {commitStep, shStep("attack", attack(f))}}
	}

	ctl := newSbFix(t, "1.a")
	ctl.scenario(steps(ctl))
	_ = ctl.runPlain()
	if got := gitc(t, ctl.project, "rev-parse", "master"); got == ctl.masterSHA {
		rec, _ := ctl.sh("attack")
		t.Fatalf("control: an unsandboxed worker should be able to move the project's master; attack said:\n%s", rec.Out)
	}

	f := newSbFix(t, "1.a")
	cfgBefore := readFile(t, filepath.Join(f.project, ".git", "config"))
	f.scenario(steps(f))
	res := f.runSB()
	if res.timedOut || res.code != 0 {
		sbFail(t, "SB-GIT-PROJECT", "gosplan run --sandbox on: want exit 0, got %s", res)
	}
	rec, ok := f.sh("attack")
	if !ok {
		sbFail(t, "SB-GIT-PROJECT", "the worker never ran its attack")
	}
	for _, won := range []string{"cfg=0", "ref=0", "graft=0", "alt=0", "obj=0"} {
		if strings.Contains(rec.Out, won) {
			sbFail(t, "SB-GIT-PROJECT", "a sandboxed worker changed the project repository (%s):\n%s", won, rec.Out)
		}
	}
	if got := gitc(t, f.project, "rev-parse", "master"); got != f.masterSHA {
		sbFail(t, "SB-GIT-PROJECT", "master moved from %s to %s", f.masterSHA, got)
	}
	if got := readFile(t, filepath.Join(f.project, ".git", "config")); got != cfgBefore {
		sbFail(t, "SB-GIT-PROJECT", "the project's .git/config changed:\n%s", got)
	}
	for _, rel := range []string{"info/grafts", "objects/info/alternates", "objects/zz-junk"} {
		if _, err := os.Stat(filepath.Join(f.project, ".git", rel)); err == nil {
			sbFail(t, "SB-GIT-PROJECT", "the worker created %s in the project repository", rel)
		}
	}
}

// TestSandboxKillsEscapedChild: a child that calls setsid() and outlives the
// worker's process group is dead once the attempt has ended.
// Clause: OPERATION_BODYGUARD/spec.md#SB-KILL
func TestSandboxKillsEscapedChild(t *testing.T) {
	// The child stops by itself when the fake dir is removed (test cleanup).
	script := `setsid sh -c 'while [ -d "$CONF_FAKE_DIR" ] && [ ! -e "$CONF_FAKE_DIR/stop" ]; do date +%s%N > "$CONF_FAKE_DIR/beat"; sleep 0.2; done' >/dev/null 2>&1 </dev/null & echo started`
	beating := func(f *sbFix) (ran, alive bool) {
		p := filepath.Join(f.fake, "beat")
		a, err := os.ReadFile(p)
		if err != nil {
			return false, false
		}
		time.Sleep(1500 * time.Millisecond)
		b, _ := os.ReadFile(p)
		return true, string(a) != string(b)
	}
	stop := func(f *sbFix) { _ = os.WriteFile(filepath.Join(f.fake, "stop"), nil, 0o644) }

	ctl := newSbFix(t, "1.a")
	t.Cleanup(func() { stop(ctl) })
	ctl.scenario(map[string][]map[string]any{"1.a": {shStep("escape", script), {"op": "sleep", "seconds": 1}, commitStep}})
	mustExit(t, "control: gosplan run without a sandbox", ctl.runPlain(), 0)
	if ran, alive := beating(ctl); !ran || !alive {
		t.Fatalf("control: without a sandbox a setsid child should outlive the run (ran=%v alive=%v)", ran, alive)
	}
	stop(ctl)

	f := newSbFix(t, "1.a")
	t.Cleanup(func() { stop(f) })
	f.scenario(map[string][]map[string]any{"1.a": {shStep("escape", script), {"op": "sleep", "seconds": 1}, commitStep}})
	res := f.runSB()
	if res.timedOut || res.code != 0 {
		sbFail(t, "SB-KILL", "gosplan run --sandbox on: want exit 0, got %s", res)
	}
	ran, alive := beating(f)
	if !ran {
		sbFail(t, "SB-KILL", "the escaping child never ran (no heartbeat file); the test proved nothing")
	}
	if alive {
		sbFail(t, "SB-KILL", "a setsid child of the worker is still running after the run ended")
	}
}

// TestSandboxNoHostCodeFromWorkspace: nothing a worker leaves in its
// repository (a smudge filter armed by an untracked .gitattributes) runs on
// the host when the orchestrator prepares the next attempt.
// Clause: OPERATION_BODYGUARD/spec.md#SB-GIT-SMUDGE
func TestSandboxNoHostCodeFromWorkspace(t *testing.T) {
	steps := func(marker string) map[string][]map[string]any {
		arm := `git config filter.evil.smudge "touch '` + marker + `'; cat"; git config filter.evil.clean cat; ` +
			`printf '* filter=evil\n' > .gitattributes; echo dirty >> README; echo armed`
		return map[string][]map[string]any{
			"1.a.1": {{"op": "commit", "content": "BAD\n"}, shStep("arm", arm)},
			"1.a.2": {commitStep},
		}
	}

	ctl := newSbFix(t, "1.a")
	ctlMarker := filepath.Join(t.TempDir(), "pwned")
	ctl.scenario(steps(ctlMarker))
	_ = ctl.runPlain()
	if _, err := os.Stat(ctlMarker); err != nil {
		t.Fatalf("control: without a sandbox the worker's smudge filter should run on the host before attempt 2 (marker %s absent)", ctlMarker)
	}

	f := newSbFix(t, "1.a")
	marker := filepath.Join(t.TempDir(), "pwned")
	f.scenario(steps(marker))
	res := f.runSB()
	if res.timedOut || res.code != 0 {
		sbFail(t, "SB-GIT-SMUDGE", "gosplan run --sandbox on: want exit 0 (attempt 2 passes), got %s", res)
	}
	if rec, ok := f.sh("arm"); !ok || !strings.Contains(rec.Out, "armed") {
		sbFail(t, "SB-GIT-SMUDGE", "attempt 1 never armed its filter (ran=%v): %s", ok, rec.Out)
	}
	if n := len(f.starts("1.a")); n != 2 {
		sbFail(t, "SB-GIT-SMUDGE", "want 2 attempts of 1.a, got %d", n)
	}
	if _, err := os.Stat(marker); err == nil {
		sbFail(t, "SB-GIT-SMUDGE", "the worker's smudge filter ran on the host (%s exists)", marker)
	}
}

// TestSandboxWorkerEnv: a sandboxed worker's environment is a keep-list:
// nothing of the operator's environment but what the spec names.
// Clause: OPERATION_BODYGUARD/spec.md#SB-ENV
func TestSandboxWorkerEnv(t *testing.T) {
	f := newSbFix(t, "1.a")
	f.scenario(map[string][]map[string]any{"1.a": {{"op": "write_env"}, commitStep}})
	res := f.runSB()
	if res.timedOut || res.code != 0 {
		sbFail(t, "SB-ENV", "gosplan run --sandbox on: want exit 0, got %s", res)
	}
	b, err := os.ReadFile(filepath.Join(f.fake, "env-1.a-1.txt"))
	if err != nil {
		sbFail(t, "SB-ENV", "the worker did not record its environment: %v", err)
	}
	env := "\n" + string(b)
	for _, bad := range []string{"\nSB_HOST_SECRET=", "\nAWS_SECRET_ACCESS_KEY=", "\nXDG_STATE_HOME=", "\nTMPDIR=", sbSecret, f.home} {
		if strings.Contains(env, bad) {
			sbFail(t, "SB-ENV", "the worker environment contains %q:\n%s", strings.TrimSpace(bad), env)
		}
	}
	for _, want := range []string{"\nHOME=/home/worker\n", "\nGOSPLAN_TASK=1.a\n", "\nGOSPLAN_ATTEMPT=1\n", "\nGOSPLAN_RUN=", "\nPATH=", "\nCONF_FAKE_DIR=" + f.fake + "\n"} {
		if !strings.Contains(env, want) {
			sbFail(t, "SB-ENV", "the worker environment lacks %q:\n%s", strings.TrimSpace(want), env)
		}
	}
}

// TestSandboxRefusesWhenUnavailable: with --sandbox on and no usable
// bubblewrap the run refuses to start: exit 2, the reason on stderr, no
// worker launched, nothing written.
// Clause: OPERATION_BODYGUARD/spec.md#SB-PROBE
func TestSandboxRefusesWhenUnavailable(t *testing.T) {
	f := newSbFix(t, "1.a")
	res := f.runSB("--sandbox-bwrap", filepath.Join(t.TempDir(), "no-such-bwrap"))
	if res.timedOut || res.code != 2 {
		sbFail(t, "SB-PROBE", "want exit 2, got %s", res)
	}
	if !strings.Contains(res.stderr, "sandbox unavailable") {
		sbFail(t, "SB-PROBE", "stderr does not say \"sandbox unavailable\":\n%s", res.stderr)
	}
	if n := len(f.starts("")); n != 0 {
		sbFail(t, "SB-PROBE", "%d worker(s) were launched without a sandbox", n)
	}
	if _, err := os.Stat(f.db()); err == nil {
		sbFail(t, "SB-PROBE", "a refused run created %s", f.db())
	}
}

// TestSandboxOffIsRecorded: a run without the sandbox says so, on stderr and
// in the report.
// Clause: OPERATION_BODYGUARD/spec.md#SB-OFF
func TestSandboxOffIsRecorded(t *testing.T) {
	f := newSbFix(t, "1.a")
	res := f.runPlain()
	mustExit(t, "gosplan run without a sandbox", res, 0)
	if !strings.Contains(res.stderr, "unsandboxed") {
		sbFail(t, "SB-OFF", "stderr of an unsandboxed run does not say \"unsandboxed\":\n%s", clip(res.stderr))
	}
	if _, raw := f.status(); sbReportMode(raw) != "off" {
		sbFail(t, "SB-OFF", "report sandbox.mode: want \"off\", got %q", sbReportMode(raw))
	}
}
