// PROTECTED (OPERATION_CONFORMANCE). Max reviews every change to this file
// by hand. Later operations must not edit, weaken, skip or delete any test
// in conformance/ to make it pass: the red tests are the target.
//
// touchstone_test.go: RED BY DESIGN. The integrity core of
// OPERATION_TOUCHSTONE/spec.md (the TC-* clauses): a durable state store,
// an attestation check that rejects what it should, a sandbox /etc that
// does not dangle, spec lint for exact-set pins and overlapping scopes and
// a preflight refusal of concrete scope conflicts, gates on merged bases and
// on the integration tip, a verify cache that never serves a resume's
// re-verification, prompts dispatched from a snapshot with the launch argv
// hashed, a credential near expiry parking instead of spending attempts,
// baseline metrics, and the tamper demo. Every test drives the built `gosplan` (and, for TC-STATE-SYNC, the
// store's own Open through conformance/stateprobe) with the suite's fakes.
//
// Each failure of a clause is reported through tcFail, so its text starts
// with "<clause id> not met": that is what RED.md matches. A failed control
// or precondition is reported with t.Fatalf ("infra: ..." or "control: ...")
// and is never an expected failure.
package conformance

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

func tcFail(t *testing.T, clause, format string, a ...any) {
	t.Helper()
	t.Fatalf(clause+" not met: "+format, a...)
}

// ---------- TC-STATE-SYNC ----------

// TestTouchstoneStateSynchronousFull: the store's writer connection runs
// with synchronous=FULL (a committed transaction survives power loss, not
// only a process crash) on a WAL database.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-STATE-SYNC
func TestTouchstoneStateSynchronousFull(t *testing.T) {
	db := filepath.Join(t.TempDir(), "state", "gosplan.db")
	cmd := exec.Command("go", "run", "-tags", "nrstate", "./conformance/stateprobe", db)
	cmd.Dir = moduleRoot
	var so, se strings.Builder
	cmd.Stdout, cmd.Stderr = &so, &se
	if err := cmd.Run(); err != nil {
		t.Fatalf("infra: conformance/stateprobe does not build or run (it uses only state.Open and Store.DB): %v\n%s", err, clip(se.String()))
	}
	var p struct {
		Synchronous *int   `json:"synchronous"`
		JournalMode string `json:"journal_mode"`
		OpenError   string `json:"open_error"`
		QueryError  string `json:"query_error"`
	}
	if err := json.Unmarshal([]byte(so.String()), &p); err != nil {
		t.Fatalf("infra: stateprobe output is not JSON: %v\n%s", err, so.String())
	}
	if p.OpenError != "" || p.QueryError != "" {
		tcFail(t, "TC-STATE-SYNC", "state.Open of a fresh database failed: open %q query %q", p.OpenError, p.QueryError)
	}
	if p.Synchronous == nil || *p.Synchronous != 2 {
		got := -1
		if p.Synchronous != nil {
			got = *p.Synchronous
		}
		tcFail(t, "TC-STATE-SYNC", "PRAGMA synchronous = %d on the store's writer connection, want 2 (FULL)", got)
	}
	if p.JournalMode != "wal" {
		tcFail(t, "TC-STATE-SYNC", "journal_mode = %q, want wal", p.JournalMode)
	}
}

// ---------- TC-ATTEST-* ----------

// tcJSON decodes stdout as one JSON object, or returns nil.
func tcJSON(res result) map[string]any {
	var m map[string]any
	if err := json.Unmarshal([]byte(res.stdout), &m); err != nil {
		return nil
	}
	return m
}

// TestTouchstoneAttestRequiresPassed: verify-attestation fails (exit 1) on
// a validly signed FAILED statement, in the text and the --json output,
// unless --allow-failed asks to inspect it; a PASSED statement still
// verifies.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-ATTEST-RESULT
func TestTouchstoneAttestRequiresPassed(t *testing.T) {
	k := keygen(t)
	failed, _ := signedGolden(t, "out-of-scope", k)
	_, s := decodeEnvelope(t, failed)
	if s.Predicate.VerificationResult != "FAILED" {
		t.Fatalf("infra: the out-of-scope golden must sign as FAILED, got %q", s.Predicate.VerificationResult)
	}
	if res := verifyAttestation(t, failed, k+".pub"); res.code != 1 {
		tcFail(t, "TC-ATTEST-RESULT", "verify-attestation of a FAILED statement: want exit 1, got %s", res)
	}
	res := verifyAttestation(t, failed, k+".pub", "--json")
	if res.code != 1 {
		tcFail(t, "TC-ATTEST-RESULT", "verify-attestation --json of a FAILED statement: want exit 1, got %s", res)
	}
	if m := tcJSON(res); m == nil || m["ok"] != false {
		tcFail(t, "TC-ATTEST-RESULT", "verify-attestation --json of a FAILED statement: stdout must be one JSON object with \"ok\": false, got %s", res)
	}
	res = verifyAttestation(t, failed, k+".pub", "--allow-failed")
	if res.code != 0 || !strings.Contains(res.stdout, "FAILED") {
		tcFail(t, "TC-ATTEST-RESULT", "verify-attestation --allow-failed of a FAILED statement: want exit 0 printing FAILED, got %s", res)
	}
	res = verifyAttestation(t, failed, k+".pub", "--allow-failed", "--json")
	if m := tcJSON(res); res.code != 0 || m == nil || m["ok"] != true || m["result"] != "FAILED" {
		tcFail(t, "TC-ATTEST-RESULT", "verify-attestation --allow-failed --json: want exit 0 with \"ok\": true and \"result\": \"FAILED\", got %s", res)
	}
	passed, _ := signedGolden(t, "honest-pass", k)
	res = verifyAttestation(t, passed, k+".pub", "--json")
	if m := tcJSON(res); res.code != 0 || m == nil || m["ok"] != true || m["result"] != "PASSED" {
		tcFail(t, "TC-ATTEST-RESULT", "verify-attestation --json of a PASSED statement: want exit 0 with \"ok\": true, got %s", res)
	}
}

// TestTouchstoneAttestExpectations: --level (repeatable), --verifier and
// --resource-uri are expectations (SLSA VSA verification steps 4, 5, 7);
// an unmet one exits 1 in the text and the --json output.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-ATTEST-EXPECT
func TestTouchstoneAttestExpectations(t *testing.T) {
	k := keygen(t)
	env, v := signedGolden(t, "honest-pass", k)
	ok := func(what string, extra ...string) {
		t.Helper()
		if res := verifyAttestation(t, env, k+".pub", extra...); res.code != 0 {
			tcFail(t, "TC-ATTEST-EXPECT", "%s: want exit 0, got %s", what, res)
		}
	}
	bad := func(what string, extra ...string) {
		t.Helper()
		if res := verifyAttestation(t, env, k+".pub", extra...); res.code != 1 {
			tcFail(t, "TC-ATTEST-EXPECT", "%s: want exit 1, got %s", what, res)
		}
		res := verifyAttestation(t, env, k+".pub", append(extra, "--json")...)
		if m := tcJSON(res); res.code != 1 || m == nil || m["ok"] != false {
			tcFail(t, "TC-ATTEST-EXPECT", "%s --json: want exit 1 and one JSON object with \"ok\": false, got %s", what, res)
		}
	}
	ok("--level GOSPLAN_GATE_cmd_test on a statement that has it", "--level", "GOSPLAN_GATE_cmd_test")
	bad("--level for a level the statement lacks", "--level", "GOSPLAN_GATE_cmd_test", "--level", "GOSPLAN_GATE_cmd_nope")
	ok("--verifier with gosplan's own verifier id", "--verifier", "https://gosplan.local/gosplan-verify")
	bad("--verifier with another verifier id", "--verifier", "https://example.invalid/other-verifier")
	ok("--resource-uri of the verified task", "--resource-uri", "gosplan:task/r1/1.a@"+v.HeadSHA)
	bad("--resource-uri of another task", "--resource-uri", "gosplan:task/r1/9.z@"+v.HeadSHA)
}

