package sandbox

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// netDialSrc exits 0 when it connects to "tcp <addr>" or "unix <addr>"
// (a leading @ is an abstract socket), 1 otherwise.
const netDialSrc = `package main

import (
	"net"
	"os"
	"time"
)

func main() {
	c, err := net.DialTimeout(os.Args[1], os.Args[2], 3*time.Second)
	if err != nil {
		println(err.Error())
		os.Exit(1)
	}
	c.Close()
}
`

// netListenSrc listens on the two addresses given and serves until killed.
const netListenSrc = `package main

import (
	"net"
	"os"
)

func main() {
	for _, a := range os.Args[1:] {
		l, err := net.Listen("tcp", a)
		if err != nil {
			println(err.Error())
			os.Exit(1)
		}
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				c.Close()
			}
		}()
	}
	println("ready")
	select {}
}
`

type netEnv struct {
	p        Profile
	dialDir  string
	resolver []string
}

// netSetup builds a pasta profile with a generated ruleset and the dial
// helper bound read-only at /netbin.
func netSetup(t *testing.T) *netEnv {
	t.Helper()
	pasta := needTool(t, "pasta")
	nft := needTool(t, "nft")
	p := testProfile(t)
	p.Net, p.Pasta, p.Nft = NetPasta, pasta, nft
	resolvers, err := HostResolvers("/etc/resolv.conf")
	if err != nil {
		t.Fatalf("host resolvers unusable for pasta: %v", err)
	}
	deny, err := DenyList(nil)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := Ruleset(resolvers, deny)
	if err != nil {
		t.Fatal(err)
	}
	p.RulesFile = filepath.Join(t.TempDir(), "sandbox.nft")
	if err := os.WriteFile(p.RulesFile, []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(needTool(t, "unshare"), "-Urn", nft, "-c", "-f", p.RulesFile).CombinedOutput(); err != nil {
		t.Fatalf("nft -c rejects the ruleset: %v\n%s\n%s", err, out, rules)
	}
	bin := filepath.Dir(buildHelper(t, netDialSrc))
	p.Mounts = append(p.Mounts, Mount{Src: bin, Dst: "/netbin"})
	return &netEnv{p: p, dialDir: bin, resolver: resolvers}
}

// run runs inner under the profile, returning combined output and error.
func (e *netEnv) run(t *testing.T, p Profile, inner ...string) (string, error) {
	t.Helper()
	argv, err := Argv(p, inner)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
	return string(out), err
}

func (e *netEnv) dial(t *testing.T, p Profile, network, addr string) bool {
	t.Helper()
	out, err := e.run(t, p, "/netbin/helper", network, addr)
	if err != nil {
		// exit 1 is the helper reporting a failed dial; anything else is the
		// sandbox failing to start, which would make "unreachable" vacuous.
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 || !strings.Contains(out, "dial") {
			t.Fatalf("sandbox did not run the dial helper: %v: %s", err, out)
		}
		t.Logf("dial %s %s refused: %s", network, addr, strings.TrimSpace(out))
	}
	return err == nil
}

func netFirstNonLoopbackV4() string {
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil {
			return n.IP.String()
		}
	}
	return ""
}

func TestNetPastaUnreachable(t *testing.T) {
	e := netSetup(t)
	host := e.p
	host.Net = NetHost

	lo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lo.Close()
	go netAcceptLoop(lo)
	loAddr := lo.Addr().String()

	abs := "@gosplan-net-" + strconv.Itoa(os.Getpid()) + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	ul, err := net.Listen("unix", abs)
	if err != nil {
		t.Fatal(err)
	}
	defer ul.Close()
	go netAcceptLoop(ul)

	// controls: the probes can detect reachability
	if !e.dial(t, host, "tcp", loAddr) {
		t.Error("control: host loopback unreachable with Net host")
	}
	if !e.dial(t, host, "unix", abs) {
		t.Error("control: abstract socket unreachable with Net host")
	}

	if e.dial(t, e.p, "tcp", loAddr) {
		t.Error("host loopback reachable under pasta")
	}
	if e.dial(t, e.p, "unix", abs) {
		t.Error("abstract socket reachable under pasta")
	}
	if ip := netFirstNonLoopbackV4(); ip == "" {
		t.Log("no non-loopback IPv4 address on this host")
	} else {
		l, err := net.Listen("tcp", ip+":0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		go netAcceptLoop(l)
		if !e.dial(t, host, "tcp", l.Addr().String()) {
			t.Error("control: host address unreachable with Net host")
		}
		if e.dial(t, e.p, "tcp", l.Addr().String()) {
			t.Errorf("host address %s reachable under pasta", ip)
		}
	}

	// the worker cannot change the rules
	if out, err := e.run(t, e.p, e.p.Nft, "flush", "ruleset"); err == nil {
		t.Errorf("nft flush ruleset succeeded inside: %s", out)
	}
	if e.dial(t, e.p, "tcp", loAddr) {
		t.Error("host loopback reachable after flush attempt")
	}
}

func netAcceptLoop(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		c.Close()
	}
}

