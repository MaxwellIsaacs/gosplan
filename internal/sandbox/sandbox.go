// Package sandbox builds the confinement every worker-chosen process of
// gosplan runs in (OPERATION_IRONCLAD). Task 1.a owns sandbox.go, env.go,
// seccomp.go and tools_test.go; tier-2 tasks fill probe.go (2.a), net.go
// (2.c) and cred.go (2.d) and do not edit the files of 1.a.
//
// Argv is the only place in the repository that knows bubblewrap and
// systemd-run syntax (pasta and nft syntax live in net.go, called from Argv).
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Mount is one entry of the view.
type Mount struct {
	Src, Dst string
	RW       bool
	Symlink  bool // recreate Src as a symlink at Dst (--symlink); Src is the link text
	// Recheck marks a system mount that is a resolved SystemEtc directory
	// target (SystemMountsMarked): Argv walks Src again at each launch with
	// bindableEtcTarget and leaves the mount out of that launch's view when
	// it fails. omitempty: an unmarked mount marshals as it did before the
	// field existed (keys Src, Dst, RW, Symlink).
	Recheck bool `json:",omitempty"`
}

// Scope wraps a launch in a transient systemd user scope (spec §3.4).
type Scope struct {
	SystemdRun string // resolved binary
	Unit       string // gosplan-<run>-<task>-<attempt>[-suffix]
	MemoryMax  string // "" = not set
	TasksMax   string // "" = not set
}

// Profile is everything Argv needs to build one sandboxed argv. It is
// written to a file for `gosplan verify`, hence the JSON tags.
type Profile struct {
	Bwrap     string   `json:"bwrap"`
	System    []Mount  `json:"system"`  // SystemMountsMarked(), resolved at run start
	Mounts    []Mount  `json:"mounts"`  // object store, out dir, --sandbox-ro/-rw
	Workdir   string   `json:"workdir"` // --chdir; bound at its host path
	WorkdirRO bool     `json:"workdir_ro"`
	Home      string   `json:"home"`     // host dir bound RW
	HomeDst   string   `json:"home_dst"` // "" = /home/worker
	Net       string   `json:"net"`      // "host" | "none" | "pasta"
	Pasta     string   `json:"pasta"`
	Nft       string   `json:"nft"`
	RulesFile string   `json:"rules_file"`
	UID       int      `json:"uid"`
	GID       int      `json:"gid"`
	Scope     *Scope   `json:"scope,omitempty"`
	Shim      string   `json:"shim"`               // absolute path of the gosplan binary: bound RO at its host path; inner runs as <Shim> sandbox-exec -- <inner>
	RootRO    bool     `json:"root_ro,omitempty"`  // remount the root tmpfs read-only after the binds (the profiles gosplan run builds all set it)
	ROBinds   []string `json:"ro_binds,omitempty"` // paths inside Workdir re-bound read-only (verify: locked/protected paths)
	// RWBinds are directories inside a read-only workdir that are bound
	// read-write at their own path (worker: .git and the scope's directories
	// when the task has a scope). Emitted after the workdir bind and before
	// ROBinds, so a read-only path inside a writable directory stays
	// read-only. Empty: the argv is what it was before the field existed.
	RWBinds []string `json:"rw_binds,omitempty"`
	// PassEnv names variables of the launching process's environment that
	// reach the inside (--sandbox-verify-env: the verify and mutation
	// profiles only). Names, never values: the value travels in the process
	// environment (ApplyPassEnv), and a name here wins over the scope's
	// --unsetenv list.
	PassEnv []string `json:"pass_env,omitempty"`
}

// Network modes of Profile.Net.
const (
	NetHost  = "host"
	NetNone  = "none"
	NetPasta = "pasta"
)

// DefaultHomeDst is where the home is mounted when Profile.HomeDst is empty
// (spec §3.3).
const DefaultHomeDst = "/home/worker"

// ShimCommand is the gosplan subcommand that runs innermost (spec §3.2).
const ShimCommand = "sandbox-exec"

