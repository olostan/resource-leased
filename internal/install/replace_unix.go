// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package install

import "os"

func replace(src, dst string) error { return os.Rename(src, dst) }
