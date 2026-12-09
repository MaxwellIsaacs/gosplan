package main

import "os"

// The tests of this package drive `gosplan run` in-process and expect a run
// with only blocked work left to end at once. --answer-wait defaults to 12
// hours (OPERATION_STAMINA), so the package sets its environment default to
// "do not wait"; a test of the wait itself passes --answer-wait, which wins.
func init() {
	if os.Getenv(answerWaitEnv) == "" {
		os.Setenv(answerWaitEnv, "0")
	}
	// The default free-disk floor (3G, and the disk soft floor at twice it)
	// is for real runs; these runs need megabytes and their state dirs may be
	// on a small tmpfs. A test of the floor passes --min-free-disk, which wins.
	if os.Getenv(minFreeDiskEnv) == "" {
		os.Setenv(minFreeDiskEnv, "256M")
	}
	// Likewise the 1 GiB memory reserve: these gates need megabytes.
	if os.Getenv(memReserveEnv) == "" {
		os.Setenv(memReserveEnv, "1")
	}
}
