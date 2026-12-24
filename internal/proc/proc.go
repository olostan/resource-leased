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
	if pid <= 0 {
		return 0, ErrDead
	}
	data, err := os.ReadFile(filepath.Join(r.Root, strconv.Itoa(pid), "stat"))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return 0, ErrDead
	}
	if err != nil {
		return 0, err
	}
	// The command name (field 2) may contain spaces and ')', so parse after
	// the last ')'. The remainder starts at field 3 (state).
	i := bytes.LastIndexByte(data, ')')
	if i < 0 {
		return 0, fmt.Errorf("malformed stat for pid %d", pid)
	}
	f := bytes.Fields(data[i+1:])
	if len(f) < 20 {
		return 0, fmt.Errorf("short stat for pid %d", pid)
	}
	if s := string(f[0]); s == "Z" || s == "X" || s == "x" {
		return 0, ErrDead
	}
	return strconv.ParseUint(string(f[19]), 10, 64) // field 22: starttime
}