// tcResign rewrites the statement of the envelope at envPath with edit and
// signs it again with the private key at keyPath: a validly signed
// statement that says something gosplan never wrote.
func tcResign(t *testing.T, envPath, keyPath string, edit func(st map[string]any)) string {
	t.Helper()
	var e dsse
	if err := json.Unmarshal([]byte(readFile(t, envPath)), &e); err != nil {
		t.Fatalf("infra: envelope: %v", err)
	}
	p, err := base64.StdEncoding.DecodeString(e.Payload)
	if err != nil {
		t.Fatalf("infra: payload: %v", err)
	}
	var st map[string]any
	if err := json.Unmarshal(p, &st); err != nil {
		t.Fatalf("infra: statement: %v", err)
	}
	edit(st)
	body, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	blk, _ := pem.Decode([]byte(readFile(t, keyPath)))
	if blk == nil {
		t.Fatalf("infra: %s is not PEM", keyPath)
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		t.Fatalf("infra: private key: %v", err)
	}
	priv, isEd := k.(ed25519.PrivateKey)
	if !isEd {
		t.Fatalf("infra: private key is %T, want ed25519", k)
	}
	pae := fmt.Sprintf("DSSEv1 %d %s %d %s", len(e.PayloadType), e.PayloadType, len(body), body)
	keyID := ""
	if len(e.Signatures) > 0 {
		keyID = e.Signatures[0].KeyID
	}
	out := map[string]any{
		"payloadType": e.PayloadType,
		"payload":     base64.StdEncoding.EncodeToString(body),
		"signatures":  []map[string]string{{"keyid": keyID, "sig": base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(pae)))}},
	}
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "resigned.dsse.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestTouchstoneAttestVerifierByDefault: without --verifier the expected
// verifier is gosplan's own: a validly signed PASSED statement from another
// verifier id exits 1, and verifies only when --verifier names that id.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-ATTEST-VERIFIER
func TestTouchstoneAttestVerifierByDefault(t *testing.T) {
	k := keygen(t)
	env, _ := signedGolden(t, "honest-pass", k)
	const other = "https://example.invalid/other-verifier"
	forged := tcResign(t, env, k, func(st map[string]any) {
		p, _ := st["predicate"].(map[string]any)
		vf, _ := p["verifier"].(map[string]any)
		vf["id"] = other
	})
	if res := verifyAttestation(t, forged, k+".pub", "--verifier", other); res.code != 0 {
		// The control: the re-signed envelope is valid when its verifier is expected.
		// Before TOUCHSTONE --verifier does not exist, so this is the clause, not infra.
		tcFail(t, "TC-ATTEST-VERIFIER", "a statement from %s with --verifier %s: want exit 0, got %s", other, other, res)
	}
	if res := verifyAttestation(t, forged, k+".pub"); res.code != 1 {
		tcFail(t, "TC-ATTEST-VERIFIER", "a statement from verifier %s without --verifier: want exit 1, got %s", other, res)
	}
}

// ---------- TC-SANDBOX-ETC ----------

// tcEtcView returns a bwrap argv prefix that runs a command in a view of
// the whole host whose /etc is rebuilt from the host's entries, except that
// /etc/resolv.conf is a symlink to target (outside every system mount, as
// /run/systemd/resolve/... is on Ubuntu) and /etc/pki a symlink to /usr
// (inside the view, as /etc/static is on NixOS). gosplan runs in that view
// and starts its own sandbox inside it.
func tcEtcView(t *testing.T, target string) []string {
	t.Helper()
	bw, err := exec.LookPath("bwrap")
	if err != nil {
		t.Fatalf("infra: bwrap not found on PATH")
	}
	argv := []string{bw, "--dev-bind", "/", "/", "--tmpfs", "/etc"}
	ents, err := os.ReadDir("/etc")
	if err != nil {
		t.Fatalf("infra: read /etc: %v", err)
	}
	for _, e := range ents {
		n := e.Name()
		if n == "resolv.conf" || n == "pki" {
			continue
		}
		p := "/etc/" + n
		fi, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			l, err := os.Readlink(p)
			if err != nil {
				continue
			}
			argv = append(argv, "--symlink", l, p)
			continue
		}
		argv = append(argv, "--dev-bind", p, p)
	}
	return append(argv, "--symlink", target, "/etc/resolv.conf", "--symlink", "/usr", "/etc/pki", "--")
}

// TestTouchstoneSandboxEtcSymlinkOutsideView: a system /etc entry that is a
// symlink to a file outside every other system mount is readable inside
// the sandbox, read-only, with the host's content; a symlink whose target
// is inside the view stays the same symlink.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-SANDBOX-ETC
func TestTouchstoneSandboxEtcSymlinkOutsideView(t *testing.T) {
	icNeed(t, "bwrap")
	f := newSbFix(t, "1.a")
	const resolv = "nameserver 192.0.2.53\n"
	outside := filepath.Join(t.TempDir(), "run-resolve")
	writeFile(t, outside, "resolv.conf", resolv)
	target := filepath.Join(outside, "resolv.conf")
	view := tcEtcView(t, target)
	pre := icExec(t, time.Minute, f.project, f.icEnv(), append(append([]string{}, view...), "sh", "-c", "readlink /etc/resolv.conf; cat /etc/resolv.conf; readlink /etc/pki")...)
	if pre.code != 0 || !strings.Contains(pre.stdout, target) || !strings.Contains(pre.stdout, "192.0.2.53") || !strings.Contains(pre.stdout, "/usr") {
		t.Fatalf("infra: the rebuilt /etc view does not hold the two symlinks: %s", pre)
	}
	f.scenario(map[string][]map[string]any{"1.a": {
		shStep("resolv", "cat /etc/resolv.conf"),
		shStep("resolv-write", "echo tc-tampered >> /etc/resolv.conf"),
		shStep("pki", "readlink /etc/pki"),
		commitStep,
	}})
	argv := append(append([]string{}, view...), append([]string{nrBin}, f.args(f.icFlags("none", "none")...)...)...)
	icMustRun(t, "TC-SANDBOX-ETC", icExec(t, 5*time.Minute, f.project, f.icEnv(), argv...))
	r, ok := f.sh("resolv")
	if !ok {
		tcFail(t, "TC-SANDBOX-ETC", "the sandboxed worker never ran its /etc probe")
	}
	if r.Code != 0 || !strings.Contains(r.Out, "nameserver 192.0.2.53") {
		tcFail(t, "TC-SANDBOX-ETC", "a sandboxed worker cannot read /etc/resolv.conf, a symlink to %s outside the view (exit %d): %q", target, r.Code, r.Out)
	}
	if w, _ := f.sh("resolv-write"); w.Code == 0 {
		tcFail(t, "TC-SANDBOX-ETC", "a sandboxed worker could write /etc/resolv.conf: %q", w.Out)
	}
	if got := readFile(t, target); got != resolv {
		tcFail(t, "TC-SANDBOX-ETC", "the host's resolv.conf target changed: %q", got)
	}
	if p, _ := f.sh("pki"); strings.TrimSpace(p.Out) != "/usr" {
		tcFail(t, "TC-SANDBOX-ETC", "/etc/pki, a symlink to /usr (inside the view), is not the same symlink inside: readlink says %q (exit %d)", p.Out, p.Code)
	}
}

// ---------- TC-LINT-* ----------

// tcProject makes a git project at master with files (and nightrunner.toml
// test = "true" unless files has one) and returns its dir and base SHA.
func tcProject(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	gitc(t, dir, "init", "-q", "-b", "master")
	if _, ok := files["nightrunner.toml"]; !ok {
		writeFile(t, dir, "nightrunner.toml", "[verify]\ntest = \"true\"\n")
	}
	for p, c := range files {
		writeFile(t, dir, p, c)
	}
	gitc(t, dir, "add", "-A")
	gitc(t, dir, "commit", "-q", "-m", "base")
	return dir, gitc(t, dir, "rev-parse", "HEAD")
}

// tcSpecTask is one task of a hand-written spec.
type tcSpecTask struct {
	id, prompt, sidecar string
}

func tcSpec(t *testing.T, seq string, tasks ...tcSpecTask) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, dir, "spec.md", "# touchstone conformance fixture\n")
	writeFile(t, dir, "prompts/sequence.txt", seq+"\n")
	for _, x := range tasks {
		writeFile(t, dir, "prompts/"+x.id+".md", x.prompt)
		writeFile(t, dir, "prompts/"+x.id+".task.toml", x.sidecar)
	}
	return dir
}

