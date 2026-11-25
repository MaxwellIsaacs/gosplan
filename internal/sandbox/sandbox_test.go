package sandbox

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// goldenSystem is a fixed system view (no host detection).
var goldenSystem = []Mount{
	{Src: "/nix/store", Dst: "/nix/store"},
	{Src: "usr/bin", Dst: "/bin", Symlink: true},
	{Src: "/etc/passwd", Dst: "/etc/passwd"},
}

func goldenWorker() Profile {
	return Profile{
		Bwrap:   "/x/bwrap",
		System:  goldenSystem,
		Mounts:  []Mount{{Src: "/p/.git/objects", Dst: "/p/.git/objects"}, {Src: "/data", Dst: "/data", RW: true}},
		Workdir: "/s/ws/r/1.a",
		Home:    "/s/runs/r/home/1.a/1",
		Net:     NetHost,
		UID:     1000,
		GID:     100,
		Shim:    "/x/gosplan",
	}
}

const (
	gHead   = "/x/bwrap --unshare-user --unshare-pid --unshare-ipc --unshare-uts --unshare-cgroup --die-with-parent --new-session"
	gIDs    = " --uid 1000 --gid 100 --tmpfs /"
	gSystem = " --ro-bind /nix/store /nix/store --symlink usr/bin /bin --ro-bind /etc/passwd /etc/passwd --proc /proc --dev /dev --tmpfs /tmp"
	gInner  = " --ro-bind /x/gosplan /x/gosplan --chdir /s/ws/r/1.a -- /x/gosplan sandbox-exec -- /bin/claude -p hi"
	gUnset  = " --unsetenv XDG_RUNTIME_DIR --unsetenv DBUS_SESSION_BUS_ADDRESS --unsetenv INVOCATION_ID"
)

func TestArgvGolden(t *testing.T) {
	inner := []string{"/bin/claude", "-p", "hi"}
	workerMounts := " --bind /s/runs/r/home/1.a/1 /home/worker --ro-bind /p/.git/objects /p/.git/objects --bind /data /data --bind /s/ws/r/1.a /s/ws/r/1.a"
	cases := []struct {
		name string
		p    func() Profile
		want string
	}{
		{"worker-host", goldenWorker, gHead + gIDs + gSystem + workerMounts + gInner},
		{"worker-none", func() Profile { p := goldenWorker(); p.Net = NetNone; return p },
			gHead + " --unshare-net" + gIDs + gSystem + workerMounts + gInner},
		{"extract", func() Profile {
			p := goldenWorker()
			p.Net = NetNone
			p.WorkdirRO = true
			p.Home = "/s/runs/r/extract-home"
			p.Mounts = []Mount{{Src: "/p/.git/objects", Dst: "/p/.git/objects"}, {Src: "/s/runs/r/extract/1.a/1", Dst: "/s/runs/r/extract/1.a/1", RW: true}}
			return p
		}, gHead + " --unshare-net" + gIDs + gSystem +
			" --bind /s/runs/r/extract-home /home/worker --ro-bind /p/.git/objects /p/.git/objects --bind /s/runs/r/extract/1.a/1 /s/runs/r/extract/1.a/1 --ro-bind /s/ws/r/1.a /s/ws/r/1.a" + gInner},
		{"verify", func() Profile {
			p := goldenWorker()
			p.Home = "/t/vhome"
			p.HomeDst = "/t/vhome"
			p.Mounts = nil
			p.ROBinds = []string{"/s/ws/r/1.a/go.mod", "/s/ws/r/1.a/conformance"}
			return p
		}, gHead + gIDs + gSystem +
			" --bind /t/vhome /t/vhome --bind /s/ws/r/1.a /s/ws/r/1.a --ro-bind /s/ws/r/1.a/go.mod /s/ws/r/1.a/go.mod --ro-bind /s/ws/r/1.a/conformance /s/ws/r/1.a/conformance" + gInner},
		{"scope-one-limit", func() Profile {
			p := goldenWorker()
			p.Scope = &Scope{SystemdRun: "/x/systemd-run", Unit: "gosplan-r-1.a-1", TasksMax: "64"}
			return p
		}, "/x/systemd-run --user --scope --collect --quiet --unit gosplan-r-1.a-1 -p TasksMax=64 -- " +
			gHead + gIDs + gSystem + workerMounts + strings.Replace(gInner, " --chdir", gUnset+" --chdir", 1)},
		{"scope-both-limits", func() Profile {
			p := goldenWorker()
			p.Scope = &Scope{SystemdRun: "/x/systemd-run", Unit: "gosplan-r-1.a-1-v", MemoryMax: "3G", TasksMax: "64"}
			return p
		}, "/x/systemd-run --user --scope --collect --quiet --unit gosplan-r-1.a-1-v -p MemoryMax=3G -p TasksMax=64 -- " +
			gHead + gIDs + gSystem + workerMounts + strings.Replace(gInner, " --chdir", gUnset+" --chdir", 1)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Argv(c.p(), inner)
			if err != nil {
				t.Fatal(err)
			}
			if j := strings.Join(got, " "); j != c.want {
				t.Fatalf("Argv =\n%s\nwant\n%s", j, c.want)
			}
			for _, a := range got {
				if a == "--setenv" || a == "--clearenv" {
					t.Fatalf("Argv emits %s: %q", a, got)
				}
			}
			if bw, err := (Bwrap{}).Argv(c.p(), inner); err != nil || !slices.Equal(bw, got) {
				t.Fatalf("Bwrap{}.Argv differs from Argv: %q, %v", bw, err)
			}
		})
	}
}

