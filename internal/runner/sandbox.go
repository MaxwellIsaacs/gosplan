package runner

// Runner side of the worker sandbox (OPERATION_IRONCLAD, spec §3, §4, §6, §8):
// the --sandbox* options, the mode decision and the refusal path, the profile
// builders of spec §3.3 and the launcher wrapper. Task 3.a wires the
// builders and the launcher into buildConfig through sandboxConfig.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/driver"
	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
	"github.com/MaxwellIsaacs/gosplan/internal/wt"
)

// Sandbox modes of Options.Sandbox. "" (library callers) means off without
// the stderr line.
const (
	SandboxOn  = "on"
	SandboxOff = "off"
)

// Credential modes of SandboxOptions.Credential (spec §6.3).
const (
	CredentialToken = "token"
	CredentialNone  = "none"
)

// Network modes of the flags (spec §7): the Profile modes plus "auto" for
// --sandbox-net and "same" for --sandbox-verify-net.
const (
	NetAuto = "auto"
	NetSame = "same"
)

// UnsandboxedLine is printed on stderr at the start of a run with the
// sandbox off (spec §8).
const UnsandboxedLine = "gosplan run: unsandboxed: workers run as you, with your files (see docs/sandbox.md)"

// SandboxOptions are the --sandbox-* values of spec §8.
type SandboxOptions struct {
	Bwrap, Pasta, Nft, SystemdRun string
	RO, RW, Env, NetDeny          []string
	// VerifySockets (--sandbox-verify-socket) and VerifyEnv
	// (--sandbox-verify-env) reach the verify sandbox only. Declared by
	// OPERATION_STAMINA's base commit; its task 0.a gives them effect.
	VerifySockets, VerifyEnv     []string
	Credential, Net, VerifyNet   string
	TokenMinLife, ExtractTimeout time.Duration
	MemoryMax, TasksMax          string
	// CredentialRecheck is how often a run parked on a credential too short
	// to launch with re-reads the credential source (policy).
	CredentialRecheck time.Duration
}

// SandboxDefaults are the --sandbox-* defaults. ExtractTimeout's default is
// the --stall-timeout value, filled by withDefaults.
var SandboxDefaults = SandboxOptions{
	Bwrap:        "bwrap",
	Pasta:        "pasta",
	Nft:          "nft",
	SystemdRun:   "systemd-run",
	Credential:   CredentialToken,
	Net:          NetAuto,
	VerifyNet:    NetSame,
	TokenMinLife: 30 * time.Minute, // policy: longer than a typical attempt (spec §6.3)
	// Policy, no observed basis: short against the 30m minimum life, and
	// a recheck costs one small file read.
	CredentialRecheck: time.Minute,
}

// limits reports whether a systemd scope wraps every launch (spec §3.4).
func (s SandboxOptions) limits() bool { return s.MemoryMax != "" || s.TasksMax != "" }

// withDefaults fills the zero fields of s from SandboxDefaults; stall is the
// run's stall timeout (the extract timeout's default).
func (s SandboxOptions) withDefaults(stall time.Duration) SandboxOptions {
	d := SandboxDefaults
	str := func(v *string, def string) {
		if *v == "" {
			*v = def
		}
	}
	str(&s.Bwrap, d.Bwrap)
	str(&s.Pasta, d.Pasta)
	str(&s.Nft, d.Nft)
	str(&s.SystemdRun, d.SystemdRun)
	str(&s.Credential, d.Credential)
	str(&s.Net, d.Net)
	str(&s.VerifyNet, d.VerifyNet)
	if s.TokenMinLife <= 0 {
		s.TokenMinLife = d.TokenMinLife
	}
	if s.CredentialRecheck <= 0 {
		s.CredentialRecheck = d.CredentialRecheck
	}
	if s.ExtractTimeout <= 0 {
		s.ExtractTimeout = stall
	}
	return s
}

// validate checks the enumerated values.
func (s SandboxOptions) validate() error {
	switch s.Credential {
	case CredentialToken, CredentialNone:
	default:
		return fmt.Errorf("--sandbox-credential must be token or none, got %q", s.Credential)
	}
	switch s.Net {
	case NetAuto, sandbox.NetPasta, sandbox.NetNone, sandbox.NetHost:
	default:
		return fmt.Errorf("--sandbox-net must be auto, pasta, none or host, got %q", s.Net)
	}
	switch s.VerifyNet {
	case NetSame, sandbox.NetPasta, sandbox.NetNone, sandbox.NetHost:
	default:
		return fmt.Errorf("--sandbox-verify-net must be same, pasta, none or host, got %q", s.VerifyNet)
	}
	for _, n := range s.Env {
		if n == "" || strings.ContainsAny(n, "=\x00") {
			return fmt.Errorf("--sandbox-env %q is not a variable name", n)
		}
	}
	for _, n := range s.VerifyEnv {
		if n == "" || strings.ContainsAny(n, "=\x00") {
			return fmt.Errorf("--sandbox-verify-env %q is not a variable name", n)
		}
	}
	return nil
}

// sandboxMode is the effective mode: "" is off.
func (o Options) sandboxMode() string {
	if o.Sandbox == SandboxOn {
		return SandboxOn
	}
	return SandboxOff
}

// SandboxUnavailable is the refusal of spec §8: the sandbox is on and cannot
// start. Nothing has been written and no worker launched.
type SandboxUnavailable struct{ Reason string }