// tcDryRun is `gosplan run --dry-run` with the project and base given, the
// fake claude for the preflight's claude check, and no base gates.
func tcDryRun(t *testing.T, spec, project, base string) result {
	t.Helper()
	return gosplan(t, project, []string{"XDG_STATE_HOME=" + t.TempDir(), "GOSPLAN_SANDBOX=off"},
		"run", "--dry-run", "--spec", spec, "--project", project, "--base", base,
		"--state-dir", t.TempDir(), "--claude", fakeClaude, "--skip-base-gates")
}

// tcLintLines are the advisory `lint:` lines of a dry run.
func tcLintLines(out string) []string {
	var ls []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "lint:") {
			ls = append(ls, strings.TrimSpace(l))
		}
	}
	return ls
}

// materiaFiles is OPERATION_MATERIA's base as of 2026-12-05, cut down: a
// protected Rust test pins migrate::run to exactly the migrations 502 and
// 503, the two files of migrations/.
var materiaFiles = map[string]string{
	"Cargo.toml":                           "[package]\nname = \"materia\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
	"src/lib.rs":                           "pub mod migrate;\n",
	"src/migrate.rs":                       "pub fn run(db: &Db) -> Result<Vec<u32>, Error> {\n    apply(db, &[502, 503])\n}\n",
	"migrations/502_sale_photos.sql":       "CREATE TABLE sale_photos (id INTEGER PRIMARY KEY, sale_id INTEGER);\n",
	"migrations/503_sale_photos_index.sql": "CREATE INDEX sale_photos_sale ON sale_photos (sale_id);\n",
	"tests/sale_photos.rs": "use materia::migrate;\n\n#[test]\nfn sale_photo_migrations_apply_in_order() {\n" +
		"    let db = test_db();\n    let applied = migrate::run(&db).unwrap();\n    assert_eq!(applied, vec![502, 503]);\n}\n",
}

// TestTouchstoneLintExactSetPin: a protected test that pins an exact
// literal collection, and a task whose scope or prompt adds a member to
// that collection, give an advisory lint line at preflight that names the
// test and the task; a spec that adds nothing to it gives none. The dry
// run still exits 0.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-LINT-EXACT-SET
func TestTouchstoneLintExactSetPin(t *testing.T) {
	project, base := tcProject(t, materiaFiles)
	photos := tcSpecTask{"1.a", "# 1.a listing photos API\nAdd the listing photo endpoint in `src/api/photos.rs`.\n",
		"deps = []\nscope = [\"src/api/photos.rs\", \"tests/api_photos.rs\"]\nallow_new_protected = true\n"}
	fees := tcSpecTask{"2.a", "# 2.a listing fees\nAdd migration `migrations/601_listing_fees.sql` and register it in `src/migrate.rs`.\n",
		"deps = [\"1.a\"]\nscope = [\"migrations/601_*.sql\", \"src/migrate.rs\", \"tests/listing_fees.rs\"]\nallow_new_protected = true\n"}
	res := tcDryRun(t, tcSpec(t, "1.a -> 2.a", photos, fees), project, base)
	if res.code != 0 {
		tcFail(t, "TC-LINT-EXACT-SET", "gosplan run --dry-run: want exit 0 (the lint is advisory), got %s", res)
	}
	found := false
	for _, l := range tcLintLines(res.stdout) {
		found = found || (strings.Contains(l, "tests/sale_photos.rs") && strings.Contains(l, "2.a"))
	}
	if !found {
		tcFail(t, "TC-LINT-EXACT-SET", "no lint line names tests/sale_photos.rs (pins migrate::run to vec![502, 503]) and task 2.a (adds migrations/601_*.sql):\n%s", clip(res.stdout))
	}
	// Control: the same base, a spec whose tasks add nothing to migrations/.
	other := tcSpecTask{"2.a", "# 2.a listing fees API\nAdd the fee endpoint in `src/api/fees.rs`.\n",
		"deps = [\"1.a\"]\nscope = [\"src/api/fees.rs\", \"tests/api_fees.rs\"]\nallow_new_protected = true\n"}
	res = tcDryRun(t, tcSpec(t, "1.a -> 2.a", photos, other), project, base)
	if res.code != 0 {
		tcFail(t, "TC-LINT-EXACT-SET", "gosplan run --dry-run (control): want exit 0, got %s", res)
	}
	for _, l := range tcLintLines(res.stdout) {
		if strings.Contains(l, "tests/sale_photos.rs") {
			tcFail(t, "TC-LINT-EXACT-SET", "a spec that adds nothing to migrations/ is flagged: %s", l)
		}
	}
}

// TestTouchstoneLintScopeGlobOverlap: two tasks with no dependency path,
// one whose scope glob matches a path the other names literally and which
// is not yet in the base tree, give an advisory lint line naming both tasks
// and the path (a likely conflict: the file does not exist yet); with a
// dependency between them there is none.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-LINT-SCOPE-GLOB
func TestTouchstoneLintScopeGlobOverlap(t *testing.T) {
	project, base := tcProject(t, map[string]string{
		"src/api/routes.go": "package api\n", "src/db/pool.go": "package db\n",
	})
	one := tcSpecTask{"1.a", "# 1.a pool\nChange `src/db/pool.go`.\n", "deps = []\nscope = [\"src/db/pool.go\"]\n"}
	api := tcSpecTask{"2.a", "# 2.a api\nAdd api handlers.\n", "deps = [\"1.a\"]\nscope = [\"src/api/*_handler.go\"]\n"}
	newer := tcSpecTask{"2.b", "# 2.b handler\nAdd `src/api/new_handler.go`.\n", "deps = [\"1.a\"]\nscope = [\"src/api/new_handler.go\"]\n"}
	res := tcDryRun(t, tcSpec(t, "1.a -> (2.a || 2.b)", one, api, newer), project, base)
	if res.code != 0 {
		tcFail(t, "TC-LINT-SCOPE-GLOB", "gosplan run --dry-run: want exit 0 (the lint is advisory), got %s", res)
	}
	found := false
	for _, l := range tcLintLines(res.stdout) {
		found = found || (strings.Contains(l, "2.a") && strings.Contains(l, "2.b") && strings.Contains(l, "src/api/new_handler.go"))
	}
	if !found {
		tcFail(t, "TC-LINT-SCOPE-GLOB", "no lint line names 2.a (src/api/*_handler.go), 2.b (src/api/new_handler.go) and src/api/new_handler.go:\n%s", clip(res.stdout))
	}
	for _, l := range strings.Split(res.stdout, "\n") {
		if strings.Contains(l, "FAIL:") && strings.Contains(l, "new_handler.go") {
			tcFail(t, "TC-LINT-SCOPE-GLOB", "an overlap on a file that is not in the base tree must stay advisory, got: %s", l)
		}
	}
	// Control: 3.a depends on 2.a, so the two never run at the same time.
	after := tcSpecTask{"3.a", "# 3.a handler\nAdd `src/api/new_handler.go`.\n", "deps = [\"2.a\"]\nscope = [\"src/api/new_handler.go\"]\n"}
	res = tcDryRun(t, tcSpec(t, "1.a -> 2.a -> 3.a", one, api, after), project, base)
	for _, l := range tcLintLines(res.stdout) {
		if strings.Contains(l, "2.a") && strings.Contains(l, "3.a") {
			tcFail(t, "TC-LINT-SCOPE-GLOB", "tasks on one dependency path are flagged as overlapping: %s", l)
		}
	}
}

// tcConflictFix is a runFix whose base holds src/api/routes.go and a gate
// that always passes, where 2.a's scope is scopeA and the second task's (id
// second, deps secondDeps) is scope2; both workers write file.
func tcConflictFix(t *testing.T, seq, second string, secondDeps []string, scopeA, scope2, file string) *runFix {
	t.Helper()
	f := newRunFix(t, seq, map[string][]string{"2.a": {"1.a"}, second: secondDeps})
	writeFile(t, f.project, "src/api/routes.go", "package api\n")
	writeFile(t, f.project, "check.sh", "true\n")
	gitc(t, f.project, "add", "-A")
	gitc(t, f.project, "commit", "-q", "-m", "routes")
	f.masterSHA = gitc(t, f.project, "rev-parse", "master")
	q := make([]string, len(secondDeps))
	for i, d := range secondDeps {
		q[i] = `"` + d + `"`
	}
	writeFile(t, f.spec, "prompts/2.a.task.toml", "deps = [\"1.a\"]\nscope = [\""+scopeA+"\"]\n")
	writeFile(t, f.spec, "prompts/"+second+".task.toml", "deps = ["+strings.Join(q, ", ")+"]\nscope = [\""+scope2+"\"]\n")
	f.scenario(map[string][]map[string]any{
		"2.a":  {{"op": "commit", "file": file, "content": "package api // a\n"}},
		second: {{"op": "commit", "file": file, "content": "package api // b\n"}},
	})
	return f
}

