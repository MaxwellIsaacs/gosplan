package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/events"
	"github.com/MaxwellIsaacs/gosplan/internal/verify"
)

// vaFailedFixture signs a FAILED verdict with a fresh key and returns the key
// and envelope paths.
func vaFailedFixture(t *testing.T) (key, env string) {
	t.Helper()
	dir := t.TempDir()
	key = filepath.Join(dir, "k")
	if code := cmdKeygen([]string{"--out", key}); code != 0 {
		t.Fatalf("keygen exit %d", code)
	}
	v := verify.Verdict{
		Task: "1.a", BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), TreeSHA: strings.Repeat("c", 40),
		Gates: []events.GateData{
			{Name: "committed_work", Status: events.GatePass},
			{Name: "cmd:test", Status: events.GateFail},
		},
		Result: "fail", FailedGates: []string{"cmd:test"},
	}
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	vpath := filepath.Join(dir, "verdict.json")
	if err := os.WriteFile(vpath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	env = filepath.Join(dir, "env.json")
	if code := cmdAttest([]string{"--verdict", vpath, "--key", key, "--out", env, "--run", "r1", "--attempt", "1"}); code != 0 {
		t.Fatalf("attest exit %d", code)
	}
	return key, env
}

func vaRun(t *testing.T, key, env string, extra ...string) (int, string) {
	t.Helper()
	return attestCapture(t, func() int {
		return cmdVerifyAttestation(append([]string{"--envelope", env, "--pubkey", key + ".pub"}, extra...))
	})
}

// vaJSON decodes out as exactly one JSON object.
func vaJSON(t *testing.T, out string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(out))
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("stdout is not a JSON object: %v\n%s", err, out)
	}
	var extra any
	if err := dec.Decode(&extra); err == nil {
		t.Fatalf("stdout has more than one JSON value:\n%s", out)
	}
	return m
}

func TestVerifyAttestationPassedDefaults(t *testing.T) {
	key, env := attestFixture(t)
	code, out := vaRun(t, key, env)
	if code != exitPass {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
	if strings.Contains(out, "REJECTED") || !strings.Contains(out, "result:   PASSED") || !strings.Contains(out, "does not show that the tests ran") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestVerifyAttestationFailedDefaults(t *testing.T) {
	key, env := vaFailedFixture(t)
	code, out := vaRun(t, key, env)
	if code != exitFail {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	if !strings.HasPrefix(out, "REJECTED: verificationResult is FAILED, want PASSED\n") {
		t.Fatalf("want a leading REJECTED line:\n%s", out)
	}
	if !strings.Contains(out, "result:   FAILED") {
		t.Fatalf("summary lines missing:\n%s", out)
	}
}

func TestVerifyAttestationAllowFailed(t *testing.T) {
	key, env := vaFailedFixture(t)
	code, out := vaRun(t, key, env, "--allow-failed")
	if code != exitPass {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
	if strings.Contains(out, "REJECTED") || !strings.Contains(out, "result:   FAILED") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestVerifyAttestationEmptyVerifierUsage(t *testing.T) {
	key, env := attestFixture(t)
	if code, out := vaRun(t, key, env, "--verifier", ""); code != exitError {
		t.Fatalf("exit %d, want 2:\n%s", code, out)
	}
}

func TestVerifyAttestationExpectations(t *testing.T) {
	key, env := attestFixture(t)
	if code, out := vaRun(t, key, env, "--level", "GOSPLAN_GATE_committed_work"); code != exitPass {
		t.Fatalf("present level: exit %d:\n%s", code, out)
	}
	code, out := vaRun(t, key, env, "--level", "GOSPLAN_GATE_committed_work", "--level", "GOSPLAN_GATE_nope", "--verifier", "https://example.invalid/x")
	if code != exitFail || strings.Count(out, "REJECTED: ") != 2 {
		t.Fatalf("want exit 1 and two REJECTED lines, got %d:\n%s", code, out)
	}
	if code, out := vaRun(t, key, env, "--resource-uri", "gosplan:task/r1/9.z@x"); code != exitFail || !strings.Contains(out, "REJECTED: resourceUri is gosplan:task/r1/1.a@") {
		t.Fatalf("resource-uri mismatch: exit %d:\n%s", code, out)
	}
}

func TestVerifyAttestationJSONAccepted(t *testing.T) {
	key, env := attestFixture(t)
	code, out := vaRun(t, key, env, "--json")
	m := vaJSON(t, out)
	if code != exitPass || m["ok"] != true || m["valid"] != true || m["result"] != "PASSED" {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if f, ok := m["failures"].([]any); !ok || len(f) != 0 {
		t.Fatalf("failures must be an empty array:\n%s", out)
	}
}

func TestVerifyAttestationJSONRejected(t *testing.T) {
	key, env := vaFailedFixture(t)
	code, out := vaRun(t, key, env, "--json")
	m := vaJSON(t, out)
	if code != exitFail || m["ok"] != false || m["valid"] != true || m["result"] != "FAILED" {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	f, _ := m["failures"].([]any)
	if len(f) != 1 || f[0] != "verificationResult is FAILED, want PASSED" {
		t.Fatalf("failures:\n%s", out)
	}
	code, out = vaRun(t, key, env, "--json", "--allow-failed")
	if m := vaJSON(t, out); code != exitPass || m["ok"] != true || m["result"] != "FAILED" {
		t.Fatalf("--allow-failed --json: exit %d:\n%s", code, out)
	}
}

func TestVerifyAttestationJSONInvalid(t *testing.T) {
	_, env := attestFixture(t)
	other, _ := vaFailedFixture(t)
	code, out := vaRun(t, other, env, "--json")
	m := vaJSON(t, out)
	if code != exitFail || m["ok"] != false || m["valid"] != false {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if f, _ := m["failures"].([]any); len(f) != 1 {
		t.Fatalf("want one failure:\n%s", out)
	}
}
