package speclint

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/MaxwellIsaacs/gosplan/internal/spec"
	"github.com/MaxwellIsaacs/gosplan/internal/verify"
)

// Base lints the protected files at commit base of the project with File,
// using the protected globs of the project's nightrunner.toml at base.
func Base(project, base string, sp *spec.Spec) ([]Finding, error) {
	r := gitx.Repo{Dir: project}
	cfg, err := verify.LoadConfig(r, base)
	if err != nil {
		return nil, err
	}
	globs := cfg.Protected()
	out, err := r.Command("ls-tree", "-r", "-z", "--name-only", base).Output()
	if err != nil {
		return nil, fmt.Errorf("speclint: ls-tree %s: %w", base, err)
	}
	var fs []Finding
	for _, p := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if p == "" || !Protected(globs, p) || strings.Contains(p, "/testdata/") || strings.HasPrefix(p, "testdata/") {
			continue // testdata is data, not tests
		}
		b, err := r.Command("show", base+":"+p).Output()
		if err != nil {
			return nil, fmt.Errorf("speclint: show %s:%s: %w", base, p, err)
		}
		if bytes.IndexByte(b, 0) >= 0 || !MayAssert(b) {
			continue // binary, or nothing to find
		}
		fs = append(fs, File(sp, p, b)...)
	}
	return fs, nil
}