func (e *SandboxUnavailable) Error() string { return "sandbox unavailable: " + e.Reason }

func unavailable(format string, a ...any) error {
	return &SandboxUnavailable{Reason: fmt.Sprintf(format, a...)}
}

// sandboxSetup is what the decision resolved once per run: the binaries,
// the system part of the view, the shim and the network modes.
type sandboxSetup struct {
	bwrap, pasta, nft, systemdRun string
	claude                        string // absolute, symlinks evaluated
	system                        []sandbox.Mount
	shim                          string // the running gosplan, symlinks evaluated
	net, verifyNet                string // resolved: host | none | pasta
	credSource                    string
	uid, gid                      int
	rules                         string // <run dir>/sandbox.nft, set once the run dir exists
}

// newSandboxSetup computes the parts that need no probe: System, the shim,
// uid/gid and the requested network modes. Binaries are as given; the
// decision resolves them.
func newSandboxSetup(opt Options) (*sandboxSetup, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate gosplan binary: %w", err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return nil, fmt.Errorf("locate gosplan binary: %w", err)
	}
	s := opt.SandboxOpts
	sb := &sandboxSetup{
		bwrap: s.Bwrap, pasta: s.Pasta, nft: s.Nft, systemdRun: s.SystemdRun,
		claude: opt.Claude, system: sandbox.SystemMountsMarked(), shim: exe,
		net: s.Net, uid: os.Getuid(), gid: os.Getgid(),
	}
	if sb.net == NetAuto {
		sb.net = sandbox.NetPasta
	}
	sb.verifyNet = s.VerifyNet
	if sb.verifyNet == NetSame || sb.verifyNet == "" {
		sb.verifyNet = sb.net
	}
	return sb, nil
}

// claudeDir is the operator's Claude directory: $CLAUDE_CONFIG_DIR, else
// ~/.claude.
func claudeDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	if h := os.Getenv("HOME"); h != "" {
		return filepath.Join(h, ".claude")
	}
	return ""
}

// credOptions are the credential options of one launch or the probe.
func credOptions(opt Options) sandbox.CredOptions {
	return sandbox.CredOptions{
		Mode: opt.SandboxOpts.Credential, Getenv: os.Getenv, ClaudeDir: claudeDir(),
		MinLife: opt.SandboxOpts.TokenMinLife, Now: time.Now,
	}
}

// pathForms returns p cleaned and, when it resolves, with symlinks
// evaluated (both are compared: a refused path may be reached either way).
func pathForms(p string) []string {
	if p == "" {
		return nil
	}
	if a, err := filepath.Abs(p); err == nil {
		p = a
	}
	out := []string{filepath.Clean(p)}
	if r, err := filepath.EvalSymlinks(p); err == nil && r != out[0] {
		out = append(out, r)
	}
	return out
}

// within reports whether path equals dir or lies below it.
func within(path, dir string) bool {
	if path == dir || dir == "/" {
		return true
	}
	return strings.HasPrefix(path, dir+"/")
}

// anyRel reports whether some form of a and some form of b satisfy rel.
func anyRel(a, b []string, rel func(x, y string) bool) bool {
	for _, x := range a {
		for _, y := range b {
			if rel(x, y) {
				return true
			}
		}
	}
	return false
}

func overlaps(x, y string) bool { return within(x, y) || within(y, x) }

// toolDirs are the directories of the tools the orchestrator runs (spec §4:
// a --sandbox-rw path may not touch them). A tool that does not resolve is
// skipped.
func toolDirs(opt Options) []string {
	var dirs []string
	for _, t := range []string{"git", opt.Claude, opt.SandboxOpts.Bwrap, opt.SandboxOpts.Pasta, opt.SandboxOpts.Nft,
		opt.SandboxOpts.SystemdRun, opt.Gremlins, opt.GosplanBin} {
		if t == "" {
			continue
		}
		p, err := exec.LookPath(t)
		if err != nil {
			continue
		}
		if r, err := filepath.EvalSymlinks(p); err == nil {
			dirs = append(dirs, filepath.Dir(r))
		}
		if a, err := filepath.Abs(p); err == nil {
			dirs = append(dirs, filepath.Dir(a))
		}
	}
	if exe, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Dir(exe))
		if r, err := filepath.EvalSymlinks(exe); err == nil {
			dirs = append(dirs, filepath.Dir(r))
		}
	}
	return dirs
}

// prot is a protected path: its name in a refusal and its forms.
type prot struct {
	what  string
	forms []string
}

// nearPaths are the paths a --sandbox-ro/-rw or --sandbox-verify-socket
// path may not be, contain or be inside.
func nearPaths(opt Options) []prot {
	var near []prot
	add := func(what, p string) {
		if f := pathForms(p); f != nil {
			near = append(near, prot{what, f})
		}
	}
	add("the state directory", opt.StateDir)
	add("the spec directory", opt.SpecDir)
	add("the project directory", opt.Project)
	add("the operator's Claude directory", claudeDir())
	if opt.AttestKey != "" {
		add("the attest key", opt.AttestKey)
		add("the attest key's directory", filepath.Dir(opt.AttestKey))
	}
	return near
}

