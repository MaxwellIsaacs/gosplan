package verify

import (
	"context"
	"sort"
	"strings"

	"encoding/json"
	"errors"
	"fmt"
	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/bmatcuk/doublestar/v4"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
)

// sandboxTemplate is the profile every runCommand of this process runs in
// (nil = off). One `gosplan verify` process verifies one attempt, so a
// package-level setting keeps Options unchanged.
var sandboxTemplate atomic.Pointer[sandbox.Profile]

// UseSandbox makes every later runCommand in this process run inside p
// (a template: Workdir, Home, HomeDst are set per command). nil = off.
// When p has no Shim, the running gosplan binary (symlinks evaluated) is
// used; if it cannot be found the shim stays empty and every command
// reports a SandboxErr.
func UseSandbox(p *sandbox.Profile) {
	if p == nil {
		sandboxTemplate.Store(nil)
		return
	}
	cp := *p
	if cp.Shim == "" {
		if exe, err := os.Executable(); err == nil {
			if r, err := filepath.EvalSymlinks(exe); err == nil {
				cp.Shim = r
			}
		}
	}
	sandboxTemplate.Store(&cp)
}

// LoadSandboxProfile reads and validates a profile file written by gosplan run.
func LoadSandboxProfile(path string) (*sandbox.Profile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("sandbox profile: %w", err)
	}
	var p sandbox.Profile
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("sandbox profile %s: %w", path, err)
	}
	if p.Bwrap == "" || !filepath.IsAbs(p.Bwrap) {
		return nil, fmt.Errorf("sandbox profile %s: bwrap %q is not an absolute path", path, p.Bwrap)
	}
	switch p.Net {
	case sandbox.NetHost, sandbox.NetNone, sandbox.NetPasta:
	default:
		return nil, errors.New("sandbox profile " + path + ": net is not one of host|none|pasta")
	}
	return &p, nil
}

// freshExport makes one command's own export of head and its own home. An
// export failure is exportErr (a gate failure); anything else is infra.
// Nothing is left behind on error.
func freshExport(ctx context.Context, owned gitx.Owned, headSHA, workParent string) (tree, home string, exportErr, infra error) {
	tree, err := os.MkdirTemp(workParent, "gosplan-export-*")
	if err != nil {
		return "", "", nil, fmt.Errorf("verify: export dir: %w", err)
	}
	home, err = os.MkdirTemp(workParent, "gosplan-home-*")
	if err != nil {
		os.RemoveAll(tree)
		return "", "", nil, fmt.Errorf("verify: home dir: %w", err)
	}
	if err := owned.Export(headSHA, tree); err != nil {
		os.RemoveAll(tree)
		os.RemoveAll(home)
		if ctx.Err() != nil {
			return "", "", nil, fmt.Errorf("verify: interrupted during export: %w", ctx.Err())
		}
		return "", "", err, nil
	}
	return tree, home, nil, nil
}

// readOnlyPaths returns the absolute paths inside tree that the locked and
// protected globs match: a glob of the form <dir>/** becomes <dir> once,
// other matches are the files themselves. Symlinks are skipped (a bind
// would follow them out of the export).
func readOnlyPaths(tree string, globs []string) []string {
	fsys := os.DirFS(tree)
	seen := map[string]bool{}
	var out []string
	add := func(rel string) {
		if rel == "." || seen[rel] {
			return
		}
		abs := filepath.Join(tree, filepath.FromSlash(rel))
		fi, err := os.Lstat(abs)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 {
			return
		}
		seen[rel] = true
		out = append(out, abs)
	}
	for _, g := range globs {
		if dirGlob, ok := strings.CutSuffix(g, "/**"); ok {
			ms, _ := doublestar.Glob(fsys, dirGlob)
			for _, m := range ms {
				if fi, err := os.Lstat(filepath.Join(tree, filepath.FromSlash(m))); err == nil && fi.IsDir() {
					add(m)
				}
			}
			continue
		}
		ms, _ := doublestar.Glob(fsys, g)
		for _, m := range ms {
			add(m)
		}
	}
	sort.Strings(out)
	return out
}
