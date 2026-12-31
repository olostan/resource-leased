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

//go:build !windows

package platform

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUserPaths(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("XDG_RUNTIME_DIR", dir)
	for got, want := range map[string]string{
		UserConfig():  dir + "/.config/resource-leased/config.yaml",
		UserHistory(): dir + "/.local/state/resource-leased/history.jsonl",
		UserSocket():  dir + "/resource-leased.sock",
	} {
		if got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
	// With no daemon anywhere, the user's path is reported.
	if _, err := os.Lstat(SystemSocket()); err != nil && Discover() != UserSocket() {
		t.Error(Discover())
	}
	if err := os.WriteFile(filepath.Join(dir, "resource-leased.sock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if Discover() != UserSocket() {
		t.Error("the user's daemon comes first:", Discover())
	}
}