// checkExtraPaths applies spec §4's rules to --sandbox-ro and --sandbox-rw.
func checkExtraPaths(opt Options) error {
	// "is, contains or is inside".
	near := nearPaths(opt)
	// "is" only: everything is inside /, and HOME's parents are refused
	// through the Claude directory they contain.
	var equal []prot
	equal = append(equal, prot{"/", []string{"/"}})
	if h := os.Getenv("HOME"); h != "" {
		equal = append(equal, prot{"the operator's HOME", pathForms(h)})
	}
	// "is or is inside". /tmp itself only: the inside's /tmp is a fresh
	// tmpfs, what /tmp holds of risk (X11, tmux and agent sockets) is
	// refused by the socket walk below, and TMPDIR (where fixtures and
	// tools put their files) is often under it.
	var inside []prot
	addInside := func(p string) {
		if f := pathForms(p); f != nil {
			inside = append(inside, prot{p, f})
		}
	}
	equal = append(equal, prot{"/tmp", pathForms("/tmp")})
	addInside("/run")
	addInside("/run/user/" + strconv.Itoa(os.Getuid()))
	if x := os.Getenv("XDG_RUNTIME_DIR"); x != "" {
		addInside(x)
	}
	// --sandbox-rw only: PATH entries and tool directories.
	var rwNear []prot
	for _, e := range filepath.SplitList(os.Getenv("PATH")) {
		if e == "" || !filepath.IsAbs(e) {
			continue
		}
		if f := pathForms(e); f != nil {
			rwNear = append(rwNear, prot{"the PATH entry " + e, f})
		}
	}
	for _, d := range toolDirs(opt) {
		rwNear = append(rwNear, prot{"the directory of a tool gosplan runs (" + d + ")", pathForms(d)})
	}

	check := func(flagName, p string, rw bool) error {
		if !filepath.IsAbs(p) {
			return unavailable("%s %s: not an absolute path", flagName, p)
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return unavailable("%s %s: %v", flagName, p, err)
		}
		forms := pathForms(p)
		for _, pr := range near {
			if anyRel(forms, pr.forms, overlaps) {
				return unavailable("%s %s: is, contains or is inside %s", flagName, p, pr.what)
			}
		}
		for _, pr := range equal {
			if anyRel(forms, pr.forms, func(x, y string) bool { return x == y }) {
				return unavailable("%s %s: is %s", flagName, p, pr.what)
			}
		}
		for _, pr := range inside {
			if anyRel(forms, pr.forms, within) {
				return unavailable("%s %s: is or is inside %s", flagName, p, pr.what)
			}
		}
		if rw {
			for _, pr := range rwNear {
				if anyRel(forms, pr.forms, overlaps) {
					return unavailable("%s %s: is, contains or is inside %s", flagName, p, pr.what)
				}
			}
		}
		if fi.Mode()&fs.ModeSocket != 0 {
			return nil // a socket given by path is an explicit choice
		}
		if fi.IsDir() {
			if sock, err := findSocket(p); err != nil {
				return unavailable("%s %s: %v", flagName, p, err)
			} else if sock != "" {
				return unavailable("%s %s: contains the unix socket %s", flagName, p, sock)
			}
		}
		return nil
	}
	for _, p := range opt.SandboxOpts.RO {
		if err := check("--sandbox-ro", p, false); err != nil {
			return err
		}
	}
	for _, p := range opt.SandboxOpts.RW {
		if err := check("--sandbox-rw", p, true); err != nil {
			return err
		}
	}
	return nil
}

// checkVerifySockets checks each --sandbox-verify-socket path: absolute, a
// unix socket by Lstat (a symlink, even to a socket, is not one), and not
// the state, spec or project directory, the Claude directory or the attest
// key or its directory. Nothing else refuses it: a socket under /run,
// $XDG_RUNTIME_DIR or /tmp is what the flag is for (the user bus, the Nix
// daemon), and it reaches the verify and mutation profiles only.
func checkVerifySockets(opt Options) error {
	const flagName = "--sandbox-verify-socket"
	near := nearPaths(opt)
	for _, p := range opt.SandboxOpts.VerifySockets {
		if !filepath.IsAbs(p) {
			return unavailable("%s %s: not an absolute path", flagName, p)
		}
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode()&fs.ModeSocket == 0 {
			return unavailable("%s %s: not a unix socket", flagName, p)
		}
		forms := pathForms(p)
		for _, pr := range near {
			if anyRel(forms, pr.forms, overlaps) {
				return unavailable("%s %s: is, contains or is inside %s", flagName, p, pr.what)
			}
		}
	}
	return nil
}

// verifySocketMounts are the --sandbox-verify-socket mounts: read-write
// (connecting needs write permission), at their host paths. Only the verify
// template and the mutation profile hold them.
func verifySocketMounts(s SandboxOptions) []sandbox.Mount {
	var m []sandbox.Mount
	for _, p := range s.VerifySockets {
		p = filepath.Clean(p)
		m = append(m, sandbox.Mount{Src: p, Dst: p, RW: true})
	}
	return m
}

// verifyPassEnv is the PassEnv of the verify and mutation profiles: the
// --sandbox-verify-env names (a copy; nil when none).
func verifyPassEnv(s SandboxOptions) []string {
	if len(s.VerifyEnv) == 0 {
		return nil
	}
	return append([]string(nil), s.VerifyEnv...)
}

