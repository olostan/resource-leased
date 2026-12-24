// Copyright 2026 Valentyn Shybanov
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// SPDX-License-Identifier: Apache-2.0

// Package proc checks process liveness through /proc/<pid>/stat.
package proc

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// ErrDead means the process does not exist or is a zombie.
var ErrDead = errors.New("process is not running")

// Reader reads process information below Root (normally "/proc").
type Reader struct{ Root string }

// New returns a Reader for the real /proc.
func New() Reader { return Reader{Root: "/proc"} }

// StartTime returns the start time (clock ticks since boot) of a live process.
// (pid, start time) identifies a process even if the PID is later reused.
//
// ErrDead is returned only when the process is known to be gone. Any other
// error (e.g. out of file descriptors) says nothing about liveness.
func (r Reader) StartTime(pid int) (uint64, error) {
	f, err := r.stat(pid)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(f[19], 10, 64) // field 22: starttime
}

// pfForkNoExec is set on a process that has forked but not called exec.
const pfForkNoExec = 0x40

// ShellOwner returns pid, or if pid is a shell subshell, the shell (usually
// the script) that forked it. Subshells such as those of $(cmd 2>/dev/null) or
// a pipeline exit at once, so a lease must not be bound to them.
func (r Reader) ShellOwner(pid int) int {
	for {
		f, err := r.stat(pid)
		if err != nil {
			return pid
		}
		ppid, err1 := strconv.Atoi(f[1])               // field 4
		flags, err2 := strconv.ParseUint(f[6], 10, 64) // field 9
		if err1 != nil || err2 != nil || ppid <= 1 || flags&pfForkNoExec == 0 || !r.isShell(pid) {
			return pid
		}
		pid = ppid
	}
}

func (r Reader) isShell(pid int) bool {
	exe, err := os.Readlink(filepath.Join(r.Root, strconv.Itoa(pid), "exe"))
	if err != nil {
		return false
	}
	// The suffix appears if the shell was upgraded while running.
	switch strings.TrimSuffix(filepath.Base(exe), " (deleted)") {
	case "bash", "sh", "dash", "zsh", "ksh", "mksh", "ash", "busybox":
		return true
	}
	return false
}

// stat returns the fields of /proc/<pid>/stat from field 3 (state) on.
func (r Reader) stat(pid int) ([]string, error) {
	if pid <= 0 {
		return nil, ErrDead
	}
	data, err := os.ReadFile(filepath.Join(r.Root, strconv.Itoa(pid), "stat"))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return nil, ErrDead
	}
	if err != nil {
		return nil, err
	}
	// The command name (field 2) may contain spaces and ')', so parse after
	// the last ')'. The remainder starts at field 3 (state).
	i := bytes.LastIndexByte(data, ')')
	if i < 0 {
		return nil, fmt.Errorf("malformed stat for pid %d", pid)
	}
	f := strings.Fields(string(data[i+1:]))
	if len(f) < 20 {
		return nil, fmt.Errorf("short stat for pid %d", pid)
	}
	if f[0] == "Z" || f[0] == "X" || f[0] == "x" {
		return nil, ErrDead
	}
	return f, nil
}
