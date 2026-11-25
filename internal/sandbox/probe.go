package sandbox

import (
	"context"
	"errors"
)

// Stub laid down by OPERATION_IRONCLAD task 1.a; task 2.a owns this file and
// replaces the body.

// Caps is what the probe found the host can do.
type Caps struct {
	Net    string
	Claude string
	Scope  bool
	Notes  []string
}

// Probe checks, before a run starts, that the sandbox p describes can run
// claude with the wanted network mode and (wantScope) a systemd scope.
func Probe(ctx context.Context, p Profile, claude string, wantNet string, wantScope bool) (Caps, error) {
	return Caps{}, errors.New("sandbox: probe not built")
}

// Probe implements Backend with the package-level Probe.
func (Bwrap) Probe(ctx context.Context, p Profile, claude string, wantNet string, wantScope bool) (Caps, error) {
	return Probe(ctx, p, claude, wantNet, wantScope)
}