// findSocket walks dir without following symlinks and returns the first
// unix socket below it. A directory it cannot read is an error: what it
// holds cannot be checked.
func findSocket(dir string) (string, error) {
	var found string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSocket != 0 {
			found = p
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("cannot check for unix sockets: %w", err)
	}
	return found, nil
}

// lookTool resolves a tool to an absolute path with symlinks evaluated.
func lookTool(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	if p, err = filepath.Abs(p); err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

// lookToolAs resolves a tool to an absolute path without evaluating
// symlinks (the tool's behaviour depends on the name it is run by).
func lookToolAs(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	return filepath.Abs(p)
}

// extraMounts are the --sandbox-ro/-rw mounts, at their host paths.
func extraMounts(s SandboxOptions) []sandbox.Mount {
	var m []sandbox.Mount
	for _, p := range s.RO {
		p = filepath.Clean(p)
		m = append(m, sandbox.Mount{Src: p, Dst: p})
	}
	for _, p := range s.RW {
		p = filepath.Clean(p)
		m = append(m, sandbox.Mount{Src: p, Dst: p, RW: true})
	}
	return m
}

// decideSandbox is the sandbox-on half of spec §8's decision, before
// anything of the run is written: the path rules, the binaries, the credential precondition and the
// probe; any failure is a *SandboxUnavailable. The caller has applied
// [env], so opt.Claude and PATH are final.
func decideSandbox(ctx context.Context, opt *Options) error {
	if opt.sandboxMode() != SandboxOn {
		return nil
	}
	s := opt.SandboxOpts
	if err := checkExtraPaths(*opt); err != nil {
		return err
	}
	if err := checkVerifySockets(*opt); err != nil {
		return err
	}
	sb, err := newSandboxSetup(*opt)
	if err != nil {
		return unavailable("%v", err)
	}
	if sb.bwrap, err = lookTool(s.Bwrap); err != nil {
		return unavailable("bwrap: %v", err)
	}
	if sb.claude, err = lookTool(opt.Claude); err != nil {
		return unavailable("claude: %v", err)
	}
	view := append(append([]sandbox.Mount(nil), sb.system...), extraMounts(s)...)
	if !sandbox.Inside(sb.claude, view) {
		return unavailable("claude %s is not inside the sandbox view (add its directory with --sandbox-ro)", sb.claude)
	}
	if s.Net == NetAuto || sb.net == sandbox.NetPasta || sb.verifyNet == sandbox.NetPasta {
		// pasta is passt under another name and picks its mode from argv[0]:
		// the symlink must not be resolved.
		if sb.pasta, err = lookToolAs(s.Pasta); err != nil {
			return unavailable("pasta (--sandbox-net %s): %v", s.Net, err)
		}
		if sb.nft, err = lookTool(s.Nft); err != nil {
			return unavailable("nft (--sandbox-net %s): %v", s.Net, err)
		}
	}
	if s.limits() {
		if sb.systemdRun, err = lookTool(s.SystemdRun); err != nil {
			return unavailable("systemd-run (limits): %v", err)
		}
	}
	if s.Credential != CredentialNone {
		src, err := sandbox.CheckCredential(credOptions(*opt))
		if err != nil {
			return unavailable("%v", err)
		}
		sb.credSource = src
	}
	if err := probeSandbox(ctx, *opt, sb); err != nil {
		return err
	}
	opt.sb = sb
	return nil
}

// probeSandbox runs the backend's probe in throwaway directories outside
// the state directory.
func probeSandbox(ctx context.Context, opt Options, sb *sandboxSetup) error {
	home, err := os.MkdirTemp("", "gosplan-sandbox-probe-home-*")
	if err != nil {
		return unavailable("probe: %v", err)
	}
	defer removeTree(home)
	work, err := os.MkdirTemp("", "gosplan-sandbox-probe-work-*")
	if err != nil {
		return unavailable("probe: %v", err)
	}
	defer removeTree(work)
	p := sb.baseProfile(opt, sb.net)
	p.Workdir, p.Home = work, home
	p.Mounts = extraMounts(opt.SandboxOpts)
	if opt.SandboxOpts.limits() {
		p.Scope = sb.scope(opt, "gosplan-probe-"+strconv.Itoa(os.Getpid()))
	}
	caps, err := (sandbox.Bwrap{}).Probe(ctx, p, sb.claude, opt.SandboxOpts.Net, opt.SandboxOpts.limits())
	if err != nil {
		return unavailable("%v", err)
	}
	if opt.SandboxOpts.Net == NetAuto {
		switch caps.Net {
		case sandbox.NetPasta, sandbox.NetNone:
			sb.net = caps.Net
		default:
			// auto never becomes host (IC-NET-AUTO).
			return unavailable("--sandbox-net auto: the probe resolved network %q", caps.Net)
		}
		if opt.SandboxOpts.VerifyNet == NetSame {
			sb.verifyNet = sb.net
		}
	}
	if caps.Claude != "" {
		sb.claude = caps.Claude
	}
	if sb.verifyNet == sandbox.NetPasta && sb.net != sandbox.NetPasta {
		vp := p
		vp.Net = sandbox.NetPasta
		if _, err := (sandbox.Bwrap{}).Probe(ctx, vp, sb.claude, sandbox.NetPasta, false); err != nil {
			return unavailable("--sandbox-verify-net pasta: %v", err)
		}
	}
	return nil
}

// baseProfile is the part every profile shares.
func (sb *sandboxSetup) baseProfile(opt Options, net string) sandbox.Profile {
	return sandbox.Profile{
		Bwrap: sb.bwrap, System: sb.system, Net: net, Pasta: sb.pasta, Nft: sb.nft,
		UID: sb.uid, GID: sb.gid, Shim: sb.shim, RulesFile: sb.rules, RootRO: true,
	}
}

// scope is the systemd scope of one launch, nil without limits.
func (sb *sandboxSetup) scope(opt Options, unit string) *sandbox.Scope {
	s := opt.SandboxOpts
	if !s.limits() {
		return nil
	}
	return &sandbox.Scope{SystemdRun: sb.systemdRun, Unit: unit, MemoryMax: s.MemoryMax, TasksMax: s.TasksMax}
}

// scopeUnit is gosplan-<run>-<task>-<attempt>[-<suffix>] (spec §3.4).
func scopeUnit(run, task string, attempt int, suffix string) string {
	u := "gosplan-" + run + "-" + task + "-" + strconv.Itoa(attempt)
	if suffix != "" {
		u += "-" + suffix
	}
	return u
}

// objectStore is the project's object store, mounted read-only at its host
// path (worker, extract).
func objectStore(opt Options) sandbox.Mount {
	p := filepath.Join(opt.Project, ".git", "objects")
	return sandbox.Mount{Src: p, Dst: p}
}

// homeRoot is <run dir>/home/<task>, created 0700.
func homeRoot(runDir, task string) (string, error) {
	d := filepath.Join(runDir, "home", task)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return "", err
	}
	return d, nil
}

