// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"

	"golang.org/x/sys/windows"
)

// lockSocket opens path without sharing, which Windows enforces until close.
func lockSocket(path string) (func(), error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return nil, fmt.Errorf("another daemon holds %s", path)
	}
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return func() { windows.CloseHandle(h) }, nil
}

// removeStale removes a socket left behind. Its file type is not reported
// reliably on Windows, so only refuse what is clearly something else.
func removeStale(path string) error {
	switch fi, err := os.Lstat(path); {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case fi.IsDir() || fi.Mode().IsRegular() && fi.Size() > 0:
		return fmt.Errorf("%s exists and is not a socket", path)
	}
	return os.Remove(path)
}

func listenPrivate(path string, _ Permissions) (net.Listener, error) {
	return net.Listen("unix", path)
}