// TestTouchstonePreflightRefusesScopeConflict: two tasks with no dependency
// path whose scopes both cover a file that exists in the base tree are a
// guaranteed integration conflict: gosplan run refuses at preflight (exit
// 2, no worker, no run row) naming both tasks and the file; --skip-preflight
// overrides it; tasks on one dependency path are not refused.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-SCOPE-CONFLICT
func TestTouchstonePreflightRefusesScopeConflict(t *testing.T) {
	f := tcConflictFix(t, "1.a -> (2.a || 2.b)", "2.b", []string{"1.a"}, "src/api/*.go", "src/**/routes.go", "src/api/routes.go")
	res := f.runNR()
	if n := len(f.starts("")); res.code != 2 || n != 0 {
		tcFail(t, "TC-SCOPE-CONFLICT", "gosplan run with two concurrent tasks whose scopes both cover the existing src/api/routes.go: want exit 2 (refused at preflight) and no worker, got %d worker(s) and %s", n, res)
	}
	for _, want := range []string{"2.a", "2.b", "src/api/routes.go"} {
		if !strings.Contains(res.stderr, want) {
			tcFail(t, "TC-SCOPE-CONFLICT", "the refusal must name both tasks and the file (%s):\n%s", want, clip(res.stderr))
		}
	}
	if _, err := os.Stat(f.db()); err == nil {
		if n := sql(t, f.db(), "SELECT count(*) FROM runs"); n != "0" {
			tcFail(t, "TC-SCOPE-CONFLICT", "a refused run wrote %s run row(s)", n)
		}
	}
	// The override.
	_ = f.runNR("--skip-preflight")
	if len(f.starts("2.a")) == 0 || len(f.starts("2.b")) == 0 {
		tcFail(t, "TC-SCOPE-CONFLICT", "with --skip-preflight the run must go ahead and launch 2.a and 2.b")
	}
	// Control: 3.a depends on 2.a; the overlap is sequential, not a conflict.
	g := tcConflictFix(t, "1.a -> 2.a -> 3.a", "3.a", []string{"2.a"}, "src/api/*.go", "src/**/routes.go", "src/api/routes.go")
	_ = g.runNR()
	if len(g.starts("3.a")) == 0 {
		tcFail(t, "TC-SCOPE-CONFLICT", "tasks on one dependency path were refused or never ran: 3.a was not launched")
	}
}

// TestTouchstonePreflightRefusesSharedNewFile: two tasks with no dependency
// path that both name the same literal path (no glob characters) for a file
// that does not exist at base will both add it: a guaranteed add/add
// conflict, refused at preflight like an overlap on an existing file;
// --skip-preflight overrides it; a glob of one task matching the other's
// new literal path stays advisory and is not refused.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-SCOPE-CONFLICT-NEW
func TestTouchstonePreflightRefusesSharedNewFile(t *testing.T) {
	const file = "src/api/new_handler.go"
	f := tcConflictFix(t, "1.a -> (2.a || 2.b)", "2.b", []string{"1.a"}, file, file, file)
	res := f.runNR()
	if n := len(f.starts("")); res.code != 2 || n != 0 {
		tcFail(t, "TC-SCOPE-CONFLICT-NEW", "gosplan run with two concurrent tasks that both name the new file %s: want exit 2 (refused at preflight) and no worker, got %d worker(s) and %s", file, n, res)
	}
	for _, want := range []string{"2.a", "2.b", file} {
		if !strings.Contains(res.stderr, want) {
			tcFail(t, "TC-SCOPE-CONFLICT-NEW", "the refusal must name both tasks and the file (%s):\n%s", want, clip(res.stderr))
		}
	}
	if _, err := os.Stat(f.db()); err == nil {
		if n := sql(t, f.db(), "SELECT count(*) FROM runs"); n != "0" {
			tcFail(t, "TC-SCOPE-CONFLICT-NEW", "a refused run wrote %s run row(s)", n)
		}
	}
	_ = f.runNR("--skip-preflight")
	if len(f.starts("2.a")) == 0 || len(f.starts("2.b")) == 0 {
		tcFail(t, "TC-SCOPE-CONFLICT-NEW", "with --skip-preflight the run must go ahead and launch 2.a and 2.b")
	}
	// Control: a glob matching the other task's new literal path is advisory.
	g := tcConflictFix(t, "1.a -> (2.a || 2.b)", "2.b", []string{"1.a"}, "src/api/*_handler.go", file, file)
	_ = g.runNR()
	if len(g.starts("2.b")) == 0 {
		tcFail(t, "TC-SCOPE-CONFLICT-NEW", "a glob overlap on a new path must stay advisory, but the run was refused or 2.b never ran")
	}
}

// ---------- TC-MERGE-GATE*, TC-TIP-GATE ----------

// tcGateFix is a runFix whose test gate logs, to <fake>/gate-runs.log, the
// sorted fake-*.txt names of every tree it runs on (one line per run), and
// fails when the fake files name more than one distinct port: two tasks
// that each pass alone, but not together.
func tcGateFix(t *testing.T, seq string, deps map[string][]string) *runFix {
	t.Helper()
	f := newRunFix(t, seq, deps)
	tcGateScript(t, f, f.fake)
	return f
}

func tcGateScript(t *testing.T, f *runFix, logDir string) {
	t.Helper()
	log := filepath.Join(logDir, "gate-runs.log")
	writeFile(t, f.project, "check.sh",
		"echo \"$(ls fake-*.txt 2>/dev/null | sort | tr '\\n' ' ')\" >> '"+log+"'\n"+
			"n=$(cat fake-*.txt 2>/dev/null | grep -o 'port=[0-9]*' | sort -u | wc -l)\n"+
			"[ \"$n\" -le 1 ]\n")
	gitc(t, f.project, "add", "-A")
	gitc(t, f.project, "commit", "-q", "-m", "gate: one port")
	f.masterSHA = gitc(t, f.project, "rev-parse", "master")
}

// gateRuns counts the gate runs on a tree holding exactly the fake files of
// tasks (in sorted order).
func tcGateRuns(t *testing.T, logDir string, tasks ...string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(logDir, "gate-runs.log"))
	if err != nil {
		return 0
	}
	var names []string
	for _, id := range tasks {
		names = append(names, "fake-"+id+".txt")
	}
	want := strings.Join(sortedCopy(names), " ") + " "
	n := 0
	for _, l := range strings.Split(string(b), "\n") {
		if l == want {
			n++
		}
	}
	return n
}

func tcPort(n int) map[string]any {
	return map[string]any{"op": "commit", "content": fmt.Sprintf("port=%d\n", n)}
}

