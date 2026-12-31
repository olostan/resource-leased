// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package server

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/user"
	"strconv"
	"syscall"
)

func lockSocket(path string) (func(), error) {
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("another daemon holds %s", path)
	}
	return func() { lock.Close() }, nil
}

func removeStale(path string) error {
	switch fi, err := os.Lstat(path); {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case fi.Mode()&fs.ModeSocket == 0:
		return fmt.Errorf("%s exists and is not a socket", path)
	}
	return os.Remove(path)
}

// listenPrivate creates the socket closed to others, then applies p.
func listenPrivate(path string, p Permissions) (net.Listener, error) {
	old := syscall.Umask(0o177) // no window in which others can connect
	l, err := net.Listen("unix", path)
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	if p.Group != "" {
		g, err := user.LookupGroup(p.Group)
		if err == nil {
			var gid int
			if gid, err = strconv.Atoi(g.Gid); err == nil {
				err = os.Chown(path, -1, gid)
			}
		}
		if err != nil {
			l.Close()
			return nil, fmt.Errorf("socket_group %q: %w", p.Group, err)
		}
	}
	if p.Mode != 0o600 {
		if err := os.Chmod(path, p.Mode); err != nil {
			l.Close()
			return nil, err
		}
	}
	return l, nil
}
