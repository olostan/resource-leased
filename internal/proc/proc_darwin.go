// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

package proc

import (
	"errors"
	"syscall"

	"golang.org/x/sys/unix"
)

// From <sys/proc.h>.
const (
	pExec = 0x4000 // the process has called exec
	sZomb = 5
)

// Reader reads process information from the kernel.
type Reader struct{}

// New returns a Reader.
func New() Reader { return Reader{} }

func (Reader) info(pid int) (*unix.KinfoProc, error) {
	if pid <= 0 {
		return nil, ErrDead
	}
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		// A missing process yields an empty reply, reported as EIO.
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return nil, ErrDead
		}
		return nil, err
	}
	if k.Proc.P_stat == sZomb {
		return nil, ErrDead
	}
	return k, nil
}

// StartTime returns the start time (microseconds) of a live process. ErrDead is
// returned only when the process is known to be gone.
func (r Reader) StartTime(pid int) (uint64, error) {
	k, err := r.info(pid)
	if err != nil {
		return 0, err
	}
	t := k.Proc.P_starttime
	return uint64(t.Sec)*1_000_000 + uint64(t.Usec), nil
}

// ShellOwner returns pid, or if pid is a shell subshell, the shell (usually
// the script) that forked it.
func (r Reader) ShellOwner(pid int) int {
	for {
		k, err := r.info(pid)
		if err != nil {
			return pid
		}
		ppid := int(k.Eproc.Ppid)
		name := unix.ByteSliceToString(k.Proc.P_comm[:])
		if ppid <= 1 || k.Proc.P_flag&pExec != 0 || !isShellName(name) {
			return pid
		}
		pid = ppid
	}
}
