package sandbox

import (
	"context"
	"errors"
)

// Stubs laid down by OPERATION_IRONCLAD task 1.a; task 2.c owns this file
// and replaces the bodies (pasta and nft syntax live here only).

var errNetNotBuilt = errors.New("sandbox: net not built")

// netArgv wraps the bwrap argv in pasta and the nft shim (spec §3.1, §7).
func netArgv(p Profile, bwrapArgv []string) ([]string, error) {
	return nil, errNetNotBuilt
}

// Ruleset returns the nft ruleset for the pasta namespace.
func Ruleset(resolvers, deny []string) (string, error) {
	return "", errNetNotBuilt
}

// HostResolvers returns the nameservers of a resolv.conf.
func HostResolvers(resolvConf string) ([]string, error) {
	return nil, errNetNotBuilt
}

// HostAddrs returns the host's own addresses.
func HostAddrs() ([]string, error) {
	return nil, errNetNotBuilt
}

// DenyList returns the built-in deny list plus HostAddrs plus extra.
func DenyList(extra []string) ([]string, error) {
	return nil, errNetNotBuilt
}

// probeNet checks that the pasta network of p comes up.
func probeNet(ctx context.Context, p Profile) error {
	return errNetNotBuilt
}
