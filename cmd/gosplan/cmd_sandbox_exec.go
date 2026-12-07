package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
)

// exitShim is the exit code of a sandbox-exec failure before the exec
// (policy: 125, the convention of env(1), chroot(1) and podman for "the
// wrapper itself failed", distinct from the inner command's codes).
const exitShim = 125

// cmdSandboxExec is `gosplan sandbox-exec -- <argv...>`, the innermost
// process of every sandbox (spec §3.2). Internal: not in the usage text.
func cmdSandboxExec(args []string) int {
	err := sandboxExecArgs(args)
	if err == nil {
		err = sandbox.Exec(args[1:])
	}
	fmt.Fprintf(os.Stderr, "gosplan sandbox-exec: %v\n", err)
	return exitShim
}

func sandboxExecArgs(args []string) error {
	if len(args) < 2 || args[0] != "--" {
		return errors.New("usage: gosplan sandbox-exec -- <absolute argv[0]> [args...]")
	}
	if !filepath.IsAbs(args[1]) {
		return fmt.Errorf("argv[0] %q is not an absolute path", args[1])
	}
	return nil
}
