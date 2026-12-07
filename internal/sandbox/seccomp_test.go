//go:build linux && (amd64 || arm64)

package sandbox

import (
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func decode(t *testing.T, b []byte) []sockFilter {
	t.Helper()
	if len(b) == 0 || len(b)%sockFilterSize != 0 {
		t.Fatalf("program is %d bytes, not a non-empty multiple of %d", len(b), sockFilterSize)
	}
	var out []sockFilter
	for i := 0; i < len(b); i += sockFilterSize {
		out = append(out, sockFilter{
			Code: binary.NativeEndian.Uint16(b[i:]),
			Jt:   b[i+2], Jf: b[i+3],
			K: binary.NativeEndian.Uint32(b[i+4:]),
		})
	}
	return out
}

func TestSeccompProgramStructure(t *testing.T) {
	b, err := SeccompProgram()
	if err != nil {
		t.Fatal(err)
	}
	prog := decode(t, b)
	a, _ := buildArch()
	want := 4 + len(a.denied) + 2
	if a.x32Bit != 0 {
		want += 2
	}
	if len(prog) != want {
		t.Fatalf("program has %d instructions, want %d", len(prog), want)
	}
	ld := uint16(syscall.BPF_LD | syscall.BPF_W | syscall.BPF_ABS)
	ret := uint16(syscall.BPF_RET | syscall.BPF_K)
	if prog[0].Code != ld || prog[0].K != seccompDataArch {
		t.Fatalf("first instruction %+v does not load seccomp_data.arch", prog[0])
	}
	if prog[1].K != a.auditArch || prog[1].Jt != 1 {
		t.Fatalf("second instruction %+v does not compare AUDIT_ARCH", prog[1])
	}
	if prog[2].Code != ret || prog[2].K != seccompRetKillProcess {
		t.Fatalf("other architectures are not killed: %+v", prog[2])
	}
	if prog[3].Code != ld || prog[3].K != seccompDataNr {
		t.Fatalf("fourth instruction %+v does not load seccomp_data.nr", prog[3])
	}
	last := prog[len(prog)-1]
	if last.Code != ret || last.K != seccompRetErrno|uint32(syscall.EPERM) {
		t.Fatalf("last instruction %+v is not RET ERRNO(EPERM)", last)
	}
	if allow := prog[len(prog)-2]; allow.Code != ret || allow.K != seccompRetAllow {
		t.Fatalf("default is not ALLOW: %+v", allow)
	}
	// Run the program on every denied number and a harmless one.
	for _, nr := range []uint32{syscall.SYS_KEYCTL, syscall.SYS_ADD_KEY, syscall.SYS_REQUEST_KEY, syscall.SYS_GETPID} {
		got := runBPF(t, prog, nr, a.auditArch)
		wantRet := uint32(seccompRetAllow)
		if nr != syscall.SYS_GETPID {
			wantRet = seccompRetErrno | uint32(syscall.EPERM)
		}
		if got != wantRet {
			t.Errorf("nr %d: %#x, want %#x", nr, got, wantRet)
		}
	}
	if got := runBPF(t, prog, syscall.SYS_GETPID, a.auditArch^1); got != seccompRetKillProcess {
		t.Errorf("foreign arch: %#x, want kill", got)
	}
	if a.x32Bit != 0 {
		if got := runBPF(t, prog, a.x32Bit|syscall.SYS_KEYCTL, a.auditArch); got != seccompRetKillProcess {
			t.Errorf("x32 keyctl: %#x, want kill", got)
		}
	}
}

// runBPF interprets the subset of classic BPF the filter uses.
func runBPF(t *testing.T, prog []sockFilter, nr, arch uint32) uint32 {
	t.Helper()
	var acc uint32
	for pc := 0; pc < len(prog); pc++ {
		f := prog[pc]
		switch f.Code {
		case syscall.BPF_LD | syscall.BPF_W | syscall.BPF_ABS:
			switch f.K {
			case seccompDataNr:
				acc = nr
			case seccompDataArch:
				acc = arch
			default:
				t.Fatalf("load of offset %d", f.K)
			}
		case syscall.BPF_JMP | syscall.BPF_JEQ | syscall.BPF_K:
			if acc == f.K {
				pc += int(f.Jt)
			} else {
				pc += int(f.Jf)
			}
		case syscall.BPF_JMP | syscall.BPF_JGE | syscall.BPF_K:
			if acc >= f.K {
				pc += int(f.Jt)
			} else {
				pc += int(f.Jf)
			}
		case syscall.BPF_RET | syscall.BPF_K:
			return f.K
		default:
			t.Fatalf("unexpected opcode %#x", f.Code)
		}
	}
	t.Fatal("program fell off the end")
	return 0
}

const (
	keyctlGetKeyringID = 0  // KEYCTL_GET_KEYRING_ID (include/uapi/linux/keyctl.h)
	keySpecSession     = -3 // KEY_SPEC_SESSION_KEYRING (include/uapi/linux/keyctl.h)
	joinChildEnv       = "GOSPLAN_SANDBOX_TEST_JOIN_CHILD"
)

func sessionKeyringID() (int, error) {
	spec := keySpecSession
	id, _, e := syscall.RawSyscall(syscall.SYS_KEYCTL, keyctlGetKeyringID, uintptr(spec), 0)
	if e != 0 {
		return 0, e
	}
	return int(int32(id)), nil
}

// TestJoinSessionKeyring: after joinSessionKeyring a process's session
// keyring is a new one, not the test process's.
func TestJoinSessionKeyring(t *testing.T) {
	mine, err := sessionKeyringID()
	if err != nil {
		t.Fatalf("infra: keyctl(KEYCTL_GET_KEYRING_ID, @s): %v", err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestJoinSessionKeyringChild$")
	cmd.Env = append(os.Environ(), joinChildEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	var line string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "SESSION=") {
			line = strings.TrimPrefix(l, "SESSION=")
		}
	}
	child, err := strconv.Atoi(line)
	if err != nil {
		t.Fatalf("child printed no session id:\n%s", out)
	}
	if child == mine {
		t.Fatalf("child's session keyring %d is the parent's", child)
	}
}

// TestJoinSessionKeyringChild is the child half of TestJoinSessionKeyring;
// it does nothing unless that test started it.
func TestJoinSessionKeyringChild(t *testing.T) {
	if os.Getenv(joinChildEnv) == "" {
		return
	}
	// The thread that joins must be the one that asks.
	done := make(chan struct{})
	go func() {
		defer close(done)
		lockThread()
		if err := joinSessionKeyring(); err != nil {
			fmt.Println("ERR", err)
			return
		}
		id, err := sessionKeyringID()
		if err != nil {
			fmt.Println("ERR", err)
			return
		}
		fmt.Printf("SESSION=%d\n", id)
	}()
	<-done
}

func lockThread() { runtime.LockOSThread() }
