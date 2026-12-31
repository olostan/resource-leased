// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

// Package proc checks process liveness: (pid, start time) identifies a process
// even if the PID is later reused.
package proc

import "errors"

// ErrDead means the process does not exist or is a zombie.
var ErrDead = errors.New("process is not running")

// shells are the programs whose forked copies count as subshells.
func isShellName(name string) bool {
	switch name {
	case "bash", "sh", "dash", "zsh", "ksh", "mksh", "ash", "busybox":
		return true
	}
	return false
}
