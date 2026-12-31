// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package install

func (i *Installer) windowsInstall() error   { return i.unsupported() }
func (i *Installer) windowsUninstall() error { return i.unsupported() }
