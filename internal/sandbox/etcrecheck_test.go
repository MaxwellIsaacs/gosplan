package sandbox

// Tests of the per-launch /etc directory re-walk (OPERATION_STAMINA task
// 0.b, NS-ETC-SOCKET): SystemMountsMarked marks resolved SystemEtc
// directory targets, and Argv walks the marked ones again at each launch.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSystemMountsMarked(t *testing.T) {
	dir := etcTempDir(t)
	usr := filepath.Join(dir, "usr")
	mustWrite(t, filepath.Join(usr, "share", "zone"), "TZif\n")
	run := filepath.Join(dir, "run")
	mustWrite(t, filepath.Join(run, "resolve", "stub-resolv.conf"), "nameserver 192.0.2.53\n")
	mustWrite(t, filepath.Join(run, "certs", "ca.pem"), "pem\n")
	elsewhere := filepath.Join(dir, "elsewhere")
	if err := os.Mkdir(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	optLink := filepath.Join(dir, "opt")
	mustSymlink(t, elsewhere, optLink)

	etc := filepath.Join(dir, "etc")
	resolv := filepath.Join(etc, "resolv.conf")
	localtime := filepath.Join(etc, "localtime")
	certs := filepath.Join(etc, "ssl")
	plain := filepath.Join(etc, "passwd")
	plainDir := filepath.Join(etc, "nix")
	mustSymlink(t, filepath.Join(run, "resolve", "stub-resolv.conf"), resolv)
	mustSymlink(t, "../usr/share/zone", localtime)
	mustSymlink(t, filepath.Join(run, "certs"), certs)
	mustWrite(t, plain, "root:x:0:0::/:/bin/sh\n")
	mustWrite(t, filepath.Join(plainDir, "nix.conf"), "\n")

	etcFixture(t, []string{usr, optLink}, []string{resolv, plain, plainDir, localtime, certs})
	marked := SystemMountsMarked()
	want := []Mount{
		{Src: usr, Dst: usr},
		{Src: elsewhere, Dst: optLink, Symlink: true},
		{Src: filepath.Join(run, "resolve", "stub-resolv.conf"), Dst: resolv},
		{Src: plain, Dst: plain},
		{Src: plainDir, Dst: plainDir},
		{Src: "../usr/share/zone", Dst: localtime, Symlink: true},
		{Src: filepath.Join(run, "certs"), Dst: certs, Recheck: true},
	}
	if !slices.Equal(marked, want) {
		t.Fatalf("SystemMountsMarked =\n%+v\nwant (Recheck only on the resolved directory target %s)\n%+v", marked, certs, want)
	}
	plainList := SystemMounts()
	for i := range want {
		want[i].Recheck = false
	}
	if !slices.Equal(plainList, want) {
		t.Fatalf("SystemMounts =\n%+v\nwant the marked list with every Recheck false\n%+v", plainList, want)
	}
}

// recheckProfile is a worker profile whose System holds one marked
// directory mount of src at /etc/ssl, between two unmarked mounts.
func recheckProfile(src string, recheck bool) Profile {
	p := goldenWorker()
	p.System = []Mount{
		{Src: "/nix/store", Dst: "/nix/store"},
		{Src: src, Dst: "/etc/ssl", Recheck: recheck},
		{Src: "/etc/passwd", Dst: "/etc/passwd"},
	}
	return p
}

func argvString(t *testing.T, p Profile) string {
	t.Helper()
	argv, err := Argv(p, []string{"/bin/claude", "-p", "hi"})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(argv, " ")
}