// scopeUnsetenv are the variables systemd-run needs or adds that must not
// reach the inside (spec §3.4). Names only.
var scopeUnsetenv = []string{"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "INVOCATION_ID"}

// ApplyPassEnv returns env with NAME=<getenv(NAME)> for every name of
// names whose value is not empty, each exactly once: an entry of that name
// already in env is replaced. An unset or empty variable adds nothing (as
// --sandbox-env treats an empty value).
func ApplyPassEnv(env, names []string, getenv func(string) string) []string {
	for _, n := range names {
		v := getenv(n)
		if v == "" {
			continue
		}
		out := env[:0:0]
		for _, kv := range env {
			if k, _, _ := strings.Cut(kv, "="); k != n {
				out = append(out, kv)
			}
		}
		env = append(out, n+"="+v)
	}
	return env
}

// Backend is the seam for a later separate-uid backend; Bwrap is the only one.
type Backend interface {
	Argv(p Profile, inner []string) ([]string, error)
	Probe(ctx context.Context, p Profile, claude string, wantNet string, wantScope bool) (Caps, error)
}

// Bwrap is the bubblewrap backend.
type Bwrap struct{}

var _ Backend = Bwrap{}

// Argv implements Backend with the package-level Argv.
func (Bwrap) Argv(p Profile, inner []string) ([]string, error) { return Argv(p, inner) }

// Argv returns the argv that runs inner inside the sandbox p describes,
// outermost first (spec §3.1): [systemd-run scope] [pasta + nft shim]
// bwrap <view> -- <Shim> sandbox-exec -- <inner>. It runs nothing, and it
// reads nothing but the directories of the system mounts marked Recheck,
// which it walks (bindableEtcTarget) to leave out of this launch's view a
// directory that now holds a unix socket, can no longer be fully walked,
// is gone or has been replaced by a symlink; p is not modified. With no marked mount it reads no file at
// all. It never emits --setenv or --clearenv: the environment travels as
// the process environment (spec §6.5).
func Argv(p Profile, inner []string) ([]string, error) {
	if err := validate(p, inner); err != nil {
		return nil, err
	}
	argv := bwrapArgv(p, inner)
	if p.Net == NetPasta {
		wrapped, err := netArgv(p, argv)
		if err != nil {
			return nil, err
		}
		argv = wrapped
	}
	if p.Scope != nil {
		argv = append(scopeArgv(p.Scope), argv...)
	}
	return argv, nil
}

func validate(p Profile, inner []string) error {
	if p.Bwrap == "" {
		return errors.New("sandbox: no bwrap binary")
	}
	if p.Shim == "" || !filepath.IsAbs(p.Shim) {
		return fmt.Errorf("sandbox: shim %q is not an absolute path", p.Shim)
	}
	if len(inner) == 0 {
		return errors.New("sandbox: empty inner argv")
	}
	if !filepath.IsAbs(inner[0]) {
		return fmt.Errorf("sandbox: inner argv[0] %q is not an absolute path", inner[0])
	}
	switch p.Net {
	case NetHost, NetNone, NetPasta:
	default:
		return fmt.Errorf("sandbox: net %q is not one of host|none|pasta", p.Net)
	}
	if p.Workdir == "" || !filepath.IsAbs(p.Workdir) {
		return fmt.Errorf("sandbox: workdir %q is not an absolute path", p.Workdir)
	}
	if p.Home == "" || !filepath.IsAbs(p.Home) {
		return fmt.Errorf("sandbox: home %q is not an absolute path", p.Home)
	}
	if p.HomeDst != "" && !filepath.IsAbs(p.HomeDst) {
		return fmt.Errorf("sandbox: home destination %q is not an absolute path", p.HomeDst)
	}
	if p.UID < 0 || p.GID < 0 {
		return fmt.Errorf("sandbox: negative uid/gid %d/%d", p.UID, p.GID)
	}
	for _, list := range [][]Mount{p.System, p.Mounts} {
		for _, m := range list {
			if err := validMount(m); err != nil {
				return err
			}
		}
	}
	for _, r := range p.ROBinds {
		if !filepath.IsAbs(r) {
			return fmt.Errorf("sandbox: read-only bind %q is not an absolute path", r)
		}
		if !under(filepath.Clean(r), filepath.Clean(p.Workdir)) {
			return fmt.Errorf("sandbox: read-only bind %q is not inside the workdir %q", r, p.Workdir)
		}
	}
	for _, r := range p.RWBinds {
		if !filepath.IsAbs(r) {
			return fmt.Errorf("sandbox: read-write bind %q is not an absolute path", r)
		}
		if !under(filepath.Clean(r), filepath.Clean(p.Workdir)) {
			return fmt.Errorf("sandbox: read-write bind %q is not inside the workdir %q", r, p.Workdir)
		}
	}
	if s := p.Scope; s != nil {
		if s.SystemdRun == "" {
			return errors.New("sandbox: scope without a systemd-run binary")
		}
		if s.Unit == "" {
			return errors.New("sandbox: scope without a unit name")
		}
	}
	return nil
}

func validMount(m Mount) error {
	if m.Dst == "" || !filepath.IsAbs(m.Dst) {
		return fmt.Errorf("sandbox: mount destination %q is not an absolute path", m.Dst)
	}
	if m.Src == "" {
		return fmt.Errorf("sandbox: mount at %q has no source", m.Dst)
	}
	if !m.Symlink && !filepath.IsAbs(m.Src) {
		return fmt.Errorf("sandbox: mount source %q is not an absolute path", m.Src)
	}
	return nil
}

func scopeArgv(s *Scope) []string {
	argv := []string{s.SystemdRun, "--user", "--scope", "--collect", "--quiet", "--unit", s.Unit}
	if s.MemoryMax != "" {
		argv = append(argv, "-p", "MemoryMax="+s.MemoryMax)
	}
	if s.TasksMax != "" {
		argv = append(argv, "-p", "TasksMax="+s.TasksMax)
	}
	return append(argv, "--")
}

func bwrapArgv(p Profile, inner []string) []string {
	argv := []string{p.Bwrap,
		"--unshare-user", "--unshare-pid", "--unshare-ipc", "--unshare-uts", "--unshare-cgroup",
		"--die-with-parent", "--new-session"}
	if p.Net == NetNone {
		argv = append(argv, "--unshare-net")
	}
	argv = append(argv, "--uid", strconv.Itoa(p.UID), "--gid", strconv.Itoa(p.GID), "--tmpfs", "/")
	for _, m := range p.System {
		if m.Recheck && !recheckBindable(m.Src) {
			continue // the start-time rule, applied again at this launch
		}
		argv = appendMount(argv, m)
	}
	argv = append(argv, "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp")
	homeDst := p.HomeDst
	if homeDst == "" {
		homeDst = DefaultHomeDst
	}
	argv = append(argv, tmpParents(p, homeDst)...)
	argv = append(argv, "--bind", p.Home, homeDst)
	for _, m := range p.Mounts {
		argv = appendMount(argv, m)
	}
	if p.WorkdirRO {
		argv = append(argv, "--ro-bind", p.Workdir, p.Workdir)
	} else {
		argv = append(argv, "--bind", p.Workdir, p.Workdir)
	}
	for _, d := range p.RWBinds {
		argv = append(argv, "--bind", d, d)
	}
	for _, r := range p.ROBinds {
		argv = append(argv, "--ro-bind", r, r)
	}
	argv = append(argv, "--ro-bind", p.Shim, p.Shim)
	// The directories bwrap made to reach the binds above live in the root
	// tmpfs; without this a worker could create files beside the state
	// directory's contents (SB-FS-STATE). Submounts keep their own mode.
	if p.RootRO {
		argv = append(argv, "--remount-ro", "/")
	}
	if p.Scope != nil {
		for _, name := range scopeUnsetenv {
			if slices.Contains(p.PassEnv, name) {
				continue // passed on purpose (--sandbox-verify-env)
			}
			argv = append(argv, "--unsetenv", name)
		}
	}
	argv = append(argv, "--chdir", p.Workdir, "--", p.Shim, ShimCommand, "--")
	return append(argv, inner...)
}

// tmpParents makes the directories above a bind destination under /tmp
// read-only (mode 0555). /tmp is a writable tmpfs of its own, so the
// parents bwrap would create there are writable by the worker: a state
// directory under /tmp would otherwise look writable (SB-FS-STATE). Only
// destinations under /tmp need it; root is covered by Profile.RootRO.
func tmpParents(p Profile, homeDst string) []string {
	dsts := []string{homeDst, p.Workdir, p.Shim}
	for _, m := range p.Mounts {
		dsts = append(dsts, m.Dst)
	}
	seen := map[string]bool{}
	var dirs []string
	for _, d := range dsts {
		d = filepath.Clean(d)
		if !strings.HasPrefix(d, "/tmp/") {
			continue
		}
		for a := filepath.Dir(d); a != "/tmp" && a != "/"; a = filepath.Dir(a) {
			if !seen[a] {
				seen[a] = true
				dirs = append(dirs, a)
			}
		}
	}
	sort.Slice(dirs, func(i, j int) bool {
		return strings.Count(dirs[i], "/") < strings.Count(dirs[j], "/") || (strings.Count(dirs[i], "/") == strings.Count(dirs[j], "/") && dirs[i] < dirs[j])
	})
	var out []string
	for _, d := range dirs {
		out = append(out, "--perms", "0555", "--dir", d)
	}
	return out
}

func appendMount(argv []string, m Mount) []string {
	switch {
	case m.Symlink:
		return append(argv, "--symlink", m.Src, m.Dst)
	case m.RW:
		return append(argv, "--bind", m.Src, m.Dst)
	default:
		return append(argv, "--ro-bind", m.Src, m.Dst)
	}
}

// SystemRoots are the candidate system directories of spec §4's first row.
// Never /nix as a whole: /nix/var holds the daemon socket and profile state.
// Tests replace it.
var SystemRoots = []string{"/nix/store", "/usr", "/bin", "/sbin", "/lib", "/lib64", "/opt", "/run/current-system"}

// SystemEtc are the candidate /etc entries of spec §4's second row. NixOS
// /etc entries are symlinks into /etc/static, itself a candidate. Tests
// replace it.
var SystemEtc = []string{
	"/etc/resolv.conf", "/etc/hosts", "/etc/passwd", "/etc/group", "/etc/nsswitch.conf",
	"/etc/localtime", "/etc/ssl", "/etc/ca-certificates", "/etc/pki", "/etc/nix", "/etc/static",
}

// SystemMounts returns the system part of the view detected on this host,
// in candidate order (SystemRoots, then SystemEtc):
//
//   - a missing candidate is skipped;
//   - a directory or file is bound read-only at its own path;
//   - a SystemRoots symlink is recreated as the same symlink;
//   - a SystemEtc symlink is recreated as the same symlink when it dangles
//     on the host (filepath.EvalSymlinks fails) or when its fully resolved
//     target is Inside the mounts of every other candidate (NixOS
//     /etc/passwd -> /etc/static/passwd resolves into /nix/store, Arch
//     /etc/localtime into /usr). Otherwise the link would dangle inside
//     (Ubuntu /etc/resolv.conf -> /run/systemd/resolve/stub-resolv.conf,
//     /run is not in the view), so a target that is a regular file, or a
//     directory with no unix socket anywhere below it, is bound read-only
//     from its resolved path at the link's path; any other target (socket,
//     fifo, device, a directory holding a socket or one that cannot be
//     fully walked) leaves the candidate out of the view.
//
// Security: only the resolved file (or socket-free directory) is bound,
// never its parent: /run/systemd/resolve/ holds systemd-resolved's varlink
// socket (io.systemd.Resolve) and stays out, so no host unix socket enters
// the view. The bind is read-only, and its source is chosen by root's
// /etc, not by the worker and not by --sandbox-ro; it is a file the host
// already lets every user read. Residual risk: if root points one of these
// candidates into the operator's home or the state directory, that file
// becomes readable inside; the operator-path refusals of --sandbox-ro do
// not apply to system mounts.
//
// Inside is unchanged by this: the system part of a view now holds a
// recreated link whose target is missing from the view only when the link
// dangles on the host too, and nothing under such a target exists on the
// host, so no host path the probe or ViewPath asks about is wrongly
// reported inside.
//
// Timing: the resolved path is fixed when this runs (once, at run start)
// and bwrap binds it by path at each launch. For a file target, a resolver
// that renames a new file into place is picked up by the next launch; a
// file target that disappears mid-run makes later launches fail to start
// (bwrap cannot bind a missing source). A directory target is walked again
// at each launch, but only through SystemMountsMarked's Recheck mark, which
// this function clears.
//
// SystemMounts is SystemMountsMarked with Recheck cleared on every mount:
// the plain list of what the view holds at run start, for callers that do
// not launch from it. A launch profile's System must come from
// SystemMountsMarked, or a directory that gains a socket mid-run is bound
// into every later launch.
func SystemMounts() []Mount {
	out := SystemMountsMarked()
	for i := range out {
		out[i].Recheck = false
	}
	return out
}

// SystemMountsMarked computes SystemMounts' list (see there for the rules)
// and sets Recheck on exactly the mounts that bind a resolved SystemEtc
// symlink target that is a directory: the ones bindableEtcTarget walked.
// Not a file target, a recreated symlink, a plain /etc entry, a
// SystemRoots entry: those are never walked, /nix/store included.
// newSandboxSetup builds every launch profile's System from it.
//
// Timing: a file target is bound by path at each launch and a vanished one
// makes later launches fail to start, as SystemMounts says. A marked
// directory is walked again by Argv at each launch with the same rule and
// left out of that launch's view when it now holds a unix socket, cannot
// be fully walked or is gone; one that passes is bound as at run start.
// The walk happens before bwrap starts: a socket created between the walk
// and bwrap's bind is in that one launch's view.
func SystemMountsMarked() []Mount {
	var out []Mount
	var etc []int // indexes in out of SystemEtc symlink mounts
	for li, list := range [][]string{SystemRoots, SystemEtc} {
		for _, path := range list {
			fi, err := os.Lstat(path)
			if err != nil {
				continue
			}
			if fi.Mode()&os.ModeSymlink != 0 {
				target, err := os.Readlink(path)
				if err != nil {
					continue
				}
				if li == 1 {
					etc = append(etc, len(out))
				}
				out = append(out, Mount{Src: target, Dst: path, Symlink: true})
				continue
			}
			out = append(out, Mount{Src: path, Dst: path})
		}
	}
	if len(etc) == 0 {
		return out
	}
	// Decide every SystemEtc link against the step-one mounts, then apply.
	repl := map[int]*Mount{} // nil value: drop
	for _, i := range etc {
		link := out[i].Dst
		resolved, err := filepath.EvalSymlinks(link)
		if err != nil {
			continue // dangling on the host or a loop: keep the link
		}
		others := make([]Mount, 0, len(out)-1)
		others = append(others, out[:i]...)
		others = append(others, out[i+1:]...)
		if Inside(resolved, others) {
			continue
		}
		if bindableEtcTarget(resolved) {
			m := Mount{Src: resolved, Dst: link}
			if fi, err := os.Stat(resolved); err == nil && fi.IsDir() {
				m.Recheck = true
			}
			repl[i] = &m
		} else {
			repl[i] = nil
		}
	}
	final := make([]Mount, 0, len(out))
	for i, m := range out {
		r, ok := repl[i]
		switch {
		case !ok:
			final = append(final, m)
		case r != nil:
			final = append(final, *r)
		}
	}
	return final
}

// bindableEtcTarget reports whether a resolved SystemEtc target outside the
// view may be bound read-only: a regular file, or a directory with no unix
// socket anywhere below it. A directory that cannot be fully walked counts
// as unknown and is not bindable.
func bindableEtcTarget(path string) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return false
	}
	switch {
	case fi.Mode().IsRegular():
		return true
	case !fi.IsDir():
		return false
	}
	err = filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSocket != 0 {
			return errSocketBelow
		}
		return nil
	})
	return err == nil
}

