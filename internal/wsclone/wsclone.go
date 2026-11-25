// Package wsclone gives each worker a repository of its own (spec §5): the
// core.Workspace and reconcile.BaseComputer of OPERATION_IRONCLAD.
//
// Stub laid down by task 1.a; task 2.b owns this package and replaces the
// bodies.
package wsclone

import (
	"context"
	"errors"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
)

var errNotBuilt = errors.New("wsclone: not built")

// Options configures a Workspace.
type Options struct {
	Sandbox        func(workdir string, out string) (sandbox.Profile, error) // extract profile, built by runner
	ExtractTimeout time.Duration
	ExtractRoot    string   // <run dir>/extract
	Env            []string // the extract environment of 5.3
}

// Workspace implements core.Workspace and reconcile.BaseComputer.
type Workspace struct {
	o Options
}

var _ core.Workspace = (*Workspace)(nil)

// New returns a Workspace.
func New(o Options) *Workspace { return &Workspace{o: o} }

// Prepare creates the task's workspace.
func (w *Workspace) Prepare(ctx context.Context, req core.PrepareRequest) (core.Prepared, error) {
	return core.Prepared{}, errNotBuilt
}

// Head returns the full SHA of refs/heads/<branch>.
func (w *Workspace) Head(ctx context.Context, project, branch string) (string, error) {
	return "", errNotBuilt
}

// Remove deletes a workspace.
func (w *Workspace) Remove(ctx context.Context, project, dir string) error {
	return errNotBuilt
}

// Integrate creates or resets branch at baseSHA and merges heads in order.
func (w *Workspace) Integrate(ctx context.Context, project, branch, baseSHA string, heads []string) (string, error) {
	return "", errNotBuilt
}

// ComputeBase recomputes a task base from the run base and the dependency heads.
func (w *Workspace) ComputeBase(ctx context.Context, project, base string, heads []string) (string, error) {
	return "", errNotBuilt
}