// shortDir is a directory with a short path (unix socket paths are
// length-limited), removed at cleanup.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	d, err = filepath.EvalSymlinks(d)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestArgvRecheckSocket(t *testing.T) {
	d := shortDir(t)
	mustWrite(t, filepath.Join(d, "c", "ca.pem"), "pem\n")
	if err := os.MkdirAll(filepath.Join(d, "c", "s"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(d, "c")
	p := recheckProfile(src, true)
	orig := slices.Clone(p.System)
	bind := " --ro-bind " + src + " /etc/ssl "
	if got := argvString(t, p); !strings.Contains(got, bind) {
		t.Fatalf("a marked socket-free directory: argv lacks %q: %s", bind, got)
	}
	listenUnix(t, filepath.Join(src, "s", "k"))
	got := argvString(t, p)
	if strings.Contains(got, "/etc/ssl") {
		t.Fatalf("a marked directory with a socket in a subdirectory is still bound at /etc/ssl: %s", got)
	}
	// The other system mounts are unaffected.
	for _, want := range []string{" --ro-bind /nix/store /nix/store ", " --ro-bind /etc/passwd /etc/passwd "} {
		if !strings.Contains(got, want) {
			t.Fatalf("argv lost %q: %s", want, got)
		}
	}
	if !slices.Equal(p.System, orig) {
		t.Fatalf("Argv changed the caller's System: %+v, was %+v", p.System, orig)
	}
}

func TestArgvRecheckKeeps(t *testing.T) {
	d := shortDir(t)
	clean := filepath.Join(d, "a")
	mustWrite(t, filepath.Join(clean, "ca.pem"), "pem\n")
	sock := filepath.Join(d, "b")
	if err := os.Mkdir(sock, 0o755); err != nil {
		t.Fatal(err)
	}
	listenUnix(t, filepath.Join(sock, "k"))

	// A marked directory without a socket stays.
	if got := argvString(t, recheckProfile(clean, true)); !strings.Contains(got, " --ro-bind "+clean+" /etc/ssl ") {
		t.Fatalf("a marked directory without a socket was left out: %s", got)
	}
	// An unmarked directory is never walked: it stays even with a socket.
	if got := argvString(t, recheckProfile(sock, false)); !strings.Contains(got, " --ro-bind "+sock+" /etc/ssl ") {
		t.Fatalf("an unmarked directory mount was walked and left out: %s", got)
	}
	// The same directory, marked, is left out.
	if got := argvString(t, recheckProfile(sock, true)); strings.Contains(got, "/etc/ssl") {
		t.Fatalf("a marked directory holding a socket is bound: %s", got)
	}
	// A marked directory that is gone is left out.
	gone := filepath.Join(d, "gone")
	if err := os.Mkdir(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	p := recheckProfile(gone, true)
	if got := argvString(t, p); !strings.Contains(got, " --ro-bind "+gone+" /etc/ssl ") {
		t.Fatalf("a marked directory was left out before it was removed: %s", got)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if got := argvString(t, p); strings.Contains(got, "/etc/ssl") {
		t.Fatalf("a removed marked directory is still bound: %s", got)
	}
	// A marked directory replaced by a symlink (to a directory holding a
	// socket the walk would not enter) is left out.
	swapped := filepath.Join(d, "w")
	if err := os.Mkdir(swapped, 0o755); err != nil {
		t.Fatal(err)
	}
	p = recheckProfile(swapped, true)
	if got := argvString(t, p); !strings.Contains(got, " --ro-bind "+swapped+" /etc/ssl ") {
		t.Fatalf("a marked directory was left out before it was swapped: %s", got)
	}
	if err := os.Remove(swapped); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, sock, swapped)
	if got := argvString(t, p); strings.Contains(got, "/etc/ssl") {
		t.Fatalf("a marked directory replaced by a symlink to %s (holding a socket) is still bound: %s", sock, got)
	}
	// A marked directory with an unreadable subdirectory is left out.
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}
	locked := filepath.Join(d, "l")
	if err := os.MkdirAll(filepath.Join(locked, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(locked, "x"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(locked, "x"), 0o755) })
	if got := argvString(t, recheckProfile(locked, true)); strings.Contains(got, "/etc/ssl") {
		t.Fatalf("a marked directory that cannot be fully walked is bound: %s", got)
	}
}

func TestMountRecheckJSON(t *testing.T) {
	b, err := json.Marshal(Mount{Src: "/run/certs", Dst: "/etc/ssl"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"Src":"/run/certs","Dst":"/etc/ssl","RW":false,"Symlink":false}`; string(b) != want {
		t.Fatalf("an unmarked Mount marshals as %s, want %s (no Recheck key)", b, want)
	}
	m := Mount{Src: "/run/certs", Dst: "/etc/ssl", Recheck: true}
	b, err = json.Marshal(Profile{System: []Mount{m}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"Recheck":true`) {
		t.Fatalf("a marked Mount marshals without \"Recheck\":true: %s", b)
	}
	var back Profile
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.System) != 1 || back.System[0] != m {
		t.Fatalf("round trip: got %+v, want [%+v]", back.System, m)
	}
}