func TestArgvValidation(t *testing.T) {
	inner := []string{"/bin/true"}
	cases := []struct {
		name  string
		mod   func(*Profile)
		inner []string
	}{
		{"empty bwrap", func(p *Profile) { p.Bwrap = "" }, inner},
		{"empty shim", func(p *Profile) { p.Shim = "" }, inner},
		{"relative shim", func(p *Profile) { p.Shim = "gosplan" }, inner},
		{"ro bind outside workdir", func(p *Profile) { p.ROBinds = []string{"/s/ws/r/1.b/go.mod"} }, inner},
		{"ro bind workdir prefix sibling", func(p *Profile) { p.ROBinds = []string{"/s/ws/r/1.ab"} }, inner},
		{"relative ro bind", func(p *Profile) { p.ROBinds = []string{"go.mod"} }, inner},
		{"relative inner", func(p *Profile) {}, []string{"true"}},
		{"empty inner", func(p *Profile) {}, nil},
		{"relative mount dst", func(p *Profile) { p.Mounts = []Mount{{Src: "/a", Dst: "a"}} }, inner},
		{"relative mount src", func(p *Profile) { p.Mounts = []Mount{{Src: "a", Dst: "/a"}} }, inner},
		{"relative system dst", func(p *Profile) { p.System = []Mount{{Src: "usr/bin", Dst: "bin", Symlink: true}} }, inner},
		{"bad net", func(p *Profile) { p.Net = "" }, inner},
		{"other net", func(p *Profile) { p.Net = "slirp" }, inner},
		{"empty workdir", func(p *Profile) { p.Workdir = "" }, inner},
		{"relative workdir", func(p *Profile) { p.Workdir = "ws" }, inner},
		{"empty home", func(p *Profile) { p.Home = "" }, inner},
		{"relative home", func(p *Profile) { p.Home = "home" }, inner},
		{"negative uid", func(p *Profile) { p.UID = -1 }, inner},
		{"negative gid", func(p *Profile) { p.GID = -1 }, inner},
		{"scope without systemd-run", func(p *Profile) { p.Scope = &Scope{Unit: "u"} }, inner},
		{"scope without unit", func(p *Profile) { p.Scope = &Scope{SystemdRun: "/x/systemd-run"} }, inner},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := goldenWorker()
			c.mod(&p)
			if got, err := Argv(p, c.inner); err == nil {
				t.Fatalf("Argv accepted the profile: %q", got)
			}
		})
	}
}

