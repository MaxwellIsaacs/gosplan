//go:build linux && !amd64 && !arm64

package sandbox

import (
	"fmt"
	"runtime"
)

func buildArch() (seccompArch, error) {
	return seccompArch{}, fmt.Errorf("sandbox: no seccomp filter for GOARCH %s (amd64 and arm64 only)", runtime.GOARCH)
}