var errSocketBelow = errors.New("unix socket below")

// recheckBindable is bindableEtcTarget for a marked mount at launch time.
// Src was a fully resolved path at run start; one that is now a symlink is
// left out, because WalkDir does not descend into a symlinked root while
// bwrap would follow it to a directory nobody walked.
func recheckBindable(src string) bool {
	fi, err := os.Lstat(src)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 {
		return false
	}
	return bindableEtcTarget(src)
}

// Inside reports whether the absolute path is equal to or under a mount's
// destination in view; for a symlink mount, equal to its destination or
// under the link's resolved target. path is cleaned first; a relative path
// is never inside.
func Inside(path string, view []Mount) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	path = filepath.Clean(path)
	for _, m := range view {
		if m.Dst == "" {
			continue
		}
		dst := filepath.Clean(m.Dst)
		if m.Symlink {
			if path == dst {
				return true
			}
			target := m.Src
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(dst), target)
			}
			if under(path, filepath.Clean(target)) {
				return true
			}
			continue
		}
		if under(path, dst) {
			return true
		}
	}
	return false
}

// under reports whether path equals dir or lies below it (both cleaned).
func under(path, dir string) bool {
	if path == dir || dir == "/" {
		return true
	}
	return strings.HasPrefix(path, dir+"/")
}

// ViewPath filters a PATH value for the inside (spec §6.2): each absolute
// entry is resolved with filepath.EvalSymlinks and the resolved directory
// is kept, in order and without duplicates, if it is Inside the view.
// Relative and missing entries are dropped.
func ViewPath(pathEnv string, view []Mount) string {
	var kept []string
	seen := map[string]bool{}
	for _, e := range filepath.SplitList(pathEnv) {
		if e == "" || !filepath.IsAbs(e) {
			continue
		}
		r, err := filepath.EvalSymlinks(e)
		if err != nil {
			continue
		}
		if seen[r] || !Inside(r, view) {
			continue
		}
		seen[r] = true
		kept = append(kept, r)
	}
	return strings.Join(kept, string(os.PathListSeparator))
}