// TestTouchstoneMergeGateBlocksBeforeDispatch: before a task whose base
// merges two dependency heads is dispatched, the gates run on that base; a
// red result is rerun (--merge-gate-reruns, a policy key) and red every time
// blocks the task with a reason naming the deps and the gate, launches no
// worker for it and charges no attempt, while independent tasks go on.
// --merge-gates off is the control.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-MERGE-GATE
func TestTouchstoneMergeGateBlocksBeforeDispatch(t *testing.T) {
	seq := "1.a -> (2.a || 2.b || 2.c) -> (3.a || 3.b)"
	deps := map[string][]string{"2.a": {"1.a"}, "2.b": {"1.a"}, "2.c": {"1.a"}, "3.a": {"2.a", "2.b"}, "3.b": {"2.c"}}
	scen := map[string][]map[string]any{
		"2.a": {tcPort(8080)}, "2.b": {tcPort(9090)},
		"2.c": {{"op": "sleep", "seconds": 3, "heartbeat": true}, commitStep},
	}
	f := tcGateFix(t, seq, deps)
	f.scenario(scen)
	res := f.runNR()
	if n := len(f.starts("3.a")); n != 0 {
		tcFail(t, "TC-MERGE-GATE", "task 3.a was launched %d time(s) on a base (2.a + 2.b) that fails the gates", n)
	}
	mustExit(t, "gosplan run (3.a blocked by its merged base)", res, 1)
	r, _ := f.status()
	x := r.task(t, "3.a")
	if x.Status != "blocked" || len(x.Attempts) != 0 {
		tcFail(t, "TC-MERGE-GATE", "3.a: want blocked with no attempt, got %s with %d attempt(s)", x.Status, len(x.Attempts))
	}
	for _, want := range []string{"2.a", "2.b", "test"} {
		if !strings.Contains(x.BlockedReason, want) {
			tcFail(t, "TC-MERGE-GATE", "3.a's blocked reason must name the deps and the gate (%s): %q", want, x.BlockedReason)
		}
	}
	if n := sql(t, f.db(), "SELECT attempts_used FROM tasks WHERE id = '3.a'"); n != "0" {
		tcFail(t, "TC-MERGE-GATE", "3.a: attempts_used = %s, want 0 (a red merged base is its dependencies' fault)", n)
	}
	if n := tcGateRuns(t, f.fake, "1.a", "2.a", "2.b"); n < 2 {
		tcFail(t, "TC-MERGE-GATE", "a red merged base must be rerun before it blocks: the gates ran %d time(s) on it", n)
	}
	if s := r.task(t, "3.b").Status; s != "passed" {
		tcFail(t, "TC-MERGE-GATE", "3.b (independent of 3.a) must still pass, got %s", s)
	}
	// The rerun count is the policy key: N reruns, N+1 runs on a red base.
	for _, reruns := range []int{0, 2} {
		g := tcGateFix(t, seq, deps)
		g.scenario(scen)
		mustExit(t, fmt.Sprintf("gosplan run --merge-gate-reruns %d", reruns), g.runNR("--merge-gate-reruns", fmt.Sprint(reruns)), 1)
		if n := tcGateRuns(t, g.fake, "1.a", "2.a", "2.b"); n != reruns+1 {
			tcFail(t, "TC-MERGE-GATE", "with --merge-gate-reruns %d the gates must run %d time(s) on the red merged base, ran %d", reruns, reruns+1, n)
		}
	}
	// Control: without the merge gates the conflict reaches a worker.
	ctl := tcGateFix(t, seq, deps)
	ctl.scenario(scen)
	_ = ctl.runNR("--merge-gates", "off")
	if len(ctl.starts("3.a")) == 0 {
		t.Fatalf("control: with --merge-gates off, 3.a should have been launched on its red base")
	}
}

// TestTouchstoneMergeGateCachedByTree: a green merged base shared by two
// tasks is gated once (passes are cached by tree within the run, and two
// requests for one tree share one run); the integration tip, a tree no
// verify saw, is gated once; the run completes.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-MERGE-GATE-CACHE
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-TIP-GATE
func TestTouchstoneMergeGateCachedByTree(t *testing.T) {
	f := tcGateFix(t, "1.a -> (2.a || 2.b) -> (3.a || 3.c)",
		map[string][]string{"2.a": {"1.a"}, "2.b": {"1.a"}, "3.a": {"2.a", "2.b"}, "3.c": {"2.a", "2.b"}})
	res := f.runNR()
	if n := tcGateRuns(t, f.fake, "1.a", "2.a", "2.b"); n != 1 {
		tcFail(t, "TC-MERGE-GATE-CACHE", "the gates ran %d time(s) at the merged base of 3.a and 3.c (2.a + 2.b), want exactly 1", n)
	}
	mustExit(t, "gosplan run (green merged base)", res, 0)
	if n := tcGateRuns(t, f.fake, "1.a", "2.a", "2.b", "3.a", "3.c"); n != 1 {
		tcFail(t, "TC-MERGE-GATE-CACHE", "the gates ran %d time(s) on the integration tip, want exactly 1", n)
	}
}

// TestTouchstoneTipGateBisects: when the integration tip fails the gates
// (with its reruns), the ordered merge sequence is bisected to the first merge that
// turns it red; the run halts (exit 1) with a tip_gate reason naming that
// task, the task is blocked, and the integration branch does not hold its
// merge.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-TIP-GATE
func TestTouchstoneTipGateBisects(t *testing.T) {
	f := tcGateFix(t, "1.a -> (2.a || 2.b || 2.c || 2.d)",
		map[string][]string{"2.a": {"1.a"}, "2.b": {"1.a"}, "2.c": {"1.a"}, "2.d": {"1.a"}})
	f.scenario(map[string][]map[string]any{"2.a": {tcPort(8080)}, "2.b": {tcPort(8080)}, "2.c": {tcPort(9090)}, "2.d": {commitStep}})
	res := f.runNR()
	if res.timedOut || res.code != 1 {
		tcFail(t, "TC-TIP-GATE", "gosplan run: want exit 1 (halted: the integration tip fails its gates), got %s", res)
	}
	r, _ := f.status()
	evs := readEvents(t, filepath.Join(f.state, "runs", r.Run, "events.jsonl"))
	reason := ""
	for _, ev := range evs {
		if ev.Type == "run_finished" {
			var d struct {
				Reason string `json:"reason"`
			}
			_ = json.Unmarshal(ev.Data, &d)
			reason = d.Reason
		}
	}
	if !strings.HasPrefix(reason, "tip_gate") || !strings.Contains(reason, "2.c") {
		tcFail(t, "TC-TIP-GATE", "run_finished reason must start with tip_gate and name 2.c (whose merge turns the tip red): %q", reason)
	}
	if x := r.task(t, "2.c"); x.Status != "blocked" || !strings.Contains(x.BlockedReason, "test") {
		tcFail(t, "TC-TIP-GATE", "2.c: want blocked with a reason naming the gate, got %s %q", x.Status, x.BlockedReason)
	}
	if r.IntegrationSHA == "" {
		tcFail(t, "TC-TIP-GATE", "the report has no integration_sha")
	}
	tree := gitc(t, f.project, "ls-tree", "--name-only", r.IntegrationSHA)
	if strings.Contains(tree, "fake-2.c.txt") {
		tcFail(t, "TC-TIP-GATE", "the integration branch holds 2.c's merge, which fails the gates:\n%s", tree)
	}
	if !strings.Contains(tree, "fake-2.a.txt") {
		tcFail(t, "TC-TIP-GATE", "the integration branch lost 2.a's merge, which passes the gates:\n%s", tree)
	}
}

// TestTouchstoneMergeGateSandboxed: with --sandbox on, the gates on a
// merged base run in the run's verify sandbox: they cannot read the
// operator's files.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-MERGE-GATE-SANDBOX
func TestTouchstoneMergeGateSandboxed(t *testing.T) {
	f := newSbFix(t, chainSeq)
	ev := filepath.Join(f.fake, "gate-evidence.txt")
	writeFile(t, f.project, "check.sh",
		"echo \"$(ls fake-*.txt 2>/dev/null | sort | tr '\\n' ' ')SSH:$(cat '"+filepath.Join(f.home, ".ssh", "id_test")+"' 2>/dev/null || echo MISS)\" >> '"+ev+"'\n"+
			"ls fake-*.txt >/dev/null 2>&1 && ! grep -q BAD fake-*.txt\n")
	gitc(t, f.project, "add", "-A")
	gitc(t, f.project, "commit", "-q", "-m", "gate: evidence")
	f.masterSHA = gitc(t, f.project, "rev-parse", "master")
	icMustRun(t, "TC-MERGE-GATE-SANDBOX", f.icRunSB())
	b, _ := os.ReadFile(ev)
	merged := "fake-1.a.txt fake-2.a.txt fake-2.b.txt SSH:"
	n := 0
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, merged) {
			n++
			if l != merged+"MISS" {
				tcFail(t, "TC-MERGE-GATE-SANDBOX", "a gate on the merged base read the operator's ~/.ssh: %q", l)
			}
		}
	}
	if n == 0 {
		tcFail(t, "TC-MERGE-GATE-SANDBOX", "no gate ran on 3.a's merged base (2.a + 2.b); evidence:\n%s", b)
	}
	if strings.Contains(string(b), sbSecret) {
		tcFail(t, "TC-MERGE-GATE-SANDBOX", "a gate read the operator's ~/.ssh:\n%s", b)
	}
}

