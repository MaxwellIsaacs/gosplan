package sandbox

// Tests of SystemMounts's handling of symlinked SystemEtc candidates whose
// target is outside the view (OPERATION_TOUCHSTONE task 1.c, TC-SANDBOX-ETC).

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// etcFixture replaces SystemRoots and SystemEtc for the test and restores
// them in t.Cleanup.
func etcFixture(t *testing.T, roots, etc []string) {
	t.Helper()
	oldRoots, oldEtc := SystemRoots, SystemEtc
	t.Cleanup(func() { SystemRoots, SystemEtc = oldRoots, oldEtc })
	SystemRoots, SystemEtc = roots, etc
}

func etcTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// listenUnix creates a unix socket at path, closed at cleanup. Socket paths
// are limited to ~108 bytes, so callers keep path short.
func listenUnix(t *testing.T, path string) {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Skipf("cannot create a unix socket at %s: %v", path, err)
	}
	t.Cleanup(func() { l.Close() })
}

func TestEtcSymlinkMounts(t *testing.T) {
	dir := etcTempDir(t)
	usr := filepath.Join(dir, "usr")
	if err := os.MkdirAll(filepath.Join(usr, "share"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(usr, "share", "zone"), "TZif\n")
	run := filepath.Join(dir, "run")
	mustWrite(t, filepath.Join(run, "resolve", "stub-resolv.conf"), "nameserver 192.0.2.53\n")
	mustWrite(t, filepath.Join(run, "certs", "ca.pem"), "pem\n")
	if err := os.MkdirAll(filepath.Join(run, "sockdir", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A short socket dir: unix socket paths are length-limited.
	sockRoot, err := os.MkdirTemp("", "e")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockRoot) })
	sockRoot, err = filepath.EvalSymlinks(sockRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sockRoot, "d", "s"), 0o755); err != nil {
		t.Fatal(err)
	}
	listenUnix(t, filepath.Join(sockRoot, "d", "s", "v"))
	listenUnix(t, filepath.Join(sockRoot, "k"))

	etc := filepath.Join(dir, "etc")
	resolv := filepath.Join(etc, "resolv.conf")
	localtime := filepath.Join(etc, "localtime")
	pki := filepath.Join(etc, "pki")
	dangling := filepath.Join(etc, "hosts")
	certs := filepath.Join(etc, "ssl")
	sockDirLink := filepath.Join(etc, "nix")
	sockLink := filepath.Join(etc, "nsswitch.conf")
	plain := filepath.Join(etc, "passwd")
	chain := filepath.Join(etc, "group")
	mustSymlink(t, filepath.Join(run, "resolve", "stub-resolv.conf"), resolv)
	mustSymlink(t, "../usr/share/zone", localtime)
	mustSymlink(t, usr, pki)
	mustSymlink(t, filepath.Join(dir, "nowhere"), dangling)
	mustSymlink(t, filepath.Join(run, "certs"), certs)
	mustSymlink(t, filepath.Join(sockRoot, "d"), sockDirLink)
	mustSymlink(t, filepath.Join(sockRoot, "k"), sockLink)
	mustWrite(t, plain, "root:x:0:0::/:/bin/sh\n")
	// A link to another SystemEtc link: its resolved target is Inside that
	// link's mount (whose target is the same file), so it stays a symlink
	// and inside reaches the bind that replaces the other link.
	mustSymlink(t, "resolv.conf", chain)

	etcFixture(t, []string{usr}, []string{resolv, dangling, plain, chain, localtime, certs, pki, sockDirLink, sockLink})
	got := SystemMounts()
	want := []Mount{
		{Src: usr, Dst: usr},
		{Src: filepath.Join(run, "resolve", "stub-resolv.conf"), Dst: resolv},
		{Src: filepath.Join(dir, "nowhere"), Dst: dangling, Symlink: true},
		{Src: plain, Dst: plain},
		{Src: "resolv.conf", Dst: chain, Symlink: true},
		{Src: "../usr/share/zone", Dst: localtime, Symlink: true},
		{Src: filepath.Join(run, "certs"), Dst: certs},
		{Src: usr, Dst: pki, Symlink: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("SystemMounts =\n%+v\nwant\n%+v", got, want)
	}
}

// A link resolving into another SystemEtc entry's view (NixOS
// /etc/passwd -> /etc/static/passwd, /etc/static -> /nix/store/...) stays
// a symlink.
func TestEtcSymlinkIntoOtherEtc(t *testing.T) {
	dir := etcTempDir(t)
	store := filepath.Join(dir, "store", "abc-etc", "etc")
	mustWrite(t, filepath.Join(store, "passwd"), "root:x:0:0::/:/bin/sh\n")
	static := filepath.Join(dir, "etc", "static")
	passwd := filepath.Join(dir, "etc", "passwd")
	mustSymlink(t, store, static)
	mustSymlink(t, "static/passwd", passwd)
	etcFixture(t, []string{filepath.Join(dir, "store")}, []string{passwd, static})
	got := SystemMounts()
	want := []Mount{
		{Src: filepath.Join(dir, "store"), Dst: filepath.Join(dir, "store")},
		{Src: "static/passwd", Dst: passwd, Symlink: true},
		{Src: store, Dst: static, Symlink: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("SystemMounts =\n%+v\nwant\n%+v", got, want)
	}
}

// SystemRoots symlinks are never resolved or bound, even when the target
// is outside every other mount.
func TestEtcRulesSkipRoots(t *testing.T) {
	dir := etcTempDir(t)
	out := filepath.Join(dir, "elsewhere")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "opt")
	mustSymlink(t, out, link)
	etcFixture(t, []string{link}, nil)
	got := SystemMounts()
	want := []Mount{{Src: out, Dst: link, Symlink: true}}
	if !slices.Equal(got, want) {
		t.Fatalf("SystemMounts = %+v, want %+v", got, want)
	}
}

// A directory target with an unreadable subdirectory is unknown: dropped.
func TestEtcSymlinkUnreadableDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}
	dir := etcTempDir(t)
	target := filepath.Join(dir, "run", "x")
	locked := filepath.Join(target, "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	link := filepath.Join(dir, "etc", "ssl")
	mustSymlink(t, target, link)
	etcFixture(t, nil, []string{link})
	if got := SystemMounts(); len(got) != 0 {
		t.Fatalf("SystemMounts = %+v, want none", got)
	}
}
