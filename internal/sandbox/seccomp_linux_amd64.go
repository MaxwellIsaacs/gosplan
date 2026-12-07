package sandbox

import "syscall"

func buildArch() (seccompArch, error) {
	return seccompArch{
		auditArch: auditArch64Bit | auditArchLE | 62, // EM_X86_64 (include/uapi/linux/elf-em.h)
		x32Bit:    0x40000000,                        // __X32_SYSCALL_BIT (arch/x86/include/uapi/asm/unistd.h)
		denied:    []uint32{syscall.SYS_KEYCTL, syscall.SYS_ADD_KEY, syscall.SYS_REQUEST_KEY},
		keyctlN:   syscall.SYS_KEYCTL,
	}, nil
}
