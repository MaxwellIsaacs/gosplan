package driver

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// EnvNonce is the per-attempt nonce in every worker's environment. The
// lease row holds the same value, so a restarted orchestrator can tell its
// own orphaned workers from unrelated processes that reused the pid.
const EnvNonce = "NR_ATTEMPT_NONCE"

// procStat returns the fields of /proc/<pid>/stat after the comm field
// (index 0 is field 3, "state").
func procStat(pid int) ([]string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil, err
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return nil, fmt.Errorf("driver: /proc/%d/stat: no comm field", pid)
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 20 {
		return nil, fmt.Errorf("driver: /proc/%d/stat: %d fields", pid, len(f))
	}
	return f, nil
}

// ProcStartTime returns field 22 of /proc/<pid>/stat: the process start
// time in clock ticks after boot. With the pid, it names one process for
// the life of the boot.
func ProcStartTime(pid int) (uint64, error) {
	f, err := procStat(pid)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(f[19], 10, 64)
}

// procEnvHas reports whether /proc/<pid>/environ has the entry kv. A process
// of another user (EPERM) or a gone one reads as false.
func procEnvHas(pid int, kv string) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return false
	}
	for _, e := range bytes.Split(b, []byte{0}) {
		if string(e) == kv {
			return true
		}
	}
	return false
}

// Owns reports whether pid is the worker a lease describes: its start time
// equals startTime (when recorded), or its environment carries
// NR_ATTEMPT_NONCE=nonce (when recorded). Anything unreadable is not ours.
func Owns(pid int, startTime uint64, nonce string) bool {
	if pid <= 1 {
		return false
	}
	if startTime != 0 {
		if st, err := ProcStartTime(pid); err == nil && st == startTime {
			return true
		}
	}
	return nonce != "" && procEnvHas(pid, EnvNonce+"="+nonce)
}

// NonceHolders returns the live processes of this user whose environment
// has an NR_ATTEMPT_NONCE entry starting with prefix, mapped to the entry's
// value. Processes it cannot read are skipped.
func NonceHolders(prefix string) map[int]string {
	out := map[int]string{}
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	key := []byte(EnvNonce + "=")
	self := os.Getpid()
	for _, d := range dirs {
		pid, err := strconv.Atoi(filepath.Base(d))
		if err != nil || pid == self {
			continue
		}
		b, err := os.ReadFile(d + "/environ")
		if err != nil {
			continue
		}
		for _, e := range bytes.Split(b, []byte{0}) {
			if v, ok := bytes.CutPrefix(e, key); ok && strings.HasPrefix(string(v), prefix) {
				out[pid] = string(v)
			}
		}
	}
	return out
}

// procPgrp is field 5 of /proc/<pid>/stat: the process group.
func procPgrp(pid int) (int, error) {
	f, err := procStat(pid)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(f[2])
}

// carriesRun reports whether pid's environment marks it as one of run's:
// an NR_ATTEMPT_NONCE with the run's prefix, or NR_RUN=<run>.
func carriesRun(pid int, run string) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return false
	}
	for _, e := range bytes.Split(b, []byte{0}) {
		if v, ok := bytes.CutPrefix(e, []byte(EnvNonce+"=")); ok && strings.HasPrefix(string(v), run+".") {
			return true
		}
		if string(e) == "NR_RUN="+run {
			return true
		}
	}
	return false
}

// orphanGroupIsRuns reports whether a group whose leader is gone still
// holds a live process that carries run (see carriesRun). Linux does not
// hand out a pid that is still some group's id, so a live member with the
// run's mark means the group is the one the lease's leader made; with no
// such member the group may be a reused one and is left alone.
func orphanGroupIsRuns(pgid int, run string) bool {
	if run == "" {
		return false
	}
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, d := range dirs {
		pid, err := strconv.Atoi(filepath.Base(d))
		if err != nil {
			continue
		}
		if pg, err := procPgrp(pid); err == nil && pg == pgid && carriesRun(pid, run) {
			return true
		}
	}
	return false
}

// KillVerified SIGKILLs the group of a lease's worker of run, and then every
// process carrying the lease's nonce (children that outlived the leader,
// including setsid ones that kept the environment). The group is killed
// only if its leader is still ours (Owns), or, once the leader has exited,
// if some live member of the group still carries the run (an attempt nonce
// of the run, or NR_RUN=<run>): a child that dropped only the nonce dies
// with its group. It never returns an error: EPERM or ESRCH mean the
// process is not ours or gone, and the caller ends the attempt `lost`
// either way. It reports what it killed.
func KillVerified(pid, pgid int, startTime uint64, nonce, run string) []int {
	var killed []int
	if pgid > 1 {
		_, gone := procStat(pid)
		own := Owns(pid, startTime, nonce)
		if own || (gone != nil && errors.Is(gone, os.ErrNotExist) && orphanGroupIsRuns(pgid, run)) {
			if err := syscall.Kill(-pgid, syscall.SIGKILL); err == nil {
				killed = append(killed, -pgid)
			}
		}
	}
	if nonce != "" {
		for p, v := range NonceHolders(nonce) {
			if v != nonce {
				continue
			}
			if err := syscall.Kill(p, syscall.SIGKILL); err == nil || !errors.Is(err, syscall.ESRCH) {
				killed = append(killed, p)
			}
		}
	}
	return killed
}
