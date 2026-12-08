package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
)

// The partition changes when the binary, PATH, a mount, the network or the
// rules content changes, and not when only the run's unit name or rules
// file path (or the shim) changes.
func TestVerifyCachePartition(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "gosplan")
	if err := os.WriteFile(bin, []byte("binary v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	rules := filepath.Join(dir, "a", "sandbox.nft")
	rules2 := filepath.Join(dir, "b", "sandbox.nft")
	for _, p := range []string{rules, rules2} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("table inet x {}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	prof := func() *sandbox.Profile {
		return &sandbox.Profile{Bwrap: "/usr/bin/bwrap", System: []sandbox.Mount{{Src: "/usr", Dst: "/usr"}},
			Net: sandbox.NetPasta, RulesFile: rules, Shim: "/opt/gosplan", RootRO: true,
			Scope: &sandbox.Scope{SystemdRun: "/usr/bin/systemd-run", Unit: "gosplan-R1-run-0-verify", TasksMax: "40"}}
	}
	part := func(bin, path string, p *sandbox.Profile) string {
		t.Helper()
		s, err := verifyCachePartition(bin, path, p)
		if err != nil {
			t.Fatal(err)
		}
		if len(s) != 64 || strings.ToLower(s) != s {
			t.Fatalf("partition %q is not lowercase hex sha256", s)
		}
		return s
	}
	ref := part(bin, "/usr/bin:/bin", prof())

	same := map[string]*sandbox.Profile{}
	p := prof()
	p.Scope.Unit = "gosplan-R2-run-0-verify"
	same["unit name"] = p
	p = prof()
	p.RulesFile = rules2
	same["rules file path"] = p
	p = prof()
	p.Shim = "/elsewhere/gosplan"
	same["shim"] = p
	for what, p := range same {
		if got := part(bin, "/usr/bin:/bin", p); got != ref {
			t.Errorf("a different %s changed the partition", what)
		}
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	if part(link, "/usr/bin:/bin", prof()) != ref {
		t.Errorf("a symlink to the same binary changed the partition")
	}

	differ := map[string]string{}
	differ["PATH"] = part(bin, "/usr/bin", prof())
	p = prof()
	p.Mounts = []sandbox.Mount{{Src: "/opt/ro", Dst: "/opt/ro"}}
	differ["mount"] = part(bin, "/usr/bin:/bin", p)
	p = prof()
	p.Net = sandbox.NetNone
	differ["network"] = part(bin, "/usr/bin:/bin", p)
	differ["sandbox off"] = part(bin, "/usr/bin:/bin", nil)
	if err := os.WriteFile(rules, []byte("table inet y {}"), 0o600); err != nil {
		t.Fatal(err)
	}
	differ["rules content"] = part(bin, "/usr/bin:/bin", prof())
	if err := os.WriteFile(bin, []byte("binary v2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rules, []byte("table inet x {}"), 0o600); err != nil {
		t.Fatal(err)
	}
	differ["binary"] = part(bin, "/usr/bin:/bin", prof())
	seen := map[string]string{}
	for what, got := range differ {
		if got == ref {
			t.Errorf("a different %s kept the partition", what)
		}
		if o, ok := seen[got]; ok {
			t.Errorf("%s and %s gave the same partition", what, o)
		}
		seen[got] = what
	}
	if _, err := verifyCachePartition(filepath.Join(dir, "missing"), "/bin", nil); err == nil {
		t.Errorf("a missing binary gave a partition")
	}
}

// --verify-cache: auto (or "") follows the sandbox; on and off are themselves;
// anything else is refused.
func TestVerifyCacheMode(t *testing.T) {
	on := Options{Sandbox: SandboxOn, sb: &sandboxSetup{}}
	off := Options{Sandbox: SandboxOff}
	for _, tc := range []struct {
		opt  Options
		mode string
		want bool
	}{
		{on, "", true}, {on, VerifyCacheAuto, true}, {off, "", false}, {off, VerifyCacheAuto, false},
		{off, VerifyCacheOn, true}, {on, VerifyCacheOff, false},
	} {
		tc.opt.VerifyCache = tc.mode
		if got := verifyCacheOn(tc.opt); got != tc.want {
			t.Errorf("sandbox %s, --verify-cache %q: on=%v, want %v", tc.opt.Sandbox, tc.mode, got, tc.want)
		}
	}
	if _, err := (Options{VerifyCache: "maybe"}).withDefaults(); err == nil || !strings.Contains(err.Error(), "--verify-cache") {
		t.Errorf("--verify-cache maybe: err = %v", err)
	}
}
