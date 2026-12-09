package runner

// The verify cache (OPERATION_TOUCHSTONE): `gosplan verify --cache DIR`
// across runs, for verifies and for merge and tip gate runs.
//
// Where: <state>/verify-cache/<partition>/, in the state directory. With the
// sandbox on it is outside every worker's and every verify command's view.
// Nothing is written anywhere else.
//
// Key: verify's own cacheKey (the tree, the gate commands with their
// timeouts, the protected, locked and scope globs, CacheVersion) inside a
// partition that hashes two binaries, the PATH gate commands get with each
// entry's resolved directory and its mtime (pathDirs), and the run's verify
// sandbox profile with its run-specific fields normalised. The two binaries
// are the gosplan that runs `gosplan verify` (--gosplan-bin, or [env]
// gosplan) and the shim gate commands run under: the profile's Shim, which
// is the running `gosplan run` (with the sandbox off, the running binary,
// in which merge and tip gate runs execute). They differ whenever
// --gosplan-bin is not the running binary, and either one decides how a
// gate command runs, so an entry written under one pair is never served
// to another.
//
// What a hit trusts: that the entry was written by a verify (or a gate run)
// of that tree under the same commands, globs, binary, PATH and sandbox
// profile, and that nothing wrote the cache dir since. With the sandbox on,
// no worker or verify command can reach the state dir. With --sandbox off
// and --verify-cache on, every worker runs as the operator's uid and can
// write <state>/verify-cache, and the state_tampered checks cover gosplan.db
// and events.jsonl, not the cache: a hit then trusts the workers. That is
// why auto is off without the sandbox. Likewise, a worker of an earlier
// --sandbox off run on the same state dir could have written an entry into
// a sandboxed partition before this run started.
//
// The toolchain is in the key only through PATH: a NixOS generation switch
// changes an entry's resolved directory, and a package manager that
// installs or replaces a program by rename (pacman, apt, nix profiles)
// changes its directory's mtime. Not in the key: a toolchain a gate
// fetches at run time (nix shell nixpkgs#go; verify.go's package comment
// says so) and files outside the PATH directories, such as a shared
// library upgraded in place. After such an upgrade use --verify-cache off
// or delete <state>/verify-cache.
//
// A resume's re-verification of a passed task never uses the cache: it is
// the tamper check (reconcile.Config.CachedVerifier vs Verifier).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/MaxwellIsaacs/gosplan/internal/reconcile"
	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
	"github.com/MaxwellIsaacs/gosplan/internal/verify"
	"github.com/MaxwellIsaacs/gosplan/internal/verifyexec"
)

// Verify cache modes (--verify-cache).
const (
	VerifyCacheAuto = "auto" // on with the sandbox, off without it
	VerifyCacheOn   = "on"
	VerifyCacheOff  = "off"
)

// verifyCacheSchema versions the partition document.
const verifyCacheSchema = "gosplan.verify-cache/v3"

// verifyCacheDir is the cache root inside the state dir.
const verifyCacheDir = "verify-cache"

// verifyCacheOn resolves --verify-cache: auto (or "") is on exactly when the
// sandbox is on.
func verifyCacheOn(opt Options) bool {
	switch opt.VerifyCache {
	case VerifyCacheOn:
		return true
	case VerifyCacheOff:
		return false
	}
	return opt.sandboxOn()
}

// fileSHA256 is the lowercase hex sha256 of a file's content.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// normaliseProfile is the verify profile template without its run-specific
// fields: the scope unit cleared (it names the run), the rules file replaced
// by the sha256 of its content (its path is in the run dir), the shim
// cleared (the partition hashes the shim binary's content, shim_sha256;
// its path is not in the document).
func normaliseProfile(p sandbox.Profile) (sandbox.Profile, error) {
	if p.Scope != nil {
		sc := *p.Scope
		sc.Unit = ""
		p.Scope = &sc
	}
	if p.RulesFile != "" {
		sum, err := fileSHA256(p.RulesFile)
		if err != nil {
			return p, fmt.Errorf("verify cache: rules file: %w", err)
		}
		p.RulesFile = "sha256:" + sum
	}
	p.Shim = ""
	return p, nil
}

// pathDir is one PATH entry as the partition records it: the entry, the
// directory it resolves to and that directory's mtime. Real is "" and
// MtimeNS 0 for an entry that does not resolve.
type pathDir struct {
	Dir     string `json:"dir"`
	Real    string `json:"real"`
	MtimeNS int64  `json:"mtime_ns"`
}

// pathDirs resolves every entry of path (symlinks evaluated) and stats it.
func pathDirs(path string) []pathDir {
	var out []pathDir
	for _, d := range filepath.SplitList(path) {
		pd := pathDir{Dir: d}
		if real, err := filepath.EvalSymlinks(d); err == nil {
			if fi, err := os.Stat(real); err == nil {
				pd.Real, pd.MtimeNS = real, fi.ModTime().UnixNano()
			}
		}
		out = append(out, pd)
	}
	return out
}