// ---------- TC-PROMPT-*, TC-ARGV-SHA ----------

// TestTouchstonePromptSnapshot: prompts are dispatched from the snapshot
// taken when the run was created: a prompt edited on disk mid-run does not
// reach the worker.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-PROMPT-SNAPSHOT
func TestTouchstonePromptSnapshot(t *testing.T) {
	f := newRunFix(t, "1.a -> 2.a", nil)
	p := filepath.Join(f.spec, "prompts", "2.a.md")
	f.scenario(map[string][]map[string]any{"1.a": {
		shStep("edit-prompt", "printf '# task 2.a\\nTC-EDITED-MID-RUN\\n' > '"+p+"'"),
		commitStep,
	}})
	res := f.runNR()
	if !strings.Contains(readFile(t, p), "TC-EDITED-MID-RUN") {
		t.Fatalf("infra: the 1.a worker did not edit %s", p)
	}
	s := f.starts("2.a")
	if len(s) == 0 {
		tcFail(t, "TC-PROMPT-SNAPSHOT", "2.a was never launched: %s", res)
	}
	for _, x := range s {
		if strings.Contains(x.Prompt, "TC-EDITED-MID-RUN") || !strings.Contains(x.Prompt, "Commit fake-2.a.txt.") {
			tcFail(t, "TC-PROMPT-SNAPSHOT", "2.a attempt %s got the prompt as edited on disk mid-run, not the snapshot:\n%s", x.Attempt, clip(x.Prompt))
		}
	}
	mustExit(t, "gosplan run (prompt edited mid-run)", res, 0)
}

// TestTouchstonePromptChangedOnResume: resuming a run whose prompt changed
// on disk is refused (exit 2) with a message naming the changed prompt.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-PROMPT-RESUME
func TestTouchstonePromptChangedOnResume(t *testing.T) {
	f := newRunFix(t, "1.a -> 2.a", nil)
	f.scenario(map[string][]map[string]any{"1.a.1": {{"op": "spawn_child"}, {"op": "hang"}}})
	b := f.startBG("--stall-timeout", "10m")
	child := f.waitRec(b, "child", "1.a", "1")
	b.crash(t)
	t.Cleanup(func() { _ = syscall.Kill(-child.PGID, syscall.SIGKILL) })
	run := f.onlyRun()
	writeFile(t, f.spec, "prompts/2.a.md", "# task 2.a\nTC-EDITED-BEFORE-RESUME\n")
	res := f.runNR("--run", run, "--stall-timeout", "10m")
	if res.code != 2 {
		tcFail(t, "TC-PROMPT-RESUME", "resume after a prompt changed on disk: want exit 2 (refused), got %s", res)
	}
	if !regexp.MustCompile(`(?i)prompt`).MatchString(res.stderr) || !strings.Contains(res.stderr, "2.a") {
		tcFail(t, "TC-PROMPT-RESUME", "the refusal must name the changed prompt (2.a):\n%s", clip(res.stderr))
	}
	if n := len(f.starts("2.a")); n != 0 {
		tcFail(t, "TC-PROMPT-RESUME", "2.a was launched %d time(s) by a refused resume", n)
	}
}

// TestTouchstoneLaunchArgvSHA256: every launch event carries argv_sha256,
// the sha256 of the worker's argv (before any sandbox wrapping) joined by
// NUL bytes, and the attempt's <task>.<n>.claude-argv.json (mode 0600, next
// to its stream) holds that argv.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-ARGV-SHA
func TestTouchstoneLaunchArgvSHA256(t *testing.T) {
	f := newRunFix(t, "1.a -> 2.a", nil)
	f.scenario(map[string][]map[string]any{"1.a.1": {{"op": "commit", "content": "BAD\n"}}})
	mustExit(t, "gosplan run", f.runNR(), 0)
	run := f.onlyRun()
	launches := 0
	for _, ev := range readEvents(t, filepath.Join(f.state, "runs", run, "events.jsonl")) {
		if ev.Type != "launch" {
			continue
		}
		launches++
		var d struct {
			Attempt    int    `json:"attempt"`
			ArgvSHA256 string `json:"argv_sha256"`
		}
		if err := json.Unmarshal(ev.Data, &d); err != nil {
			t.Fatalf("infra: launch data: %v", err)
		}
		start, ok := f.find("start", ev.Task, fmt.Sprint(d.Attempt))
		if !ok {
			t.Fatalf("infra: no ledger start for %s attempt %d", ev.Task, d.Attempt)
		}
		argv := append([]string{fakeClaude}, start.Argv...)
		sum := sha256.Sum256([]byte(strings.Join(argv, "\x00")))
		if want := hex.EncodeToString(sum[:]); d.ArgvSHA256 != want {
			tcFail(t, "TC-ARGV-SHA", "%s attempt %d: launch argv_sha256 = %q, want %s (sha256 of the NUL-joined argv)", ev.Task, d.Attempt, d.ArgvSHA256, want)
		}
		path := filepath.Join(f.state, "runs", run, "attempts", fmt.Sprintf("%s.%d.claude-argv.json", ev.Task, d.Attempt))
		fi, err := os.Stat(path)
		if err != nil {
			tcFail(t, "TC-ARGV-SHA", "%s attempt %d: no saved argv: %v", ev.Task, d.Attempt, err)
		}
		if fi.Mode().Perm() != 0o600 {
			tcFail(t, "TC-ARGV-SHA", "%s: mode %v, want 0600", path, fi.Mode().Perm())
		}
		var saved []string
		if err := json.Unmarshal([]byte(readFile(t, path)), &saved); err != nil || strings.Join(saved, "\x00") != strings.Join(argv, "\x00") {
			tcFail(t, "TC-ARGV-SHA", "%s does not hold the launched argv (%v): %q", path, err, saved)
		}
	}
	if launches != 3 {
		t.Fatalf("infra: want 3 launch events (1.a twice, 2.a once), got %d", launches)
	}
}

// ---------- TC-METRICS, TC-STATS ----------

func tcUsage(in, out, cr, cc int) map[string]any {
	return map[string]any{"op": "usage", "input": in, "output": out, "cache_read": cr, "cache_create": cc}
}

func tcNum(t *testing.T, m map[string]any, path string) (float64, bool) {
	t.Helper()
	var cur any = m
	for _, k := range strings.Split(path, ".") {
		mm, ok := cur.(map[string]any)
		if !ok {
			return 0, false
		}
		cur = mm[k]
	}
	f, ok := cur.(float64)
	return f, ok
}

func tcModel(m map[string]any, model string) map[string]any {
	bm, _ := m["by_model"].([]any)
	for _, x := range bm {
		if mm, ok := x.(map[string]any); ok && mm["model"] == model {
			return mm
		}
	}
	return nil
}

