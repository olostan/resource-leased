// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package platform

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

func home() string {
	h, _ := os.UserHomeDir()
	return h
}

func xdg(env string, fallback ...string) string {
	if dir := os.Getenv(env); dir != "" {
		return dir
	}
	return filepath.Join(append([]string{home()}, fallback...)...)
}

// UserConfig is the default configuration file of a per-user daemon.
func UserConfig() string {
	return filepath.Join(xdg("XDG_CONFIG_HOME", ".config"), "resource-leased", "config.yaml")
}

// UserHistory is the default usage history of a per-user daemon.
func UserHistory() string {
	if home() == "" && os.Getenv("XDG_STATE_HOME") == "" {
		return ""
	}
	return filepath.Join(xdg("XDG_STATE_HOME", ".local", "state"), "resource-leased", "history.jsonl")
}

// UserSocket is the default socket of a per-user daemon.
func UserSocket() string {
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(dir, "resource-leased.sock")
	}
	return "/tmp/resource-leased-" + strconv.Itoa(os.Getuid()) + ".sock"
}

// userSockets also covers environments without XDG_RUNTIME_DIR (cron, some
// agent sandboxes) on systems where the daemon had it.
func userSockets() []string {
	if os.Getenv("XDG_RUNTIME_DIR") != "" {
		return []string{UserSocket()}
	}
	run := fmt.Sprintf("/run/user/%d/resource-leased.sock", os.Getuid())
	return []string{UserSocket(), run}
}

// checkSocket refuses a socket owned by another user in a directory anyone may
// write to, such as /tmp. Elsewhere, only an administrator or the directory's
// owner could have put it there.
func checkSocket(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) == os.Getuid() || st.Uid == 0 {
		return nil
	}
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return err
	}
	if dir.Mode().Perm()&0o002 != 0 || dir.Mode()&fs.ModeSticky != 0 {
		return fmt.Errorf("%s is owned by uid %d, not by you", path, st.Uid)
	}
	return nil
}