func TestNetPastaNoInbound(t *testing.T) {
	e := netSetup(t)
	lis := buildHelper(t, netListenSrc)
	e.p.Mounts = append(e.p.Mounts, Mount{Src: filepath.Dir(lis), Dst: "/netlis"})
	host := e.p
	host.Net = NetHost

	for _, mode := range []struct {
		name string
		p    Profile
		want bool
	}{{"pasta", e.p, false}, {"host", host, true}} {
		a1, a2 := netFreeAddr(t, "127.0.0.1"), netFreeAddr(t, "0.0.0.0")
		argv, err := Argv(mode.p, []string{"/netlis/helper", a1, a2})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		stderr, _ := cmd.StderrPipe()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 64)
		n, _ := stderr.Read(buf)
		if !strings.Contains(string(buf[:n]), "ready") {
			cmd.Process.Kill()
			cmd.Wait()
			t.Fatalf("%s: listener did not start: %q", mode.name, buf[:n])
		}
		for _, a := range []string{a1, strings.Replace(a2, "0.0.0.0", "127.0.0.1", 1)} {
			c, err := net.DialTimeout("tcp", a, 2*time.Second)
			if err == nil {
				c.Close()
			}
			if (err == nil) != mode.want {
				t.Errorf("%s: host reaching %s: err=%v, reachable want %v", mode.name, a, err, mode.want)
			}
		}
		cmd.Process.Kill()
		cmd.Wait()
	}
}

func netFreeAddr(t *testing.T, host string) string {
	t.Helper()
	l, err := net.Listen("tcp", host+":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func TestNetPastaDNS(t *testing.T) {
	e := netSetup(t)
	const name = "example.com" // policy: a stable public name; skipped-by-log when the host cannot resolve it
	if _, err := net.LookupHost(name); err != nil {
		t.Logf("host cannot resolve %s (%v); asserting the rule only", name, err)
		rules, _ := os.ReadFile(e.p.RulesFile)
		for _, r := range e.resolver {
			if !strings.Contains(string(rules), r) {
				t.Errorf("resolver %s not in ruleset", r)
			}
		}
		if !strings.Contains(string(rules), "th dport 53 accept") {
			t.Error("port-53 accept rule missing")
		}
		return
	}
	lookup := buildHelper(t, `package main

import (
	"net"
	"os"
)

func main() {
	if _, err := net.LookupHost(os.Args[1]); err != nil {
		println(err.Error())
		os.Exit(1)
	}
}
`)
	e.p.Mounts = append(e.p.Mounts, Mount{Src: filepath.Dir(lookup), Dst: "/netlook"})
	if out, err := e.run(t, e.p, "/netlook/helper", name); err != nil {
		t.Errorf("DNS under pasta failed: %v: %s", err, out)
	}
}

func TestNetProbe(t *testing.T) {
	e := netSetup(t)
	if err := probeNet(context.Background(), e.p); err != nil {
		t.Errorf("probeNet: %v", err)
	}
	bad := e.p
	bad.Nft = "/nonexistent/gosplan-nft"
	if err := probeNet(context.Background(), bad); err == nil || !strings.Contains(err.Error(), "gosplan-nft") {
		t.Errorf("probeNet with bad nft: err = %v, want one naming it", err)
	}
}
