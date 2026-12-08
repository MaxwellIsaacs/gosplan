package sandbox

// Real-bwrap test of a symlinked SystemEtc candidate whose target is
// outside the view (OPERATION_TOUCHSTONE task 1.c, TC-SANDBOX-ETC).

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestEtcSymlinkOutsideViewBound(t *testing.T) {
	p := testProfile(t) // skips without bwrap
	dir := etcTempDir(t)
	target := filepath.Join(dir, "run", "resolve", "stub-resolv.conf")
	const content = "nameserver 192.0.2.53\n"
	mustWrite(t, target, content)
	link := filepath.Join(dir, "etc", "resolv.conf")
	mustSymlink(t, target, link)

	etcFixture(t, SystemRoots, append(slices.Clone(SystemEtc), link))
	sys := SystemMounts()
	i := slices.Index(sys, Mount{Src: target, Dst: link})
	if i < 0 {
		t.Fatalf("SystemMounts does not bind %s at %s: %+v", target, link, sys)
	}
	// The temp dir (and, under the verifier, the whole checkout) is under
	// /tmp, which the view covers with a fresh tmpfs after the system
	// mounts. Bind the computed mount at a fixed path outside /tmp so the
	// check does not depend on where the test runs; Src, the read-only
	// flag and the bind kind are exactly what SystemMounts returned.
	inView := "/etc/gosplan-etc-test-resolv.conf"
	sys[i].Dst = inView
	p.System = sys
	link = inView

	out := probeMust(t, p, "cat "+link)
	if out != content {
		t.Fatalf("inside, cat %s = %q, want %q", link, out, content)
	}
	if out, err := probeSh(t, p, "echo tampered >> "+link+" && echo WROTE"); err == nil || strings.Contains(out, "WROTE") {
		t.Fatalf("inside, a write to %s succeeded: %q", link, out)
	}
	if out, err := probeSh(t, p, "ls "+filepath.Dir(target)+"/.. 2>&1; test -e "+filepath.Dir(target)); err == nil {
		t.Fatalf("the target's parent %s is visible inside: %q", filepath.Dir(target), out)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != content {
		t.Fatalf("host target changed: %q", got)
	}
}
