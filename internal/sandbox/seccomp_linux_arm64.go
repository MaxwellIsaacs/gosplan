package sandbox

import "syscall"

func buildArch() (seccompArch, error) {
	return seccompArch{
		auditArch: auditArch64Bit | auditArchLE | 183, // EM_AARCH64 (include/uapi/linux/elf-em.h)
		denied:    []uint32{syscall.SYS_KEYCTL, syscall.SYS_ADD_KEY, syscall.SYS_REQUEST_KEY},
		keyctlN:   syscall.SYS_KEYCTL,
	}, nil
}
