package resources

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMemAvailable(t *testing.T) {
	dir := t.TempDir()
	w := func(name, s string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if n, err := MemAvailable(w("ok", "MemTotal:  8000 kB\nMemFree: 1 kB\nMemAvailable:   4096 kB\nBuffers: 3 kB\n")); err != nil || n != 4096*1024 {
		t.Fatalf("normal file: %d, %v; want %d bytes", n, err, 4096*1024)
	}
	if _, err := MemAvailable(w("noline", "MemTotal: 8000 kB\nMemFree: 1 kB\n")); err == nil {
		t.Fatal("a file without a MemAvailable line must be an error")
	}
	if _, err := MemAvailable(w("junk", "MemAvailable: lots kB\n")); err == nil {
		t.Fatal("a non-numeric value must be an error")
	}
	if _, err := MemAvailable(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("an unreadable path must be an error")
	}
}

func TestCmdSHA256KnownText(t *testing.T) {
	// echo -n "sh check.sh" | sha256sum
	if got := CmdSHA256(""); got != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatalf("CmdSHA256 of the empty text = %s", got)
	}
}

func TestNeedForMatchesGateAndHash(t *testing.T) {
	a, b := GateKey{"cmd:test", CmdSHA256("go test")}, GateKey{"cmd:test", CmdSHA256("go test -race")}
	recs := []Peak{
		{Gate: a.Gate, CmdSHA256: a.CmdSHA256, PeakBytes: 10},
		{Gate: a.Gate, CmdSHA256: a.CmdSHA256, PeakBytes: 30},
		{Gate: a.Gate, CmdSHA256: b.CmdSHA256, PeakBytes: 999},
		{Gate: "cmd:lint", CmdSHA256: a.CmdSHA256, PeakBytes: 777},
	}
	if n, ok := NeedFor(recs, a, 0.9); !ok || n != 30 {
		t.Fatalf("need = %d,%v; want 30 (another hash or gate is not used)", n, ok)
	}
	if _, ok := NeedFor(recs, GateKey{"cmd:build", a.CmdSHA256}, 0.9); ok {
		t.Fatal("a gate with no record has no need")
	}
}