// workerProfile is the worker profile of spec §3.3: the workspace RW, the
// home <run dir>/home/<task>/<attempt>/ (new, never reused), the object
// store RO, --sandbox-net, the extra mounts.
func workerProfile(opt Options, sb *sandboxSetup, run, runDir, task string, attempt int, workdir string) (sandbox.Profile, error) {
	root, err := homeRoot(runDir, task)
	if err != nil {
		return sandbox.Profile{}, err
	}
	home := filepath.Join(root, strconv.Itoa(attempt))
	if err := os.Mkdir(home, 0o700); err != nil {
		return sandbox.Profile{}, fmt.Errorf("sandbox home: %w", err)
	}
	p := sb.baseProfile(opt, sb.net)
	p.Workdir, p.Home = workdir, home
	p.Mounts = append([]sandbox.Mount{objectStore(opt)}, extraMounts(opt.SandboxOpts)...)
	p.Scope = sb.scope(opt, scopeUnit(run, task, attempt, ""))
	return p, nil
}

// scopePrefix is a scope glob's longest literal directory prefix
// (OPERATION_STAMINA). Split on "/", it is the segments before the first
// that holds a glob metacharacter (*, ?, [, { or \). When no segment does
// (a literal path) it is every segment but the last: the directory that
// holds the named file. "" is the workdir itself (README.md, **/*.go).
func scopePrefix(glob string) string {
	segs := strings.Split(filepath.ToSlash(glob), "/")
	n := len(segs) - 1 // a literal path: the directory of the named file
	for i, seg := range segs {
		if strings.ContainsAny(seg, "*?[{\\") {
			n = i
			break
		}
	}
	return strings.Join(segs[:n], "/")
}

// scopeWriteDir resolves prefix in the workspace, from the workdir down, one
// segment at a time with os.Lstat, and returns the last directory it
// reached: it stops at the first segment that is missing, is not a directory
// or is a symlink (the bind would follow a link to wherever it points on
// the host, and a committed symlink is worker-controlled). The nearest
// existing ancestor stands in for a directory that does not exist yet. The
// walk never leaves the workspace: a `..` segment stops it as well, and a
// result outside the workdir is an error, never a bind.
func scopeWriteDir(workdir, prefix string) string {
	dir := workdir
	if prefix == "" {
		return dir
	}
	for _, seg := range strings.Split(prefix, "/") {
		if seg == ".." {
			return dir
		}
		next := filepath.Join(dir, seg)
		fi, err := os.Lstat(next)
		if err != nil || !fi.IsDir() {
			return dir
		}
		dir = next
	}
	return dir
}

// scopeWritableDirs is what a task with these scope globs may write in its
// workspace: all is true when the whole workspace is writable (a prefix
// that is the workspace root), else dirs holds .git (so commits work) and
// the scope's directories, sorted, without duplicates or a directory inside
// another. dirs is nil when all is true.
func scopeWritableDirs(workdir string, globs []string) (dirs []string, all bool, err error) {
	var found []string
	for _, g := range globs {
		d := filepath.Clean(scopeWriteDir(workdir, scopePrefix(g)))
		if d == filepath.Clean(workdir) {
			return nil, true, nil
		}
		if !underPath(d, filepath.Clean(workdir)) {
			return nil, false, fmt.Errorf("sandbox: scope mount: scope %q is outside the workspace %s", g, workdir)
		}
		found = append(found, d)
	}
	// .git is bound read-write by its own path: it must be a real
	// directory, never a link the bind would follow.
	git := filepath.Join(workdir, ".git")
	fi, err := os.Lstat(git)
	if err != nil {
		return nil, false, fmt.Errorf("sandbox: scope mount: %s: %w", git, err)
	}
	if !fi.IsDir() {
		return nil, false, fmt.Errorf("sandbox: scope mount: %s is not a directory", git)
	}
	found = append(found, git)
	sort.Strings(found)
	for _, d := range found {
		if !slices.ContainsFunc(dirs, func(kept string) bool { return underPath(d, kept) }) {
			dirs = append(dirs, d)
		}
	}
	return dirs, false, nil
}

