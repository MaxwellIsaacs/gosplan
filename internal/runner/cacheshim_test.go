package runner

// Tests of the shim binary in the verify cache partition (OPERATION_STAMINA
// task 0.b, NS-CACHE-SHIM).

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
	"github.com/MaxwellIsaacs/gosplan/internal/verify"
)

func writeBin(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func shimProfile(shim string) *sandbox.Profile {
	return &sandbox.Profile{Bwrap: "/usr/bin/bwrap", System: []sandbox.Mount{{Src: "/usr", Dst: "/usr"}},
		Net: sandbox.NetNone, Shim: shim, RootRO: true}
}

func TestVerifyCachePartitionShim(t *testing.T) {
	dir := t.TempDir()
	bin := writeBin(t, filepath.Join(dir, "verifier"), "verifier v1")
	bin2 := writeBin(t, filepath.Join(dir, "verifier2"), "verifier v2")
	shimA := writeBin(t, filepath.Join(dir, "a", "gosplan"), "orchestrator A")
	shimB := writeBin(t, filepath.Join(dir, "b", "gosplan"), "orchestrator B")
	shimA2 := writeBin(t, filepath.Join(dir, "c", "gosplan"), "orchestrator A")
	const path = "/usr/bin:/bin"
	part := func(bin, shim string) string {
		t.Helper()
		s, err := verifyCachePartitionShim(bin, shim, path, shimProfile(shim))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	ref := part(bin, shimA)
	if got := part(bin, shimA); got != ref {
		t.Errorf("the same two binaries twice gave two partitions (no cache hit): %s, %s", ref, got)
	}
	if got := part(bin, shimB); got == ref {
		t.Errorf("a shim with other content and the same verifier binary kept the partition %s", ref)
	}
	if got := part(bin, shimA2); got != ref {
		t.Errorf("the same shim content at another path changed the partition")
	}
	if got := part(bin2, shimA); got == ref {
		t.Errorf("another verifier binary with the same shim kept the partition %s", ref)
	}
	// With the sandbox off the shim is hashed too.
	off, err := verifyCachePartitionShim(bin, shimA, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	offB, err := verifyCachePartitionShim(bin, shimB, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if off == offB {
		t.Errorf("sandbox off: another shim kept the partition")
	}
	// The three-argument form is the verifier standing in for the shim.
	three, err := verifyCachePartition(bin, path, shimProfile("/opt/gosplan"))
	if err != nil {
		t.Fatal(err)
	}
	if want := part(bin, bin); three != want {
		t.Errorf("verifyCachePartition(bin, ...) = %s, want verifyCachePartitionShim(bin, bin, ...) = %s", three, want)
	}
	_, err = verifyCachePartitionShim(bin, filepath.Join(dir, "missing"), path, nil)
	if err == nil || !strings.Contains(err.Error(), "verify cache: shim binary:") {
		t.Errorf("a missing shim: err = %v, want one naming \"verify cache: shim binary:\"", err)
	}
}

func writeProfileFile(t *testing.T, path, shim string) {
	t.Helper()
	b, err := json.Marshal(shimProfile(shim))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyCachePathShim(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	bin := writeBin(t, filepath.Join(dir, "verifier"), "verifier")
	shimA := writeBin(t, filepath.Join(dir, "a", "gosplan"), "orchestrator A")
	shimB := writeBin(t, filepath.Join(dir, "b", "gosplan"), "orchestrator B")
	prof := filepath.Join(dir, "verify-profile.json")
	var stderr bytes.Buffer
	opt := Options{GosplanBin: bin, StateDir: state, VerifyCache: VerifyCacheOn, Stderr: &stderr}
	path := func(shim string) string {
		t.Helper()
		writeProfileFile(t, prof, shim)
		return verifyCachePath(opt, prof)
	}
	a := path(shimA)
	b := path(shimB)
	if a == "" || b == "" {
		t.Fatalf("verifyCachePath returned no dir (A %q, B %q): %s", a, b, stderr.String())
	}
	if !strings.HasPrefix(a, filepath.Join(state, verifyCacheDir)+"/") {
		t.Errorf("cache dir %s is not under %s", a, filepath.Join(state, verifyCacheDir))
	}
	if a == b {
		t.Errorf("profiles with shims of different content share the cache dir %s", a)
	}
	if again := path(shimA); again != a {
		t.Errorf("shim A again: %s, want %s", again, a)
	}
	if stderr.Len() != 0 {
		t.Errorf("unexpected warning: %s", stderr.String())
	}
	// A shim path that does not exist names nothing a launch can run
	// under: the running orchestrator is hashed instead.
	missing := path(filepath.Join(dir, "missing", "gosplan"))
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	writeProfileFile(t, prof, filepath.Join(dir, "missing", "gosplan"))
	want, err := verifyCachePartitionShim(bin, exe, verify.CommandPath(), shimProfile(filepath.Join(dir, "missing", "gosplan")))
	if err != nil {
		t.Fatal(err)
	}
	if missing != filepath.Join(state, verifyCacheDir, want) {
		t.Errorf("a missing profile shim: cache dir %q, want the running binary's partition %s", missing, want)
	}
	if stderr.Len() != 0 {
		t.Errorf("unexpected warning: %s", stderr.String())
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	if err := os.Chmod(shimB, 0); err != nil {
		t.Fatal(err)
	}
	if got := path(shimB); got != "" {
		t.Errorf("an unreadable shim gave the cache dir %s", got)
	}
	if want := "gosplan run: warning: verify cache off: verify cache: shim binary: "; !strings.Contains(stderr.String(), want) {
		t.Errorf("an unreadable shim: stderr %q lacks %q", stderr.String(), want)
	}
}

func TestVerifyCacheSchemaV3(t *testing.T) {
	dir := t.TempDir()
	bin := writeBin(t, filepath.Join(dir, "verifier"), "verifier")
	shim := writeBin(t, filepath.Join(dir, "gosplan"), "orchestrator")
	blob, err := verifyCacheDoc(bin, shim, "/usr/bin", shimProfile(shim))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(blob, &doc); err != nil {
		t.Fatal(err)
	}
	if string(doc["schema"]) != `"gosplan.verify-cache/v3"` {
		t.Errorf("schema = %s, want \"gosplan.verify-cache/v3\"", doc["schema"])
	}
	shimSum, err := fileSHA256(shim)
	if err != nil {
		t.Fatal(err)
	}
	if string(doc["shim_sha256"]) != `"`+shimSum+`"` {
		t.Errorf("shim_sha256 = %s, want %q", doc["shim_sha256"], shimSum)
	}
	// Canonical key order: schema, gosplan_sha256, shim_sha256, path, path_dirs, sandbox.
	s := string(blob)
	last := -1
	for _, k := range []string{`"schema"`, `"gosplan_sha256"`, `"shim_sha256"`, `"path"`, `"path_dirs"`, `"sandbox"`} {
		i := strings.Index(s, k)
		if i <= last {
			t.Fatalf("key %s out of order in %s", k, s)
		}
		last = i
	}
	// The shim's path is not in the document; its content is.
	if strings.Contains(s, shim) {
		t.Errorf("the document holds the shim path %s: %s", shim, s)
	}
}
