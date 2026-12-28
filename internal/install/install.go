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

// Package install sets up and removes the systemd --user service.
package install

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/olostan/resource-leased/internal/config"
)

const (
	binName  = "resource-leased"
	linkName = "rlease"
	unitName = "resource-leased.service"
)

// Installer holds the paths and side effects of install and uninstall.
type Installer struct {
	Home         string
	UnitDir      string
	ConfigPath   string
	Source       string // binary to install
	Out          io.Writer
	Systemctl    func(args ...string) error // runs `systemctl --user`
	ActiveLeases func() int                 // 0 if no daemon is reachable
}

// Systemctl runs `systemctl --user args...`.
func Systemctl(args ...string) error {
	out, err := exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl --user %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// UnitDir returns the systemd user unit directory.
func UnitDir(home string) string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "systemd", "user")
}

// Unit renders the service file.
func Unit(bin, cfg string) string {
	// systemd expands % specifiers and $ variables in ExecStart.
	q := func(s string) string {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$").Replace(s) + `"`
	}
	return fmt.Sprintf(`[Unit]
Description=resource-leased: cooperative local resource leases

[Service]
Type=simple
ExecStart=%s daemon --config %s
ExecReload=/bin/kill -HUP $MAINPID
Restart=on-failure
RestartSec=2

[Install]
WantedBy=default.target
`, q(bin), q(cfg))
}

func (i *Installer) bin() string  { return filepath.Join(i.Home, ".local", "bin", binName) }
func (i *Installer) link() string { return filepath.Join(i.Home, ".local", "bin", linkName) }
func (i *Installer) unit() string { return filepath.Join(i.UnitDir, unitName) }

// Install is safe to run again to upgrade.
func (i *Installer) Install() error {
	for _, d := range []string{filepath.Dir(i.bin()), i.UnitDir, filepath.Dir(i.ConfigPath)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if fi, err := os.Lstat(i.link()); err == nil && fi.Mode()&fs.ModeSymlink == 0 {
		return fmt.Errorf("%s exists and is not a symlink; not overwriting", i.link())
	}
	// Ask before replacing anything: the running daemon still holds the leases.
	leases := i.ActiveLeases()

	if err := copyExecutable(i.Source, i.bin()); err != nil {
		return fmt.Errorf("install binary: %w", err)
	}
	fmt.Fprintf(i.Out, "installed %s\n", i.bin())
	if err := os.Remove(i.link()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Symlink(binName, i.link()); err != nil {
		return err
	}
	fmt.Fprintf(i.Out, "linked    %s\n", i.link())

	f, err := os.OpenFile(i.ConfigPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	switch {
	case errors.Is(err, fs.ErrExist):
		fmt.Fprintf(i.Out, "kept      %s\n", i.ConfigPath)
	case err != nil:
		return err
	default:
		_, werr := f.WriteString(config.Default)
		if err := errors.Join(werr, f.Close()); err != nil {
			return err
		}
		fmt.Fprintf(i.Out, "created   %s\n", i.ConfigPath)
	}

	if err := os.WriteFile(i.unit(), []byte(Unit(i.bin(), i.ConfigPath)), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(i.Out, "wrote     %s\n", i.unit())
	if err := i.Systemctl("daemon-reload"); err != nil {
		return err
	}
	if err := i.Systemctl("enable", unitName); err != nil {
		return err
	}
	if leases > 0 {
		fmt.Fprintf(i.Out, "\nNOT restarting: %d active lease(s) would be lost. When idle, run:\n  systemctl --user restart %s\n(Config changes alone need no restart: rlease reload)\n", leases, unitName)
	} else if err := i.Systemctl("restart", unitName); err != nil {
		return err
	} else {
		fmt.Fprintf(i.Out, "enabled and started %s\n", unitName)
	}

	fmt.Fprint(i.Out, `
Fish shell (~/.config/fish/config.fish):
  fish_add_path ~/.local/bin
  abbr -a rls 'rlease status'

Fish completions (~/.config/fish/completions/rlease.fish):
  complete -c rlease -f
  complete -c rlease -n __fish_use_subcommand -a 'acquire release renew resources status events stats reload version daemon install uninstall'
  complete -c rlease -n '__fish_seen_subcommand_from acquire release renew' -a 'gpu0 gpu1'
`)
	return nil
}

// Uninstall removes the service and binary. The config file is kept.
func (i *Installer) Uninstall() error {
	if n := i.ActiveLeases(); n > 0 {
		fmt.Fprintf(i.Out, "warning: dropping %d active lease(s)\n", n)
	}
	// Failure here (e.g. the unit is already gone) must not block removal.
	if err := i.Systemctl("disable", "--now", unitName); err != nil {
		fmt.Fprintf(i.Out, "warning: %v\n", err)
	}
	for _, p := range []string{i.unit(), i.link(), i.bin()} {
		switch err := os.Remove(p); {
		case err == nil:
			fmt.Fprintf(i.Out, "removed %s\n", p)
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
	}
	if err := i.Systemctl("daemon-reload"); err != nil {
		return err
	}
	fmt.Fprintf(i.Out, "kept    %s\n", i.ConfigPath)
	return nil
}

// copyExecutable replaces dst atomically, so a running binary can be upgraded.
func copyExecutable(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), "."+binName+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	_, err = io.Copy(tmp, in)
	if err = errors.Join(err, tmp.Chmod(0o755), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}