func TestSystemMounts(t *testing.T) {
	dir := t.TempDir()
	mkdir := filepath.Join(dir, "usr")
	file := filepath.Join(dir, "passwd")
	link := filepath.Join(dir, "bin")
	missing := filepath.Join(dir, "lib64")
	if err := os.Mkdir(mkdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("root:x:0:0::/:/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("usr/bin", link); err != nil {
		t.Fatal(err)
	}
	oldRoots, oldEtc := SystemRoots, SystemEtc
	t.Cleanup(func() { SystemRoots, SystemEtc = oldRoots, oldEtc })
	SystemRoots = []string{mkdir, link, missing}
	SystemEtc = []string{file}

	got := SystemMounts()
	want := []Mount{
		{Src: mkdir, Dst: mkdir},
		{Src: "usr/bin", Dst: link, Symlink: true},
		{Src: file, Dst: file},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("SystemMounts = %+v, want %+v", got, want)
	}
}

func TestSystemMountsCandidates(t *testing.T) {
	for _, p := range append(slices.Clone(SystemRoots), SystemEtc...) {
		if p == "/nix" || p == "/nix/var" || p == "/run" || strings.HasPrefix(p, "/run/user") {
			t.Fatalf("candidate %s must never be in the view", p)
		}
	}
	if !slices.Contains(SystemEtc, "/etc/static") {
		t.Fatal("/etc/static is not a candidate")
	}
}

func TestInside(t *testing.T) {
	view := []Mount{
		{Src: "/nix/store", Dst: "/nix/store"},
		{Src: "usr/bin", Dst: "/bin", Symlink: true},
		{Src: "/nix/store/abc-etc/etc", Dst: "/etc/static", Symlink: true},
		{Src: "/data", Dst: "/data", RW: true},
	}
	cases := map[string]bool{
		"/nix/store":                  true,
		"/nix/store/x-go/bin":         true,
		"/nix/store/../var":           false,
		"/nix/var/nix/daemon-socket":  false,
		"/nix/storeX":                 false,
		"/bin":                        true,
		"/usr/bin/sh":                 true,
		"/usr/lib":                    false,
		"/etc/static":                 true,
		"/data/":                      true,
		"/data/sub/dir":               true,
		"/database":                   false,
		"/home/op/.local/bin":         false,
		"nix/store/x":                 false,
		"/nix/store/abc-etc/etc/ssl":  true,
		"/nix/store/abc-etc/etc/../x": true, // cleaned: /nix/store/abc-etc/x, under /nix/store
	}
	for path, want := range cases {
		if got := Inside(path, view); got != want {
			t.Errorf("Inside(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestViewPath(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inView := filepath.Join(dir, "view", "bin")
	outside := filepath.Join(dir, "outside", "bin")
	for _, d := range []string{inView, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linkIn := filepath.Join(dir, "profile-in")
	linkOut := filepath.Join(dir, "profile-out")
	if err := os.Symlink(inView, linkIn); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, linkOut); err != nil {
		t.Fatal(err)
	}
	view := []Mount{{Src: filepath.Join(dir, "view"), Dst: filepath.Join(dir, "view")}}
	pathEnv := strings.Join([]string{linkIn, linkOut, "relative/bin", filepath.Join(dir, "missing"), inView, "", linkIn}, string(os.PathListSeparator))
	if got := ViewPath(pathEnv, view); got != inView {
		t.Fatalf("ViewPath = %q, want %q", got, inView)
	}
	if got := ViewPath("", view); got != "" {
		t.Fatalf("ViewPath(\"\") = %q", got)
	}
}

// TestArgvRunsUnderBwrap runs a real Argv under bubblewrap: the inner
// command sees its workdir and only the environment it was given.
func TestArgvRunsUnderBwrap(t *testing.T) {
	p := testProfile(t)
	sh, err := filepath.EvalSymlinks(needTool(t, "sh"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Workdir, "marker"), []byte("here"), 0o644); err != nil {
		t.Fatal(err)
	}
	argv, err := Argv(p, []string{sh, "-c", `read -r m < marker; echo "$m $PWD $HOME $SECRET_NOT_PASSED"; test -e /home/worker && echo home-ok; test -e "` + p.Home + `" || echo hostpath-hidden`})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = []string{"HOME=/home/worker"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("bwrap: %v\nargv %q\nstderr %s", err, argv, stderr.String())
	}
	want := "here " + p.Workdir + " /home/worker \nhome-ok\nhostpath-hidden\n"
	if string(out) != want {
		t.Fatalf("inside output = %q, want %q", out, want)
	}
}
