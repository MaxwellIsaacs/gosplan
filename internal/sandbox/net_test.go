package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNetArgvShape(t *testing.T) {
	p := Profile{Pasta: "/p/pasta", Nft: "/n/it's nft", RulesFile: "/r/a b'c.nft"}
	got, err := netArgv(p, []string{"/bin/bwrap", "--x", "a b", "'; rm -rf /"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/p/pasta", "--config-net", "--no-map-gw", "-t", "none", "-u", "none", "-T", "none", "-U", "none", "--quiet", "--",
		"/bin/sh", "-c", `"$0" -f "$1" && shift && exec "$@"`, "/n/it's nft", "/r/a b'c.nft",
		"/bin/bwrap", "--x", "a b", "'; rm -rf /"}
	if !slices.Equal(got, want) {
		t.Fatalf("netArgv =\n%q\nwant\n%q", got, want)
	}
}

func TestNetArgvErrors(t *testing.T) {
	full := Profile{Pasta: "p", Nft: "n", RulesFile: "r"}
	for name, mod := range map[string]func(*Profile){
		"pasta": func(p *Profile) { p.Pasta = "" },
		"nft":   func(p *Profile) { p.Nft = "" },
		"rules": func(p *Profile) { p.RulesFile = "" },
	} {
		p := full
		mod(&p)
		if _, err := netArgv(p, []string{"b"}); err == nil {
			t.Errorf("missing %s: no error", name)
		}
	}
}

func netWriteConf(t *testing.T, s string) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(f, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestHostResolvers(t *testing.T) {
	got, err := HostResolvers(netWriteConf(t, `# comment
search example.com
nameserver 100.100.100.100
nameserver fd7a:115c:a1e0::53
nameserver fe80::1%eth0
nameserver 100.100.100.100
nameserver not-an-ip
nameserver
options edns0
`))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"100.100.100.100", "fd7a:115c:a1e0::53", "fe80::1"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestHostResolversLoopback(t *testing.T) {
	for _, a := range []string{"127.0.0.53", "::1"} {
		_, err := HostResolvers(netWriteConf(t, "nameserver 1.1.1.1\nnameserver "+a+"\n"))
		want := "host resolver " + a + " is loopback; pasta cannot reach it"
		if err == nil || err.Error() != want {
			t.Errorf("%s: err = %v, want %q", a, err, want)
		}
	}
}

func TestHostResolversMissing(t *testing.T) {
	if _, err := HostResolvers(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Fatal("no error for a missing file")
	}
}

func TestHostAddrsNormalized(t *testing.T) {
	got, err := HostAddrs()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range got {
		if seen[c] {
			t.Errorf("duplicate %s", c)
		}
		seen[c] = true
		if !strings.Contains(c, "/") {
			t.Errorf("%s has no prefix length", c)
		}
	}
	if !seen["127.0.0.0/8"] {
		t.Errorf("loopback network missing from %q", got)
	}
}

func TestDenyList(t *testing.T) {
	got, err := DenyList([]string{"203.0.113.77/24", "2001:db8::1/32", "203.0.113.0/24", "10.0.0.0/8"})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range builtinDeny {
		if !slices.Contains(got, b) {
			t.Errorf("built-in %s missing", b)
		}
	}
	for _, b := range []string{"64:ff9b::/96", "64:ff9b:1::/48", "100.64.0.0/10", "fc00::/7"} {
		if !slices.Contains(got, b) {
			t.Errorf("%s missing", b)
		}
	}
	if got[0] != builtinDeny[0] {
		t.Errorf("built-ins not first: %q", got[0])
	}
	for _, e := range []string{"203.0.113.0/24", "2001:db8::/32"} {
		if n := countOf(got, e); n != 1 {
			t.Errorf("%s appears %d times", e, n)
		}
	}
	if n := countOf(got, "10.0.0.0/8"); n != 1 {
		t.Errorf("10.0.0.0/8 appears %d times", n)
	}
	if slices.Index(got, "2001:db8::/32") < slices.Index(got, "203.0.113.0/24") {
		t.Errorf("extras out of order: %q", got)
	}
}

func countOf(l []string, s string) int {
	n := 0
	for _, x := range l {
		if x == s {
			n++
		}
	}
	return n
}

func TestDenyListInvalid(t *testing.T) {
	_, err := DenyList([]string{"10.0.0.0/8", "bogus/99"})
	if err == nil || !strings.Contains(err.Error(), "bogus/99") {
		t.Fatalf("err = %v, want one naming bogus/99", err)
	}
}

func TestRulesetGolden(t *testing.T) {
	d4 := []string{"0.0.0.0/8", "10.0.0.0/8"}
	d6 := []string{"::1/128", "fc00::/7"}
	r4, r6 := "100.100.100.100", "fd7a:115c:a1e0::53"
	cases := []struct {
		file      string
		res, deny []string
	}{
		{"v4only.nft", []string{r4}, d4},
		{"v6only.nft", []string{r6}, d6},
		{"both.nft", []string{r4, r6}, append(slices.Clone(d4), d6...)},
		{"noresolvers.nft", nil, append(slices.Clone(d4), d6...)},
		{"nodeny.nft", []string{r4}, nil},
	}
	for _, c := range cases {
		got, err := Ruleset(c.res, c.deny)
		if err != nil {
			t.Fatalf("%s: %v", c.file, err)
		}
		want, err := os.ReadFile(filepath.Join("testdata", "net", c.file))
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Errorf("%s:\n%s\nwant\n%s", c.file, got, want)
		}
	}
}

func TestRulesetInvalid(t *testing.T) {
	if _, err := Ruleset([]string{"x"}, nil); err == nil {
		t.Error("bad resolver accepted")
	}
	if _, err := Ruleset(nil, []string{"10.0.0.0"}); err == nil {
		t.Error("bad CIDR accepted")
	}
}