// verifyCachePartition is verifyCachePartitionShim with the verifier
// binary standing in for the shim: bin is hashed as both. The profile's
// Shim path never changes the result (normaliseProfile clears it).
func verifyCachePartition(bin, path string, profile *sandbox.Profile) (string, error) {
	return verifyCachePartitionShim(bin, bin, path, profile)
}

// verifyCachePartitionShim is the partition name: the lowercase hex sha256
// of the canonical JSON document verifyCacheDoc builds. bin is the gosplan
// binary that runs verify, shim the binary gate commands run under (the
// profile's shim; with the sandbox off, the running gosplan), both with
// symlinks evaluated before hashing. path is the PATH gate commands get,
// profile the run's verify profile template (nil: sandbox off).
func verifyCachePartitionShim(bin, shim, path string, profile *sandbox.Profile) (string, error) {
	blob, err := verifyCacheDoc(bin, shim, path, profile)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(blob)
	return hex.EncodeToString(sum[:]), nil
}

// binarySHA256 hashes the file at path with symlinks evaluated; errors name
// what (e.g. "gosplan binary").
func binarySHA256(what, path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("verify cache: %s: %w", what, err)
	}
	sum, err := fileSHA256(real)
	if err != nil {
		return "", fmt.Errorf("verify cache: %s: %w", what, err)
	}
	return sum, nil
}

// verifyCacheDoc is the canonical partition document {"schema",
// "gosplan_sha256", "shim_sha256", "path", "path_dirs", "sandbox"}.
func verifyCacheDoc(bin, shim, path string, profile *sandbox.Profile) ([]byte, error) {
	binSum, err := binarySHA256("gosplan binary", bin)
	if err != nil {
		return nil, err
	}
	shimSum, err := binarySHA256("shim binary", shim)
	if err != nil {
		return nil, err
	}
	var sb any = "off"
	if profile != nil {
		p, err := normaliseProfile(*profile)
		if err != nil {
			return nil, err
		}
		sb = p
	}
	// Struct fields marshal in declaration order: the document is canonical.
	return json.Marshal(struct {
		Schema   string    `json:"schema"`
		Gosplan  string    `json:"gosplan_sha256"`
		Shim     string    `json:"shim_sha256"`
		Path     string    `json:"path"`
		PathDirs []pathDir `json:"path_dirs"`
		Sandbox  any       `json:"sandbox"`
	}{verifyCacheSchema, binSum, shimSum, path, pathDirs(path), sb})
}

// verifyCacheShim is the binary gate commands run under: the profile's Shim
// (the running orchestrator, as newSandboxSetup set it) with a profile;
// without one, the running orchestrator itself, in which merge and tip
// gate runs execute.
//
// A profile Shim path that does not exist names no binary anything can run
// under: bwrap cannot bind a missing source, so every launch of that
// profile fails before a gate command runs and none can write an entry.
// The binary that still executes gate code then is the running
// orchestrator (merge and tip gate runs), so it is the one hashed. Any
// other error reading the profile's shim (a permission error, a symlink
// loop) is returned: the cache is off for the run.
func verifyCacheShim(prof *sandbox.Profile) (string, error) {
	if prof != nil {
		if _, err := os.Stat(prof.Shim); prof.Shim != "" && !errors.Is(err, fs.ErrNotExist) {
			return prof.Shim, nil
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("verify cache: shim binary: %w", err)
	}
	return exe, nil
}

// verifyCachePath is <state>/verify-cache/<partition> for this run, "" when
// the cache is off or cannot be keyed (then a warning goes to stderr and
// the run verifies uncached). profilePath is the run's verify profile file
// ("" = sandbox off).
func verifyCachePath(opt Options, profilePath string) string {
	if !verifyCacheOn(opt) {
		return ""
	}
	warn := opt.Stderr
	if warn == nil {
		warn = io.Discard
	}
	var prof *sandbox.Profile
	if profilePath != "" {
		p, err := verify.LoadSandboxProfile(profilePath)
		if err != nil {
			fmt.Fprintf(warn, "gosplan run: warning: verify cache off: %v\n", err)
			return ""
		}
		prof = p
	}
	shim, err := verifyCacheShim(prof)
	if err != nil {
		fmt.Fprintf(warn, "gosplan run: warning: verify cache off: %v\n", err)
		return ""
	}
	part, err := verifyCachePartitionShim(opt.GosplanBin, shim, verify.CommandPath(), prof)
	if err != nil {
		fmt.Fprintf(warn, "gosplan run: warning: verify cache off: %v\n", err)
		return ""
	}
	return filepath.Join(opt.StateDir, verifyCacheDir, part)
}

// applyVerifyCache sets cfg.CachedVerifier (a copy of the uncached
// verifyexec.Exec in cfg.Verifier with CacheDir) when the cache is on, and
// returns the cache dir ("" = off). cfg.Verifier stays uncached: resume
// re-verifies with it.
func applyVerifyCache(opt Options, cfg *reconcile.Config, profilePath string) string {
	cfg.CachedVerifier = nil
	ex, ok := cfg.Verifier.(verifyexec.Exec)
	if !ok {
		return ""
	}
	dir := verifyCachePath(opt, profilePath)
	if dir == "" {
		return ""
	}
	ex.CacheDir = dir
	cfg.CachedVerifier = ex
	return dir
}
