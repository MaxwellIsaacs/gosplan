package sandbox

import (
	"slices"
	"testing"
)

// rwCase builds the profile of a read-only workdir holding a writable
// directory, read-write binds and read-only binds.
func rwCase(rw []string) Profile {
	p := goldenWorker()
	p.WorkdirRO = true
	p.RWBinds = rw
	p.ROBinds = []string{"/s/ws/r/1.a/go.mod"}
	return p
}

// indexArgv returns the position of flag followed by its two operands, or -1.
func indexArgv(argv []string, flag string) int {
	for i := 0; i+2 < len(argv); i++ {
		if argv[i] == flag {
			return i
		}
	}
	return -1
}

// TestArgvRWBinds: each RWBinds entry is `--bind d d`, directly after the
// workdir's --ro-bind and before the ROBinds; an empty list is the argv the
// profile built before the field existed; a relative entry and one outside
// the workdir are refused.
func TestArgvRWBinds(t *testing.T) {
	inner := []string{"/bin/claude", "-p", "hi"}
	p := rwCase([]string{"/s/ws/r/1.a/.git", "/s/ws/r/1.a/src"})
	argv, err := Argv(p, inner)
	if err != nil {
		t.Fatal(err)
	}
	// The workdir is bound read-only ...
	wd := -1
	for i := 0; i+2 < len(argv); i++ {
		if argv[i] == "--ro-bind" && argv[i+1] == p.Workdir && argv[i+2] == p.Workdir {
			wd = i
		}
	}
	if wd < 0 || argv[wd+3] != "--bind" {
		t.Fatalf("no --ro-bind of the workdir followed by the binds: %q", argv)
	}
	// ... and each RWBinds entry is `--bind d d` at its own path, directly
	// after it, before the ROBinds.
	want := []string{"--bind", "/s/ws/r/1.a/.git", "/s/ws/r/1.a/.git", "--bind", "/s/ws/r/1.a/src", "/s/ws/r/1.a/src"}
	ro := []string{"--ro-bind", "/s/ws/r/1.a/go.mod", "/s/ws/r/1.a/go.mod"}
	if !slices.Equal(argv[wd+3:wd+3+len(want)+len(ro)], append(want, ro...)) {
		t.Fatalf("after the workdir's bind, want %q then the ROBinds %q; argv %q", want, ro, argv)
	}

	// An empty list (nil or []) is today's argv.
	today, err := Argv(rwCase(nil), inner)
	if err != nil {
		t.Fatal(err)
	}
	if empty, err := Argv(rwCase([]string{}), inner); err != nil || !slices.Equal(empty, today) {
		t.Fatalf("an empty RWBinds changed the argv: %q vs %q (%v)", empty, today, err)
	}
	plain, err := Argv(goldenWorker(), inner)
	if err != nil {
		t.Fatal(err)
	}
	if g := goldenWorker(); g.RWBinds == nil {
		if withNil, err := Argv(g, inner); err != nil || !slices.Equal(withNil, plain) {
			t.Fatalf("the golden worker argv changed: %q vs %q (%v)", withNil, plain, err)
		}
	}
	// It still builds with every other option in place.
	if _, err := Argv(func() Profile {
		q := rwCase([]string{"/s/ws/r/1.a"})
		q.RootRO, q.Scope = true, &Scope{SystemdRun: "/x/systemd-run", Unit: "u"}
		q.ROBinds = []string{"/s/ws/r/1.a/go.mod"}
		q.Mounts = append(q.Mounts, Mount{Src: "/r", Dst: "/r", RW: true})
		return q
	}(), inner); err != nil {
		t.Fatalf("a valid profile with every option: %v", err)
	}

	for _, c := range []struct{ path, want string }{
		{"src", "sandbox: read-write bind \"src\" is not an absolute path"},
		{"/s/ws/r/1.ab", "sandbox: read-write bind \"/s/ws/r/1.ab\" is not inside the workdir \"/s/ws/r/1.a\""},
		{"/s/ws/r", "sandbox: read-write bind \"/s/ws/r\" is not inside the workdir \"/s/ws/r/1.a\""},
	} {
		_, err := Argv(rwCase([]string{c.path}), inner)
		if err == nil || err.Error() != c.want {
			t.Errorf("RWBind %q: want %q, got %v", c.path, c.want, err)
		}
	}
}
