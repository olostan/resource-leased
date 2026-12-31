// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package main

import (
	"context"
	"os"
	"syscall"
)

func detachAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }

func elevated() bool { return os.Geteuid() == 0 }

// runService reports whether a service manager needs its own protocol.
func runService(func(context.Context) error) (bool, error) { return false, nil }