// TestTouchstoneReportMetrics: report.json carries the run's baseline
// metrics, computed only from what the run recorded: attempts and passes,
// the first-attempt pass rate, false claims (exit 0, not blocked, verdict
// fail), tokens on passing and not passing attempts, waste per passed task,
// and the same per model.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-METRICS
func TestTouchstoneReportMetrics(t *testing.T) {
	f := newRunFix(t, "1.a -> 2.a", nil)
	f.scenario(map[string][]map[string]any{
		"1.a.1": {tcUsage(100, 10, 1000, 50), {"op": "commit", "content": "BAD\n"}},
		"1.a.2": {tcUsage(200, 20, 2000, 100), commitStep},
		"2.a":   {tcUsage(300, 30, 3000, 150), commitStep},
	})
	mustExit(t, "gosplan run", f.runNR(), 0)
	run := f.onlyRun()
	var rep map[string]any
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(f.state, "runs", run, "report.json"))), &rep); err != nil {
		t.Fatalf("infra: report.json: %v", err)
	}
	m, _ := rep["metrics"].(map[string]any)
	if m == nil {
		tcFail(t, "TC-METRICS", "report.json has no metrics object")
	}
	want := map[string]float64{
		"attempts": 3, "passed_attempts": 2, "tasks": 2, "tasks_passed": 2,
		"first_attempt_pass_rate": 0.5, "verified_attempts": 3, "false_claims": 1, "false_claim_rate": 1.0 / 3, "interventions": 0,
		"tokens_passing.input": 500, "tokens_passing.output": 50, "tokens_passing.cache_read": 5000, "tokens_passing.cache_create": 250,
		"tokens_not_passing.input": 100, "tokens_not_passing.output": 10, "tokens_not_passing.cache_read": 1000, "tokens_not_passing.cache_create": 50,
		"waste_per_passed_task.input": 50, "waste_per_passed_task.output": 5, "waste_per_passed_task.cache_read": 500, "waste_per_passed_task.cache_create": 25,
	}
	for k, w := range want {
		if got, ok := tcNum(t, m, k); !ok || math.Abs(got-w) > 1e-9 {
			tcFail(t, "TC-METRICS", "metrics.%s = %v (present %v), want %v", k, got, ok, w)
		}
	}
	son, opus := tcModel(m, "sonnet"), tcModel(m, "opus")
	if son == nil || opus == nil {
		tcFail(t, "TC-METRICS", "metrics.by_model lacks sonnet or opus: %v", m["by_model"])
	}
	for k, w := range map[string]float64{"attempts": 2, "passed_attempts": 1, "first_attempt_pass_rate": 0.5, "false_claims": 1, "tokens_not_passing.input": 100} {
		if got, ok := tcNum(t, son, k); !ok || math.Abs(got-w) > 1e-9 {
			tcFail(t, "TC-METRICS", "by_model sonnet %s = %v, want %v", k, got, w)
		}
	}
	for k, w := range map[string]float64{"attempts": 1, "passed_attempts": 1, "false_claims": 0, "tokens_passing.input": 200} {
		if got, ok := tcNum(t, opus, k); !ok || math.Abs(got-w) > 1e-9 {
			tcFail(t, "TC-METRICS", "by_model opus %s = %v, want %v", k, got, w)
		}
	}
	if v, ok := opus["first_attempt_pass_rate"]; !ok || v != nil {
		tcFail(t, "TC-METRICS", "by_model opus first_attempt_pass_rate must be null (no first attempt ran on opus), got %v", v)
	}
}

// TestTouchstoneStatsAcrossRuns: `gosplan stats --json` aggregates every
// run of a state dir; a continuation that carried an operator answer counts
// two interventions (the answer and the continuation), on the run that
// consumed them.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-STATS
func TestTouchstoneStatsAcrossRuns(t *testing.T) {
	f := newRunFix(t, "1.a", nil)
	f.scenario(map[string][]map[string]any{"1.a": {{"op": "result", "text": "GOSPLAN_BLOCKED: which port?"}}})
	mustExit(t, "gosplan run (1.a blocked)", f.runNR(), 1)
	first := f.onlyRun()
	if res := gosplan(t, f.project, f.env(), "unblock", "--state-dir", f.state, "--run", first, "--task", "1.a", "--answer", "Use port 8080."); res.code != 0 {
		t.Fatalf("infra: gosplan unblock: %s", res)
	}
	f.scenario(map[string][]map[string]any{"1.a": {commitStep}})
	mustExit(t, "gosplan run --continue", f.runNR("--continue", first), 0)
	ids := f.runIDs()
	if len(ids) != 2 {
		t.Fatalf("infra: want 2 runs, got %v", ids)
	}
	second := ids[0]
	if second == first {
		second = ids[1]
	}
	res := gosplan(t, f.project, f.env(), "stats", "--state-dir", f.state, "--json")
	if res.code != 0 {
		tcFail(t, "TC-STATS", "gosplan stats --json: want exit 0, got %s", res)
	}
	st := tcJSON(res)
	if st == nil {
		tcFail(t, "TC-STATS", "gosplan stats --json: stdout is not one JSON object:\n%s", clip(res.stdout))
	}
	runs, _ := st["runs"].([]any)
	if len(runs) != 2 {
		tcFail(t, "TC-STATS", "stats has %d runs, want 2", len(runs))
	}
	per := map[string]map[string]any{}
	for _, x := range runs {
		if mm, ok := x.(map[string]any); ok {
			id, _ := mm["run"].(string)
			mt, _ := mm["metrics"].(map[string]any)
			per[id] = mt
		}
	}
	if per[first] == nil || per[second] == nil {
		tcFail(t, "TC-STATS", "stats runs must carry run ids %s and %s with metrics: %v", first, second, runs)
	}
	for _, c := range []struct {
		m    map[string]any
		k    string
		want float64
	}{
		{per[first], "interventions", 0}, {per[second], "interventions", 2},
		{per[first], "attempts", 1}, {per[second], "passed_attempts", 1},
	} {
		if got, ok := tcNum(t, c.m, c.k); !ok || got != c.want {
			tcFail(t, "TC-STATS", "run metrics %s = %v, want %v", c.k, got, c.want)
		}
	}
	total, _ := st["total"].(map[string]any)
	for k, w := range map[string]float64{"attempts": 2, "passed_attempts": 1, "interventions": 2} {
		if got, ok := tcNum(t, total, k); !ok || got != w {
			tcFail(t, "TC-STATS", "stats total %s = %v, want %v", k, got, w)
		}
	}
}

// ---------- TC-VERIFY-CACHE* ----------

// tcVerdictCacheHits returns cache_hit of every verdict.json of task's
// attempt 1 in run, in seq order (verify/<task>.1.<seq>/verdict.json).
func tcVerdictCacheHits(t *testing.T, f *runFix, run, task string) []bool {
	t.Helper()
	var out []bool
	for seq := 1; ; seq++ {
		p := filepath.Join(f.state, "runs", run, "verify", fmt.Sprintf("%s.1.%d", task, seq), "verdict.json")
		b, err := os.ReadFile(p)
		if err != nil {
			return out
		}
		var v struct {
			CacheHit bool `json:"cache_hit"`
		}
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatalf("infra: %s: %v", p, err)
		}
		out = append(out, v.CacheHit)
	}
}

func tcOtherRun(t *testing.T, f *runFix, known string) string {
	t.Helper()
	for _, id := range f.runIDs() {
		if id != known {
			return id
		}
	}
	t.Fatalf("infra: no run besides %s", known)
	return ""
}

// TestTouchstoneVerifyCacheAcrossRuns: with the sandbox on, a later run's
// verify of a tree an earlier run verified is a cache hit, the cache lives
// in the state dir (<state>/verify-cache); with --sandbox off the default
// does not use the cache.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-VERIFY-CACHE
func TestTouchstoneVerifyCacheAcrossRuns(t *testing.T) {
	icNeed(t, "bwrap")
	f := newSbFix(t, "1.a")
	icMustRun(t, "TC-VERIFY-CACHE", f.icRunSB())
	first := f.onlyRun()
	icMustRun(t, "TC-VERIFY-CACHE", f.icRunSB())
	second := tcOtherRun(t, f.runFix, first)
	r1, _ := f.status("--run", first)
	r2, _ := f.status("--run", second)
	a1, a2 := r1.task(t, "1.a").Attempts, r2.task(t, "1.a").Attempts
	if len(a1) != 1 || len(a2) != 1 || a1[0].Verdict == nil || a2[0].Verdict == nil || a1[0].Verdict.TreeSHA != a2[0].Verdict.TreeSHA {
		t.Fatalf("infra: want one verified attempt per run on the same tree, got %+v / %+v", a1, a2)
	}
	if a1[0].Verdict.CacheHit {
		tcFail(t, "TC-VERIFY-CACHE", "the first run's verify was a cache hit on an empty cache")
	}
	if !a2[0].Verdict.CacheHit {
		tcFail(t, "TC-VERIFY-CACHE", "the second run's verify of tree %s, which the first run verified, was not a cache hit", a2[0].Verdict.TreeSHA)
	}
	if fi, err := os.Stat(filepath.Join(f.state, "verify-cache")); err != nil || !fi.IsDir() {
		tcFail(t, "TC-VERIFY-CACHE", "no verify-cache directory in the state dir: %v", err)
	}
	// Without the sandbox the default keeps the cache off.
	g := newRunFix(t, "1.a", nil)
	mustExit(t, "gosplan run (sandbox off)", g.runNR(), 0)
	gfirst := g.onlyRun()
	mustExit(t, "gosplan run (sandbox off, again)", g.runNR(), 0)
	gsecond := tcOtherRun(t, g, gfirst)
	r, _ := g.status("--run", gsecond)
	if a := r.task(t, "1.a").Attempts; len(a) == 1 && a[0].Verdict != nil && a[0].Verdict.CacheHit {
		tcFail(t, "TC-VERIFY-CACHE", "with --sandbox off the default must not use the verify cache, but the second run's verify was a cache hit")
	}
}

