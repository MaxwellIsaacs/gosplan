package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// The pasta network mode (spec §3.1, §7): pasta with no forwarding in either
// direction, an nftables ruleset loaded inside its namespace, then bwrap.
// pasta and nft syntax live here only.

// builtinDeny is the fixed deny list of spec §7. These are the IANA
// special-purpose ranges, not tunables: IPv4 per RFC 6890 (0/8, 10/8,
// 100.64/10, 127/8, 169.254/16, 172.16/12, 192.0.0/24, 192.168/16,
// 198.18/15, 224/4, 240/4), IPv6 per RFC 4193 (fc00::/7) and RFC 4291
// (::1, fe80::/10, ff00::/8), and the NAT64 prefixes of RFC 6052 and
// RFC 8215, which reach LAN IPv4 on NAT64 networks.
var builtinDeny = []string{
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
	"169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.168.0.0/16",
	"198.18.0.0/15", "224.0.0.0/4", "240.0.0.0/4",
	"::1/128", "fc00::/7", "fe80::/10", "ff00::/8",
	"64:ff9b::/96", "64:ff9b:1::/48",
}

// netProbeTimeout bounds the probe's pasta+nft+bwrap start.
// policy: a healthy start takes well under a second; 30s tolerates a loaded box.
const netProbeTimeout = 30 * time.Second

// netShim loads the rules then execs the rest. Every path travels as a
// positional parameter, never inside the script text.
const netShim = `"$0" -f "$1" && shift && exec "$@"`

// netArgv wraps the bwrap argv in pasta and the nft shim (spec §3.1, §7).
func netArgv(p Profile, bwrapArgv []string) ([]string, error) {
	switch {
	case p.Pasta == "":
		return nil, errors.New("sandbox: net pasta: no pasta binary")
	case p.Nft == "":
		return nil, errors.New("sandbox: net pasta: no nft binary")
	case p.RulesFile == "":
		return nil, errors.New("sandbox: net pasta: no rules file")
	}
	argv := []string{p.Pasta, "--config-net", "--no-map-gw",
		"-t", "none", "-u", "none", "-T", "none", "-U", "none", "--quiet", "--",
		"/bin/sh", "-c", netShim, p.Nft, p.RulesFile}
	return append(argv, bwrapArgv...), nil
}

// splitFamilies sorts normalized CIDRs or addresses into IPv4 and IPv6.
func splitFamilies(in []string, cidr bool) (v4, v6 []string, err error) {
	for _, s := range in {
		var ip net.IP
		out := s
		if cidr {
			var n *net.IPNet
			if ip, n, err = net.ParseCIDR(s); err != nil {
				return nil, nil, fmt.Errorf("sandbox: invalid CIDR %q", s)
			}
			out = n.String()
		} else if ip = net.ParseIP(s); ip == nil {
			return nil, nil, fmt.Errorf("sandbox: invalid address %q", s)
		}
		if ip.To4() != nil {
			v4 = append(v4, out)
		} else {
			v6 = append(v6, out)
		}
	}
	return v4, v6, nil
}

// Ruleset returns the nft ruleset for the pasta namespace.
func Ruleset(resolvers, deny []string) (string, error) {
	r4, r6, err := splitFamilies(resolvers, false)
	if err != nil {
		return "", err
	}
	d4, d6, err := splitFamilies(deny, true)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("table inet gosplan {\n  chain out {\n")
	b.WriteString("    type filter hook output priority 0; policy accept;\n")
	b.WriteString("    oifname \"lo\" accept\n")
	if len(r4) > 0 {
		fmt.Fprintf(&b, "    ip  daddr { %s } meta l4proto { tcp, udp } th dport 53 accept\n", strings.Join(r4, ", "))
	}
	if len(r6) > 0 {
		fmt.Fprintf(&b, "    ip6 daddr { %s } meta l4proto { tcp, udp } th dport 53 accept\n", strings.Join(r6, ", "))
	}
	if len(d4) > 0 {
		fmt.Fprintf(&b, "    ip  daddr { %s } drop\n", strings.Join(d4, ", "))
	}
	if len(d6) > 0 {
		fmt.Fprintf(&b, "    ip6 daddr { %s } drop\n", strings.Join(d6, ", "))
	}
	b.WriteString("  }\n}\n")
	return b.String(), nil
}

// HostResolvers returns the nameservers of a resolv.conf.
func HostResolvers(resolvConf string) ([]string, error) {
	f, err := os.Open(resolvConf)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}
		addr := fields[1]
		if i := strings.IndexByte(addr, '%'); i >= 0 {
			addr = addr[:i]
		}
		ip := net.ParseIP(addr)
		if ip == nil {
			continue
		}
		if ip.IsLoopback() {
			return nil, fmt.Errorf("host resolver %s is loopback; pasta cannot reach it", addr)
		}
		if !seen[addr] {
			seen[addr] = true
			out = append(out, addr)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// HostAddrs returns the host's own on-link networks, one per interface
// address, normalized, without duplicates.
func HostAddrs() ([]string, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []string
	seen := map[string]bool{}
	for _, ifc := range ifs {
		addrs, err := ifc.Addrs()
		if err != nil {
			return nil, err
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			s := (&net.IPNet{IP: ipn.IP.Mask(ipn.Mask), Mask: ipn.Mask}).String()
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out, nil
}

// DenyList returns the built-in deny list plus HostAddrs plus extra.
func DenyList(extra []string) ([]string, error) {
	var norm []string
	for _, c := range extra {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			return nil, fmt.Errorf("sandbox: invalid deny CIDR %q", c)
		}
		norm = append(norm, n.String())
	}
	host, err := HostAddrs()
	if err != nil {
		return nil, err
	}
	var out []string
	seen := map[string]bool{}
	for _, l := range [][]string{builtinDeny, host, norm} {
		for _, s := range l {
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out, nil
}

func firstLine(b []byte) string {
	s := strings.TrimSpace(string(b))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

// probeNet checks that the pasta network of p comes up.
func probeNet(ctx context.Context, p Profile) error {
	pasta, err := exec.LookPath(p.Pasta)
	if err != nil {
		return fmt.Errorf("pasta not usable: %w", err)
	}
	nft, err := exec.LookPath(p.Nft)
	if err != nil {
		return fmt.Errorf("nft not usable: %w", err)
	}
	resolvers, err := HostResolvers("/etc/resolv.conf")
	if err != nil {
		return err
	}
	q := p
	q.Net, q.Pasta, q.Nft = NetPasta, pasta, nft
	if q.RulesFile == "" {
		deny, err := DenyList(nil)
		if err != nil {
			return err
		}
		rules, err := Ruleset(resolvers, deny)
		if err != nil {
			return err
		}
		f, err := os.CreateTemp("", "gosplan-probe-*.nft")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		_, werr := f.WriteString(rules)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return werr
		}
		q.RulesFile = f.Name()
	} else if _, err := os.Stat(q.RulesFile); err != nil {
		return fmt.Errorf("rules file: %w", err)
	}
	truePath, err := exec.LookPath("true")
	if err != nil {
		return fmt.Errorf("true not found: %w", err)
	}
	if truePath, err = filepath.Abs(truePath); err != nil {
		return err
	}
	argv, err := Argv(q, []string{truePath})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, netProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if l := firstLine(stderr.Bytes()); l != "" {
			return fmt.Errorf("pasta probe: %s", l)
		}
		return fmt.Errorf("pasta probe: %w", err)
	}
	return nil
}