// underPath reports whether path is dir or lies below it.
func underPath(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, dir+string(os.PathSeparator))
}

// applyScopeMount makes the profile of a scoped worker: the workspace
// read-only, with .git and the scope's directories bound read-write.
// p is left as it is when the scope resolves to the whole workspace.
func applyScopeMount(p *sandbox.Profile, workdir string, globs []string) error {
	dirs, all, err := scopeWritableDirs(workdir, globs)
	if err != nil {
		return err
	}
	if all {
		return nil
	}
	p.WorkdirRO, p.RWBinds = true, dirs
	return nil
}

// extractProfile is the extract profile of spec §3.3: the workspace RO, a
// new empty home, the object store RO, no network, the out dir
// <run dir>/extract/<task>/<attempt>/ RW, no extra mounts.
func extractProfile(opt Options, sb *sandboxSetup, run, runDir, task string, attempt int, workdir, out string) (sandbox.Profile, error) {
	root, err := homeRoot(runDir, task)
	if err != nil {
		return sandbox.Profile{}, err
	}
	home, err := os.MkdirTemp(root, strconv.Itoa(attempt)+"-extract-")
	if err != nil {
		return sandbox.Profile{}, fmt.Errorf("sandbox home: %w", err)
	}
	if out == "" {
		out = filepath.Join(runDir, "extract", task, strconv.Itoa(attempt))
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		return sandbox.Profile{}, err
	}
	p := sb.baseProfile(opt, sandbox.NetNone)
	p.Workdir, p.WorkdirRO, p.Home = workdir, true, home
	p.Mounts = []sandbox.Mount{objectStore(opt), {Src: out, Dst: out, RW: true}}
	p.Scope = sb.scope(opt, scopeUnit(run, task, attempt, "extract"))
	return p, nil
}

// verifyProfileTemplate is the verify profile of spec §3.3 without its
// per-command parts: the verifier sets Workdir (its fresh export), Home and
// HomeDst (its fresh home at its host path), ROBinds and appends "-<seq>"
// to the scope unit. No object store, --sandbox-verify-net, extra mounts,
// then the verify sockets; PassEnv is the --sandbox-verify-env names.
func verifyProfileTemplate(opt Options, sb *sandboxSetup, run, task string, attempt int) sandbox.Profile {
	p := sb.baseProfile(opt, sb.verifyNet)
	p.Mounts = append(extraMounts(opt.SandboxOpts), verifySocketMounts(opt.SandboxOpts)...)
	p.PassEnv = verifyPassEnv(opt.SandboxOpts)
	p.Scope = sb.scope(opt, scopeUnit(run, task, attempt, "verify"))
	return p
}

// verifyUnit is the scope unit of verify command seq.
func verifyUnit(run, task string, attempt, seq int) string {
	return scopeUnit(run, task, attempt, "verify-"+strconv.Itoa(seq))
}

// mutationProfile is the mutation profile of spec §3.3: the mutation tree
// RW, a new empty home, no object store, --sandbox-verify-net, the extra
// mounts, the verify sockets, gremlins' config RO and its output dir RW at
// their host paths; PassEnv is the --sandbox-verify-env names.
func mutationProfile(opt Options, sb *sandboxSetup, run, runDir, task string, attempt int, tree, config, outDir string) (sandbox.Profile, error) {
	root, err := homeRoot(runDir, task)
	if err != nil {
		return sandbox.Profile{}, err
	}
	home, err := os.MkdirTemp(root, strconv.Itoa(attempt)+"-mutation-")
	if err != nil {
		return sandbox.Profile{}, fmt.Errorf("sandbox home: %w", err)
	}
	p := sb.baseProfile(opt, sb.verifyNet)
	p.Workdir, p.Home = tree, home
	p.Mounts = append(extraMounts(opt.SandboxOpts), verifySocketMounts(opt.SandboxOpts)...)
	p.PassEnv = verifyPassEnv(opt.SandboxOpts)
	if config != "" {
		p.Mounts = append(p.Mounts, sandbox.Mount{Src: config, Dst: config})
	}
	if outDir != "" {
		if err := os.MkdirAll(outDir, 0o700); err != nil {
			return sandbox.Profile{}, err
		}
		p.Mounts = append(p.Mounts, sandbox.Mount{Src: outDir, Dst: outDir, RW: true})
	}
	p.Scope = sb.scope(opt, scopeUnit(run, task, attempt, "mutation"))
	return p, nil
}

// removeTree removes a sandbox home: homes hold 0555 Go module caches, so
// every directory is made writable first. Symlinks are never followed.
func removeTree(dir string) error {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// envValue returns the value of name in env.
func envValue(env []string, name string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(env[i], "="); ok && k == name {
			return v, true
		}
	}
	return "", false
}

