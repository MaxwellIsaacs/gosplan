package runner

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"forgejo.local/max/nightrunner/internal/attest"
	"forgejo.local/max/nightrunner/internal/spec"
)

func TestWorkerArgv(t *testing.T) {
	key := "/home/u/.config/nightrunner/attest/ed25519.key"
	argv := WorkerArgv("claude", "do the task", "11111111-2222-4333-8444-555555555555", "opus", 7)
	want := []string{"claude", "-p", "do the task",
		"--output-format", "stream-json", "--verbose",
		"--permission-mode", "bypassPermissions",
		"--session-id", "11111111-2222-4333-8444-555555555555",
		"--model", "opus", "--max-turns", "7"}
	if !slices.Equal(argv, want) {
		t.Fatalf("argv:\n got %q\nwant %q", argv, want)
	}
	if strings.Contains(strings.Join(argv, " "), key) || strings.Contains(strings.Join(argv, " "), "attest") {
		t.Fatalf("argv mentions the attest key: %q", argv)
	}
}

func TestWorkerEnvFilter(t *testing.T) {
	base := []string{
		"HOME=/home/u", "PATH=/bin",
		"NR_ATTEST_KEY=/k", "NR_ATTEST=x", "NR_ATTESTATION_DIR=/d",
		"NIGHTRUNNER_X=1", "NIGHTRUNNER_STATE=/s",
		"NR_TASK=stale", "NR_RUN=stale", "NR_ATTEMPT=9",
		"NR_OTHER=keep", "MY_NIGHTRUNNER_X=keep",
	}
	got := WorkerEnv(base, "r1", "2.b", 3)
	want := []string{"HOME=/home/u", "PATH=/bin", "NR_OTHER=keep", "MY_NIGHTRUNNER_X=keep",
		"NR_RUN=r1", "NR_TASK=2.b", "NR_ATTEMPT=3"}
	if !slices.Equal(got, want) {
		t.Fatalf("worker env:\n got %q\nwant %q", got, want)
	}
	if f := FilterEnv(base); slices.ContainsFunc(f, func(kv string) bool {
		return strings.HasPrefix(kv, "NR_ATTEST") || strings.HasPrefix(kv, "NIGHTRUNNER_")
	}) {
		t.Fatalf("FilterEnv kept a secret: %q", f)
	}
}

func TestRetryDelay(t *testing.T) {
	d := RetryDelay(10 * time.Second)
	want := []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, 5 * time.Minute, 5 * time.Minute}
	for i, w := range want {
		if got := d(i + 1); got != w {
			t.Fatalf("RetryDelay(10s)(%d) = %v, want %v", i+1, got, w)
		}
	}
	if got := d(0); got != 10*time.Second {
		t.Fatalf("n=0: %v", got)
	}
	if got := d(60); got != 5*time.Minute {
		t.Fatalf("n=60 must stay capped: %v", got)
	}
	if got := RetryDelay(100 * time.Millisecond)(3); got != 400*time.Millisecond {
		t.Fatalf("RetryDelay(100ms)(3) = %v, want 400ms", got)
	}
	if got := RetryDelay(10 * time.Minute)(1); got != 5*time.Minute {
		t.Fatalf("a base above the cap must be capped: %v", got)
	}
}

func TestRunLoadKeyRules(t *testing.T) {
	var errb bytes.Buffer
	missing := filepath.Join(t.TempDir(), "no-key")

	key, notes, err := loadKey(Options{Stderr: &errb})
	if err != nil || key != nil || !slices.Contains(notes, NoteUnsigned) {
		t.Fatalf("no key: want unsigned with note, got key %v notes %v err %v", key != nil, notes, err)
	}
	key, notes, err = loadKey(Options{AttestKey: missing, Stderr: &errb})
	if err != nil || key != nil || !slices.Contains(notes, NoteUnsigned) || !strings.Contains(errb.String(), "does not exist") {
		t.Fatalf("missing key: want unsigned + warning, got key %v notes %v err %v stderr %q", key != nil, notes, err, errb.String())
	}
	if _, _, err := loadKey(Options{AttestKey: missing, RequireAttest: true, Stderr: &errb}); err == nil {
		t.Fatalf("--require-attest with a missing key must fail")
	}
	if _, _, err := loadKey(Options{RequireAttest: true, Stderr: &errb}); err == nil {
		t.Fatalf("--require-attest without --attest-key must fail")
	}
	real := filepath.Join(t.TempDir(), "k")
	if err := attest.GenerateKey(real); err != nil {
		t.Fatal(err)
	}
	key, notes, err = loadKey(Options{AttestKey: real, RequireAttest: true, Stderr: &errb})
	if err != nil || key == nil || len(notes) != 0 {
		t.Fatalf("real key: want loaded, no notes; got key %v notes %v err %v", key != nil, notes, err)
	}
}

func TestRunReadyWaves(t *testing.T) {
	sp := &spec.Spec{Tasks: []spec.Task{
		{ID: "1.a", Tier: 1},
		{ID: "2.a", Tier: 2, Deps: []string{"1.a"}},
		{ID: "2.c", Tier: 2},
		{ID: "3.a", Tier: 3, Deps: []string{"2.a", "2.c"}},
	}}
	got := ReadyWaves(sp)
	want := [][]string{{"1.a", "2.c"}, {"2.a"}, {"3.a"}}
	if len(got) != len(want) {
		t.Fatalf("waves: got %v want %v", got, want)
	}
	for i := range want {
		if !slices.Equal(got[i], want[i]) {
			t.Fatalf("waves: got %v want %v", got, want)
		}
	}
}
