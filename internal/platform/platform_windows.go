// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

package platform

import (
	"os"
	"path/filepath"
)

func userDir() string {
	dir := os.Getenv("LOCALAPPDATA")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, "AppData", "Local")
	}
	return filepath.Join(dir, "resource-leased")
}

func systemDir() string {
	dir := os.Getenv("ProgramData")
	if dir == "" {
		dir = `C:\ProgramData`
	}
	return filepath.Join(dir, "resource-leased")
}

// UserConfig is the default configuration file of a per-user daemon.
func UserConfig() string { return filepath.Join(userDir(), "config.yaml") }

// UserHistory is the default usage history of a per-user daemon.
func UserHistory() string { return filepath.Join(userDir(), "history.jsonl") }

// UserSocket is the default socket of a per-user daemon.
func UserSocket() string { return filepath.Join(userDir(), "rlease.sock") }

func userSockets() []string { return []string{UserSocket()} }

// Locations of a system-wide daemon.
func SystemConfig() string  { return filepath.Join(systemDir(), "config.yaml") }
func SystemSocket() string  { return filepath.Join(systemDir(), "run", "rlease.sock") }
func SystemHistory() string { return filepath.Join(systemDir(), "state", "history.jsonl") }

// Access to sockets is controlled by the permissions of their directories.
func checkSocket(path string) error {
	_, err := os.Lstat(path)
	return err
}
