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

package install

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/olostan/resource-leased/internal/config"
)

// installer returns an Installer confined to a temporary directory whose
// commands are recorded instead of run.
func installer(t *testing.T, goos string, system bool) (*Installer, *[]string, *int) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", "")
	root := t.TempDir()
	src := filepath.Join(root, "build")
	if err := os.WriteFile(src, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	calls, leases := &[]string{}, new(int)
	i := &Installer{
		OS: goos, Home: filepath.Join(root, "home"), Root: root, Source: src, Out: io.Discard,
		ConfigPath: filepath.Join(root, "cfg", "config.yaml"), System: system, UID: 501,
		Run: func(name string, a ...string) error {
			*calls = append(*calls, name+" "+strings.ReplaceAll(strings.Join(a, " "), root, ""))
			return nil
		},
		ActiveLeases: func() int { return *leases },
	}
	return i, calls, leases
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSystemdUser(t *testing.T) {
	i, calls, leases := installer(t, "linux", false)
	if err := i.Install(); err != nil {
		t.Fatal(err)
	}
	if read(t, i.link()) != "binary" || read(t, i.ConfigPath) != config.Default {
		t.Fatal("binary or config not installed")
	}
	want := "systemctl --user daemon-reload;systemctl --user enable resource-leased.service;systemctl --user restart resource-leased.service"
	if got := strings.Join(*calls, ";"); got != want {
		t.Fatal(got)
	}
	if u := read(t, i.unit()); !strings.Contains(u, "WantedBy=default.target") || strings.Contains(u, "DynamicUser") {
		t.Fatal(u)
	}

	// Upgrade with a lease held: keep the user's config, do not restart.
	os.WriteFile(i.ConfigPath, []byte("mine"), 0o644)
	*calls, *leases = nil, 1
	if err := i.Install(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(*calls, ";"), "restart") {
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
	if read(t, i.ConfigPath) != "mine" {
		t.Error("config must be kept")
	}
}

func TestSystemdSystem(t *testing.T) {
	i, calls, _ := installer(t, "linux", true)
	if err := i.Install(); err == nil {
		t.Fatal("must require --group or --all-users")
	}
	i.Group = "gpu"
	if err := i.Install(); err != nil {
		t.Fatal(err)
	}
	u := read(t, i.unit())
	for _, want := range []string{"DynamicUser=yes", "Group=gpu", "RuntimeDirectory=resource-leased", "StateDirectory=resource-leased", "WantedBy=multi-user.target"} {
		if !strings.Contains(u, want) {
			t.Errorf("unit lacks %s:\n%s", want, u)
		}
	}
	if (*calls)[0] != "systemctl daemon-reload" {
		t.Fatal(*calls)
	}
	// A group-only daemon must not offer HTTP, which any local user can reach.
	c, err := config.Load(i.ConfigPath)
	if err != nil || c.HTTP != "" || c.SocketMode != 0o660 || c.Socket == "" || c.History == "" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestLaunchd(t *testing.T) {
	i, calls, _ := installer(t, "darwin", false)
	if err := i.Install(); err != nil {
		t.Fatal(err)
	}
	if p := read(t, i.plist()); !strings.Contains(p, "<string>"+i.bin()+"</string>") || strings.Contains(p, "UserName") {
		t.Fatal(p)
	}
	if got := (*calls)[len(*calls)-1]; got != "launchctl bootstrap gui/501 /home/Library/LaunchAgents/"+Label+".plist" {
		t.Fatal(got)
	}

	i, calls, _ = installer(t, "darwin", true)
	i.AllUsers = true
	if err := i.Install(); err != nil {
		t.Fatal(err)
	}
	if p := read(t, i.plist()); !strings.Contains(p, "<key>UserName</key><string>nobody</string>") {
		t.Fatal(p)
	}
	c, err := config.Load(i.ConfigPath)
	if err != nil || c.HTTP != config.DefaultHTTPAddr || c.SocketMode != 0o666 {
		t.Fatalf("%+v %v", c, err)
	}
	if err := i.Uninstall(); err != nil {
		t.Fatal(err)
	}
	if got := (*calls)[len(*calls)-1]; got != "launchctl bootout system/"+Label {
		t.Fatal(got)
	}
}

func TestUnitEscaping(t *testing.T) {
	i := &Installer{Home: "/a b", ConfigPath: "/c%d/$e"}
	if u := i.Unit(); !strings.Contains(u, `ExecStart="/a b/.local/bin/resource-leased" daemon --config "/c%%d/$$e"`) {
		t.Fatal(u)
	}
}
