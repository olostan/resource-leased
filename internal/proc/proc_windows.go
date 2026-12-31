// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

package proc

import (
	"errors"

	"golang.org/x/sys/windows"
)

const stillActive = 259

// Reader reads process information from the kernel.
type Reader struct{}

// New returns a Reader.
func New() Reader { return Reader{} }

// StartTime returns the creation time of a live process. ErrDead is returned
// only when the process is known to be gone.
func (Reader) StartTime(pid int) (uint64, error) {
	if pid <= 0 {
		return 0, ErrDead
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) { // no such process
		return 0, ErrDead
	}
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return 0, err
	}
	if code != stillActive { // exited, but someone still holds a handle
		return 0, ErrDead
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return 0, err
	}
	return uint64(created.HighDateTime)<<32 | uint64(created.LowDateTime), nil
}

// ShellOwner returns pid: Windows shells do not fork subshells.
func (Reader) ShellOwner(pid int) int { return pid }