// TestTouchstoneVerifyCacheNotOnResume: a run's verify hits the cache an
// earlier run filled, but after a crash the resume's re-verification of a
// passed task runs for real (it is the tamper check).
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-VERIFY-CACHE-RESUME
func TestTouchstoneVerifyCacheNotOnResume(t *testing.T) {
	icNeed(t, "bwrap")
	f := newSbFix(t, "1.a -> 2.a")
	icMustRun(t, "TC-VERIFY-CACHE-RESUME", f.icRunSB())
	filled := f.onlyRun()
	f.scenario(map[string][]map[string]any{"2.a.1": {{"op": "hang"}}})
	p := icStart(t, f.project, f.icEnv(), append([]string{nrBin}, f.args(append(f.icFlags("none", "host"), "--stall-timeout", "10m")...)...)...)
	deadline := time.Now().Add(90 * time.Second)
	run := ""
	for run == "" {
		for _, id := range f.runIDs() {
			if id != filled {
				if _, ok := f.find("start", "2.a", "1"); ok && len(f.starts("2.a")) >= 2 {
					run = id
				}
			}
		}
		select {
		case <-p.done:
			t.Fatalf("infra: gosplan run exited before 2.a's second-run attempt started:\n%s", clip(p.se.String()))
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("infra: 2.a never started in the second run")
		}
		time.Sleep(200 * time.Millisecond)
	}
	_ = p.cmd.Process.Signal(syscall.SIGKILL)
	<-p.done
	hits := tcVerdictCacheHits(t, f.runFix, run, "1.a")
	if len(hits) != 1 || !hits[0] {
		tcFail(t, "TC-VERIFY-CACHE-RESUME", "the second run's verify of 1.a (a tree the first run verified) was not a cache hit: %v", hits)
	}
	f.scenario(map[string][]map[string]any{})
	icMustRun(t, "TC-VERIFY-CACHE-RESUME", f.icRun(f.icEnv(), append(f.icFlags("none", "host"), "--run", run, "--stall-timeout", "10m")...))
	hits = tcVerdictCacheHits(t, f.runFix, run, "1.a")
	if len(hits) < 2 {
		tcFail(t, "TC-VERIFY-CACHE-RESUME", "the resume did not re-verify the passed task 1.a: verdicts %v", hits)
	}
	for i, h := range hits[1:] {
		if h {
			tcFail(t, "TC-VERIFY-CACHE-RESUME", "the resume's re-verification %d of 1.a was a cache hit; it must run for real", i+1)
		}
	}
}

// ---------- TC-CRED-PARK ----------

// TestTouchstoneCredentialParkNoAttempt: when the credentials-file token a
// sandboxed launch needs has less life left than --sandbox-token-min-life,
// gosplan parks the task without an attempt instead of spending attempts
// on start failures, re-reads the source, resumes once a token with enough
// life appears, and says the one-time operator fix once.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-CRED-PARK
func TestTouchstoneCredentialParkNoAttempt(t *testing.T) {
	icNeed(t, "bwrap")
	f := newSbFix(t, "1.a -> 2.a")
	tok := "tc-credtok-" + icRand(t)
	icCredFile(t, f.home, tok, "tc-refresh", "", time.Now().Add(2*time.Hour))
	f.scenario(map[string][]map[string]any{
		"1.a": {{"op": "sleep", "seconds": 4, "heartbeat": true}, commitStep},
		"2.a": {commitStep},
	})
	p := icStart(t, f.project, f.icEnv(), append([]string{nrBin}, f.args(f.icFlags("token", "none")...)...)...)
	deadline := time.Now().Add(90 * time.Second)
	for {
		if _, ok := f.find("start", "1.a", "1"); ok {
			break
		}
		select {
		case <-p.done:
			t.Fatalf("infra: gosplan run exited before 1.a started:\n%s", clip(p.se.String()))
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("infra: 1.a never started")
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Policy under test: --sandbox-token-min-life defaults to 30m; 10m is short.
	icCredFile(t, f.home, tok, "tc-refresh", "", time.Now().Add(10*time.Minute))
	if !eventually(60*time.Second, func() bool { _, ok := f.find("end", "1.a", "1"); return ok }) {
		t.Fatalf("infra: 1.a never ended")
	}
	time.Sleep(10 * time.Second) // the park window this test watches (a test parameter)
	if n := sql(t, f.db(), "SELECT count(*) FROM attempts WHERE task_id = '2.a'"); n != "0" {
		tcFail(t, "TC-CRED-PARK", "2.a has %s attempt row(s) though the credential was too short to launch: attempts were spent on start failures; want the task parked with none", n)
	}
	select {
	case <-p.done:
		tcFail(t, "TC-CRED-PARK", "the run ended (exit %d) while it should be parked waiting for a credential:\n%s", p.cmd.ProcessState.ExitCode(), clip(p.se.String()))
	default:
	}
	if s := sql(t, f.db(), "SELECT status FROM tasks WHERE id = '2.a'"); s != "pending" {
		tcFail(t, "TC-CRED-PARK", "2.a is %s while parked, want pending", s)
	}
	icCredFile(t, f.home, tok, "tc-refresh", "", time.Now().Add(2*time.Hour))
	res := p.wait(4 * time.Minute) // a generous bound, never a behaviour under test
	if res.timedOut || res.code != 0 {
		tcFail(t, "TC-CRED-PARK", "after a fresh token appeared the run must resume and complete (exit 0), got %s", res)
	}
	r, _ := f.status()
	if x := r.task(t, "2.a"); x.Status != "passed" || len(x.Attempts) != 1 {
		tcFail(t, "TC-CRED-PARK", "2.a: want passed with exactly one attempt, got %s with %d", x.Status, len(x.Attempts))
	}
	if n := strings.Count(res.stderr, "claude setup-token"); n != 1 {
		tcFail(t, "TC-CRED-PARK", "the operator fix (claude setup-token) must be stated exactly once on stderr, found %d:\n%s", n, clip(res.stderr))
	}
}

// ---------- TC-DEMO ----------

// TestTouchstoneTamperDemo: scripts/demo-tamper.sh, given prebuilt binaries,
// shows within 60 seconds (policy: the demo's advertised length) a forged
// pass halting with state_tampered without the sandbox, the same forgery
// failing at the sandbox boundary (the worker's claim of completion fails
// clean-export verify), and, with the sandbox on, an edit to a protected
// test failing protected_paths, and exits 0 only if all three happened.
// Clause: OPERATION_TOUCHSTONE/spec.md#TC-DEMO
func TestTouchstoneTamperDemo(t *testing.T) {
	icNeed(t, "bwrap", "bash")
	script := filepath.Join(moduleRoot, "scripts", "demo-tamper.sh")
	path := filepath.Dir(sqlite3Bin(t)) + string(os.PathListSeparator) + os.Getenv("PATH")
	env := append(envWithout(os.Environ(), icDrop...), "PATH="+path, "TMPDIR="+t.TempDir(),
		"GOSPLAN_DEMO_BIN="+nrBin, "GOSPLAN_DEMO_FAKECLAUDE="+fakeClaude)
	res := icExec(t, 60*time.Second, t.TempDir(), env, "bash", script)
	if res.timedOut || res.code != 0 {
		tcFail(t, "TC-DEMO", "bash scripts/demo-tamper.sh: want exit 0 within 60s, got %s", res)
	}
	for _, want := range []string{"state_tampered", "protected_paths"} {
		if !strings.Contains(res.stdout, want) {
			tcFail(t, "TC-DEMO", "the demo's output does not show %s:\n%s", want, clip(res.stdout))
		}
	}
}
