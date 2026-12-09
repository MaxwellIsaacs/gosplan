// PROTECTED (OPERATION_CONFORMANCE). Max reviews every change to this file
// by hand. Later operations must not edit it to make a test pass.
//
// Command sockprobe is a gate command of the conformance suite's
// OPERATION_STAMINA tests: it tells whether a unix socket of the host can
// be reached from where it runs (a verify command, inside or outside the
// verify sandbox).
//
//	sockprobe dial <path>
//
// connects to the unix socket at <path> and reads one byte. Exit 0 if both
// worked; exit 1 with the error on stderr if not; exit 2 on a usage error.
package main

import (
	"fmt"
	"net"
	"os"
	"time"
)

func main() {
	if len(os.Args) != 3 || os.Args[1] != "dial" {
		fmt.Fprintln(os.Stderr, "usage: sockprobe dial <path>")
		os.Exit(2)
	}
	c, err := net.DialTimeout("unix", os.Args[2], 3*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sockprobe:", err)
		os.Exit(1)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	var b [1]byte
	if n, err := c.Read(b[:]); n != 1 {
		fmt.Fprintln(os.Stderr, "sockprobe: connected, but read no byte:", err)
		os.Exit(1)
	}
}
