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

package install

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallUninstall(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "build")
	if err := os.WriteFile(src, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	var calls []string
	leases := 0
	i := &Installer{
		Home: root, UnitDir: filepath.Join(root, "units"), ConfigPath: filepath.Join(root, "cfg", "config.yaml"),
		Source: src, Out: io.Discard,
		Systemctl:    func(a ...string) error { calls = append(calls, strings.Join(a, " ")); return nil },
		ActiveLeases: func() int { return leases },
	}
	if err := i.Install(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(i.link()); err != nil || string(b) != "binary" {
		t.Fatalf("%q %v", b, err)
	}
	if got := strings.Join(calls, ";"); got != "daemon-reload;enable resource-leased.service;restart resource-leased.service" {
		t.Fatal(got)
	}

	// Upgrade with a lease held: keep the user's config, do not restart.
	os.WriteFile(i.ConfigPath, []byte("mine"), 0o644)
	calls, leases = nil, 1
	if err := i.Install(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(calls, ";"), "restart") {
		t.Fatal("restarted over an active lease")
	}
	if err := i.Uninstall(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{i.bin(), i.link(), i.unit()} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s still exists", p)
		}
	}
	if b, _ := os.ReadFile(i.ConfigPath); string(b) != "mine" {
		t.Error("config must be kept")
	}
}

func TestUnitEscaping(t *testing.T) {
	u := Unit("/a b/x", "/c%d/$e")
	if !strings.Contains(u, `ExecStart="/a b/x" daemon --config "/c%%d/$$e"`) {
		t.Fatal(u)
	}
}