// sandboxLauncher runs each worker through sandbox.Argv (spec §3, §6.5). Its
// next is attemptLauncher (whose next is the driver), so the argv recorded
// in <task>.<n>.argv.json is the sandboxed one, which holds no secret.
type sandboxLauncher struct {
	next     core.Launcher
	claude   string                                                // absolute, replaces req.Argv[0]
	envNames []string                                              // --sandbox-env
	profile  func(req core.LaunchRequest) (sandbox.Profile, error) // the worker profile of the attempt
	cred     func(ctx context.Context) (sandbox.Credential, error) // nil: credential none
	argv     func(p sandbox.Profile, inner []string) ([]string, error)
	environ  func() []string     // the orchestrator's environment
	onSource func(source string) // the credential source used (sandbox.json)
}

// Launch implements core.Launcher.
func (l sandboxLauncher) Launch(ctx context.Context, req core.LaunchRequest) (core.Handle, error) {
	if len(req.Argv) == 0 {
		return nil, errors.New("sandbox: empty worker argv")
	}
	p, err := l.profile(req)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (core.Handle, error) {
		_ = removeTree(p.Home)
		return nil, err
	}
	// The attempt's result directory, at its host path, is the one
	// read-write directory of the state dir in the worker's view: the only
	// thing mounted under it, and only what the request names.
	if v, ok := envValue(req.Env, resultFileEnv); ok && v != "" {
		d := filepath.Dir(v)
		p.Mounts = append(slices.Clone(p.Mounts), sandbox.Mount{Src: d, Dst: d, RW: true})
	}
	environ := os.Environ
	if l.environ != nil {
		environ = l.environ
	}
	base := environ()
	pathEnv, _ := envValue(base, "PATH")
	view := append(append([]sandbox.Mount(nil), p.System...), p.Mounts...)
	set := []string{"HOME=" + sandbox.DefaultHomeDst, "PATH=" + sandbox.ViewPath(pathEnv, view)}
	for _, n := range []string{"GOSPLAN_RUN", "GOSPLAN_TASK", "GOSPLAN_ATTEMPT", driver.EnvNonce, resultFileEnv} {
		if v, ok := envValue(req.Env, n); ok {
			set = append(set, n+"="+v)
		}
	}
	if l.cred != nil {
		c, err := l.cred(ctx)
		if err != nil {
			return fail(err)
		}
		if c.Name != "" {
			set = append(set, c.Name+"="+c.Value)
		}
		if l.onSource != nil && c.Source != "" {
			l.onSource(c.Source)
		}
	}
	if p.Scope != nil {
		// systemd-run --user needs the user bus; Argv keeps both out of
		// the inside with --unsetenv (spec §3.4).
		for _, n := range []string{"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"} {
			if v, ok := envValue(base, n); ok && v != "" {
				set = append(set, n+"="+v)
			}
		}
	}
	inner := append([]string{l.claude}, req.Argv[1:]...)
	argvFn := l.argv
	if argvFn == nil {
		argvFn = sandbox.Argv
	}
	argv, err := argvFn(p, inner)
	if err != nil {
		return fail(err)
	}
	req.Argv = argv
	req.Env = sandbox.WorkerEnv(base, l.envNames, set)
	h, err := l.next.Launch(ctx, req)
	if err != nil {
		return fail(err)
	}
	return &homeHandle{Handle: h, home: p.Home}, nil
}

// homeHandle removes the attempt's home once the worker has been waited for.
type homeHandle struct {
	core.Handle
	home string
	once sync.Once
}

func (h *homeHandle) Wait() core.Exit {
	e := h.Handle.Wait()
	h.once.Do(func() { _ = removeTree(h.home) })
	return e
}

// newSandboxLauncher is the worker launcher of a sandboxed run (wired by
// 3.a through sandboxConfig, as sandboxLauncher{next: attemptLauncher{next:
// driver.Exec{}}}).
func newSandboxLauncher(opt Options, sb *sandboxSetup, run, runDir string, next core.Launcher, onSource func(string)) sandboxLauncher {
	scopes := sidecarScopes(opt.spec) // from the spec in memory: a launcher without one has none
	l := sandboxLauncher{
		next: next, claude: sb.claude, envNames: opt.SandboxOpts.Env, onSource: onSource,
		profile: func(req core.LaunchRequest) (sandbox.Profile, error) {
			p, err := workerProfile(opt, sb, run, runDir, req.Ref.Task, req.Ref.Attempt, req.Dir)
			if err != nil {
				return p, err
			}
			// Write scope by the mount (OPERATION_STAMINA): a task with a
			// scope writes only .git and its scope's directories. Coarser
			// than the verifier's scope gate on purpose (directories, so a
			// file can be replaced by rename): it stops waste early, the
			// gate stays the check.
			if globs := scopes[req.Ref.Task]; len(globs) > 0 {
				if err := applyScopeMount(&p, req.Dir, globs); err != nil {
					return sandbox.Profile{}, err
				}
			}
			return p, nil
		},
	}
	if opt.SandboxOpts.Credential != CredentialNone {
		co := credOptions(opt)
		l.cred = func(ctx context.Context) (sandbox.Credential, error) { return sandbox.ResolveCredential(ctx, co) }
	}
	return l
}

// sandboxEnvBase is the commit whose [env] a new non-continuation run
// applies; "" when the base needs the state DB (resume, continuation).
func sandboxEnvBase(ctx context.Context, opt Options) (string, error) {
	if opt.RunID != "" || opt.OnRun != "" || opt.Continue != "" {
		return "", nil
	}
	return (wt.Git{}).ResolveCommit(ctx, opt.Project, opt.BaseRef)
}

