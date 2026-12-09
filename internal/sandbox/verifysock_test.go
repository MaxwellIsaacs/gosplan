package sandbox

import (
	"slices"
	"strings"
	"testing"
)

// vsArgvProfile is a valid profile for Argv (nothing is run).
func vsArgvProfile() Profile {
	return Profile{
		Bwrap: "/usr/bin/bwrap", System: []Mount{{Src: "/usr", Dst: "/usr"}},
		Workdir: "/srv/work", Home: "/srv/home", Net: NetHost,
		Shim: "/opt/gosplan/bin/gosplan", RootRO: true,
	}
}

// vsUnset returns the names argv passes to --unsetenv.
func vsUnset(argv []string) []string {
	var out []string
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "--unsetenv" {
			out = append(out, argv[i+1])
		}
	}
	return out
}

// TestArgvPassEnv: a PassEnv name wins over the scope's --unsetenv list,
// Argv never emits --setenv, PassEnv changes nothing without a scope, and a
// socket mount under /tmp gets its 0555 parents.
func TestArgvPassEnv(t *testing.T) {
	inner := []string{"/bin/true"}

	scoped := vsArgvProfile()
	scoped.Scope = &Scope{SystemdRun: "/usr/bin/systemd-run", Unit: "gosplan-R-1.a-1-verify", MemoryMax: "1G"}
	before, err := Argv(scoped, inner)
	if err != nil {
		t.Fatal(err)
	}
	if got := vsUnset(before); !slices.Equal(got, scopeUnsetenv) {
		t.Fatalf("control: with a scope and no PassEnv the argv unsets %v, want %v", got, scopeUnsetenv)
	}
	scoped.PassEnv = []string{"DBUS_SESSION_BUS_ADDRESS"}
	argv, err := Argv(scoped, inner)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := vsUnset(argv), []string{"XDG_RUNTIME_DIR", "INVOCATION_ID"}; !slices.Equal(got, want) {
		t.Fatalf("with PassEnv DBUS_SESSION_BUS_ADDRESS the argv unsets %v, want %v", got, want)
	}
	for _, a := range argv {
		if a == "--setenv" || a == "--clearenv" || strings.Contains(a, "DBUS_SESSION_BUS_ADDRESS=") {
			t.Fatalf("argv carries an environment setting %q: %q", a, argv)
		}
	}

	plain := vsArgvProfile()
	a1, err := Argv(plain, inner)
	if err != nil {
		t.Fatal(err)
	}
	plain.PassEnv = []string{"DBUS_SESSION_BUS_ADDRESS", "NS_VAR"}
	a2, err := Argv(plain, inner)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a1, a2) {
		t.Fatalf("without a scope PassEnv changed the argv:\n%q\n%q", a1, a2)
	}

	sock := vsArgvProfile()
	sock.Mounts = []Mount{{Src: "/tmp/vs/run/bus", Dst: "/tmp/vs/run/bus", RW: true}}
	argv, err = Argv(sock, inner)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(argv, " ")
	for _, want := range []string{
		"--perms 0555 --dir /tmp/vs --perms 0555 --dir /tmp/vs/run",
		"--bind /tmp/vs/run/bus /tmp/vs/run/bus",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("argv lacks %q:\n%s", want, s)
		}
	}
	if strings.Index(s, "--dir /tmp/vs/run") > strings.Index(s, "--bind /tmp/vs/run/bus") {
		t.Fatalf("the 0555 parents come after the socket bind:\n%s", s)
	}
}

// TestApplyPassEnv: a set variable once, replacing an entry of its name;
// unset or empty adds nothing.
func TestApplyPassEnv(t *testing.T) {
	get := func(n string) string {
		return map[string]string{"A": "1", "B": "new", "E": ""}[n]
	}
	env := []string{"PATH=/bin", "B=old", "B=older"}
	got := ApplyPassEnv(env, []string{"A", "B", "E", "U"}, get)
	if want := []string{"PATH=/bin", "A=1", "B=new"}; !slices.Equal(got, want) {
		t.Fatalf("ApplyPassEnv = %q, want %q", got, want)
	}
	if want := []string{"PATH=/bin", "B=old", "B=older"}; !slices.Equal(env, want) {
		t.Fatalf("ApplyPassEnv changed its input: %q", env)
	}
	if got := ApplyPassEnv(env, nil, get); !slices.Equal(got, env) {
		t.Fatalf("no names: %q", got)
	}
}
