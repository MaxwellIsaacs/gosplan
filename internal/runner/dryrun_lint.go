package runner

import (
	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/MaxwellIsaacs/gosplan/internal/spec"
	"github.com/MaxwellIsaacs/gosplan/internal/speclint"
	"github.com/MaxwellIsaacs/gosplan/internal/verify"
)

// advisoryLint returns the base-aware advisory findings for opt.spec at
// base: exact-set pins over the protected files. They never refuse a run.
func advisoryLint(opt Options, base string) ([]speclint.ScopeFinding, error) {
	if opt.spec == nil {
		return nil, nil
	}
	return AdvisoryLint(opt.Project, base, opt.spec)
}

// AdvisoryLint is the base-aware advisory lint of sp at commit base of
// project (`gosplan lint-spec --project` prints it too): exact-set pins
// over the protected files of the base tree, with the protected and locked
// globs of the project's nightrunner.toml at base.
func AdvisoryLint(project, base string, sp *spec.Spec) ([]speclint.ScopeFinding, error) {
	cfg, err := verify.LoadConfig(gitx.Repo{Dir: project}, base)
	if err != nil {
		return nil, err
	}
	tree, err := speclint.GitTree(project, base)
	if err != nil {
		return nil, err
	}
	return speclint.ExactSetPinsLocked(tree, cfg.Protected(), cfg.LockedPaths(), sp), nil
}

// ScopeConflicts returns the concrete scope conflicts of sp at commit base
// of project: speclint.ScopeConflicts over the base tree's paths, with the
// protected and locked globs of the project's nightrunner.toml at base, so
// a file no task may change conflicts with nothing. Preflight refuses on
// them; `gosplan lint-spec --project` counts them as findings.
func ScopeConflicts(project, base string, sp *spec.Spec) ([]speclint.ScopeFinding, error) {
	cfg, err := verify.LoadConfig(gitx.Repo{Dir: project}, base)
	if err != nil {
		return nil, err
	}
	tree, err := speclint.GitTree(project, base)
	if err != nil {
		return nil, err
	}
	return speclint.ScopeConflicts(sp, tree.Paths(), speclint.Writable{Protected: cfg.Protected(), Locked: cfg.LockedPaths()}), nil
}
