//go:build linux

package sandbox

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

// Kernel ABI constants not exported by the syscall package. Values from
// include/uapi/linux/seccomp.h, include/uapi/linux/prctl.h,
// include/uapi/linux/keyctl.h and include/uapi/linux/audit.h.
const (
	seccompRetKillProcess = 0x80000000 // SECCOMP_RET_KILL_PROCESS
	seccompRetErrno       = 0x00050000 // SECCOMP_RET_ERRNO
	seccompRetAllow       = 0x7fff0000 // SECCOMP_RET_ALLOW
	seccompModeFilter     = 2          // SECCOMP_MODE_FILTER
	prSetNoNewPrivs       = 38         // PR_SET_NO_NEW_PRIVS
	keyctlJoinSession     = 1          // KEYCTL_JOIN_SESSION_KEYRING

	auditArch64Bit = 0x80000000 // __AUDIT_ARCH_64BIT
	auditArchLE    = 0x40000000 // __AUDIT_ARCH_LE

	// Offsets into struct seccomp_data (include/uapi/linux/seccomp.h):
	// int nr; __u32 arch; ...
	seccompDataNr   = 0
	seccompDataArch = 4

	// sockFilterSize is sizeof(struct sock_filter) (include/uapi/linux/filter.h).
	sockFilterSize = 8
)

// sockFilter mirrors struct sock_filter.
type sockFilter struct {
	Code   uint16
	Jt, Jf uint8
	K      uint32
}

// seccompArch describes the build architecture for the filter.
type seccompArch struct {
	auditArch uint32
	// x32Bit, when non-zero, is a syscall-number bit selecting another ABI
	// under the same AUDIT_ARCH (amd64's x32); numbers with it are killed.
	x32Bit  uint32
	denied  []uint32 // keyctl, add_key, request_key
	keyctlN uintptr
}

// filter returns the classic BPF program: check the architecture (any other
// → kill the process), then the syscall number (keyring calls → EPERM,
// everything else allowed).
func filter() ([]sockFilter, error) {
	a, err := buildArch()
	if err != nil {
		return nil, err
	}
	ld := uint16(syscall.BPF_LD | syscall.BPF_W | syscall.BPF_ABS)
	jeq := uint16(syscall.BPF_JMP | syscall.BPF_JEQ | syscall.BPF_K)
	jge := uint16(syscall.BPF_JMP | syscall.BPF_JGE | syscall.BPF_K)
	ret := uint16(syscall.BPF_RET | syscall.BPF_K)

	prog := []sockFilter{
		{Code: ld, K: seccompDataArch},
		{Code: jeq, Jt: 1, Jf: 0, K: a.auditArch},
		{Code: ret, K: seccompRetKillProcess},
		{Code: ld, K: seccompDataNr},
	}
	if a.x32Bit != 0 {
		prog = append(prog,
			sockFilter{Code: jge, Jt: 0, Jf: 1, K: a.x32Bit},
			sockFilter{Code: ret, K: seccompRetKillProcess})
	}
	n := len(a.denied)
	for i, nr := range a.denied {
		// Jump over the remaining compares and the ALLOW to the EPERM return.
		prog = append(prog, sockFilter{Code: jeq, Jt: uint8(n - i), Jf: 0, K: nr})
	}
	prog = append(prog,
		sockFilter{Code: ret, K: seccompRetAllow},
		sockFilter{Code: ret, K: seccompRetErrno | uint32(syscall.EPERM)})
	return prog, nil
}

// SeccompProgram returns the shim's seccomp filter as the raw bytes of a
// struct sock_filter array (8 bytes per instruction, native endian) for the
// build architecture.
func SeccompProgram() ([]byte, error) {
	prog, err := filter()
	if err != nil {
		return nil, err
	}
	b := make([]byte, 0, len(prog)*sockFilterSize)
	for _, f := range prog {
		b = binary.NativeEndian.AppendUint16(b, f.Code)
		b = append(b, f.Jt, f.Jf)
		b = binary.NativeEndian.AppendUint32(b, f.K)
	}
	return b, nil
}

// sockFprog mirrors struct sock_fprog.
type sockFprog struct {
	Len    uint16
	_      [6]byte
	Filter *sockFilter
}

// joinSessionKeyring makes the calling thread join a new anonymous session
// keyring, so the operator's session keyring is no longer its own.
func joinSessionKeyring() error {
	a, err := buildArch()
	if err != nil {
		return err
	}
	if _, _, e := syscall.RawSyscall(a.keyctlN, keyctlJoinSession, 0, 0); e != 0 {
		return fmt.Errorf("keyctl(KEYCTL_JOIN_SESSION_KEYRING): %w", e)
	}
	return nil
}

// Exec is the sandbox-exec shim (spec §3.2): on a locked OS thread it joins
// a new session keyring, sets no_new_privs, installs the seccomp filter and
// execve()s argv with the environment unchanged. It returns only on error.
func Exec(argv []string) error {
	if len(argv) == 0 {
		return errors.New("empty argv")
	}
	prog, err := filter()
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	if err := joinSessionKeyring(); err != nil {
		return err
	}
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); e != 0 {
		return fmt.Errorf("prctl(PR_SET_NO_NEW_PRIVS): %w", e)
	}
	fp := sockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
	if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_SECCOMP, seccompModeFilter, uintptr(unsafe.Pointer(&fp))); e != 0 {
		return fmt.Errorf("prctl(PR_SET_SECCOMP): %w", e)
	}
	runtime.KeepAlive(prog)
	err = syscall.Exec(argv[0], argv, os.Environ())
	return fmt.Errorf("exec %s: %w", argv[0], err)
}