// startSandbox runs before state.Open: the resume mode check, the off line,
// and for a sandboxed new run [env] and the decision (a resume or a
// continuation decides in prepareEnv, after [env] of its base, before
// anything of the run is written).
func startSandbox(ctx context.Context, opt *Options) error {
	if opt.RunID != "" {
		prev, err := readSandboxMode(filepath.Join(opt.StateDir, "runs", opt.RunID))
		if err != nil {
			return err
		}
		if prev != opt.sandboxMode() {
			return fmt.Errorf("run %s was started with --sandbox %s; resuming it with --sandbox %s is refused", opt.RunID, prev, opt.sandboxMode())
		}
	}
	if opt.sandboxMode() == SandboxOff {
		if opt.Sandbox == SandboxOff {
			fmt.Fprintln(opt.Stderr, UnsandboxedLine)
		}
		return nil
	}
	base, err := sandboxEnvBase(ctx, *opt)
	if err != nil {
		return err
	}
	if base == "" {
		// The run's base is in gosplan.db: it must exist already.
		if _, err := os.Stat(filepath.Join(opt.StateDir, "gosplan.db")); err != nil {
			return fmt.Errorf("no state database in %s: %w", opt.StateDir, err)
		}
		return nil
	}
	e, err := LoadEnvConfig(opt.Project, base)
	if err != nil {
		return err
	}
	for _, n := range applyEnv(opt, e) {
		fmt.Fprintf(opt.Stderr, "gosplan run: env: %s\n", n)
	}
	opt.envApplied = true
	return decideSandbox(ctx, opt)
}

// DryRunSandbox prints the resolved sandbox profile of a new run (spec §8,
// --dry-run --project with the sandbox on) after running the probe. It
// writes nothing; a refusal is printed, not returned.
func DryRunSandbox(ctx context.Context, opt Options, w io.Writer) error {
	opt, err := opt.withDefaults()
	if err != nil {
		return err
	}
	if opt.sandboxMode() != SandboxOn {
		fmt.Fprintln(w, "sandbox: off")
		return nil
	}
	base, err := (wt.Git{}).ResolveCommit(ctx, opt.Project, opt.BaseRef)
	if err != nil {
		fmt.Fprintf(w, "sandbox: probe skipped: %v\n", err)
		return nil
	}
	e, err := LoadEnvConfig(opt.Project, base)
	if err != nil {
		return err
	}
	applyEnv(&opt, e)
	if err := decideSandbox(ctx, &opt); err != nil {
		fmt.Fprintf(w, "sandbox: on: %v\n", err)
		return nil
	}
	sb, s := opt.sb, opt.SandboxOpts
	fmt.Fprintf(w, "sandbox: on (bwrap %s, shim %s, claude %s)\n", sb.bwrap, sb.shim, sb.claude)
	fmt.Fprintln(w, "  mounts:")
	view := append(append([]sandbox.Mount(nil), sb.system...), objectStore(opt))
	view = append(view, extraMounts(s)...)
	for _, m := range view {
		mode := "ro"
		switch {
		case m.Symlink:
			mode = "symlink -> " + m.Src
		case m.RW:
			mode = "rw"
		}
		fmt.Fprintf(w, "    %s (%s)\n", m.Dst, mode)
	}
	fmt.Fprintf(w, "    %s (rw, the attempt's home)\n    the workspace at its host path (rw)\n", sandbox.DefaultHomeDst)
	names := append(append([]string{"HOME", "PATH", "GOSPLAN_RUN", "GOSPLAN_TASK", "GOSPLAN_ATTEMPT", driver.EnvNonce, resultFileEnv},
		sandbox.FixedEnv...), s.Env...)
	fmt.Fprintf(w, "  env names: %s\n", strings.Join(names, " "))
	if len(s.VerifySockets) > 0 {
		fmt.Fprintf(w, "  verify sockets: %s\n", strings.Join(s.VerifySockets, " "))
	}
	if len(s.VerifyEnv) > 0 {
		fmt.Fprintf(w, "  verify env names: %s\n", strings.Join(s.VerifyEnv, " "))
	}
	cred := s.Credential
	if sb.credSource != "" {
		cred += " (" + sb.credSource + ")"
	}
	fmt.Fprintf(w, "  credential: %s\n", cred)
	fmt.Fprintf(w, "  net: %s, verify net: %s\n", sb.net, sb.verifyNet)
	if sb.net == sandbox.NetPasta || sb.verifyNet == sandbox.NetPasta {
		deny, err := sandbox.DenyList(s.NetDeny)
		if err != nil {
			fmt.Fprintf(w, "  net deny: %v\n", err)
		} else {
			sorted := append([]string(nil), deny...)
			sort.Strings(sorted)
			fmt.Fprintf(w, "  net deny: %s\n", strings.Join(sorted, " "))
		}
	}
	limits := "none"
	if s.limits() {
		limits = fmt.Sprintf("memory-max %q, tasks-max %q (systemd-run %s)", s.MemoryMax, s.TasksMax, sb.systemdRun)
	}
	fmt.Fprintf(w, "  limits: %s\n", limits)
	return nil
}
