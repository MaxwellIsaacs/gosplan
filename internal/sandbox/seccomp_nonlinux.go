//go:build !linux

package sandbox

import (
	"errors"
	"runtime"
)

// SeccompProgram is Linux-only.
func SeccompProgram() ([]byte, error) {
	return nil, errors.New("sandbox: seccomp is Linux-only, not " + runtime.GOOS)
}

// Exec is Linux-only.
func Exec(argv []string) error {
	return errors.New("sandbox: sandbox-exec is Linux-only, not " + runtime.GOOS)
}
