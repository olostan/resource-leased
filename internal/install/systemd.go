// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/olostan/resource-leased/internal/platform"
)

const unitName = "resource-leased.service"

func (i *Installer) unit() string {
	if i.System {
		return i.system("/etc/systemd/system/" + unitName)
	}
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		dir = filepath.Join(i.Home, ".config")
	}
	return filepath.Join(dir, "systemd", "user", unitName)
}

func (i *Installer) systemctl(args ...string) error {
	if !i.System {
		args = append([]string{"--user"}, args...)
	}
	return i.Run("systemctl", args...)
}

// Unit renders the service file of the installer's choices.
func (i *Installer) Unit() string {
	// systemd expands % specifiers and $ variables in ExecStart.
	q := func(s string) string {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$").Replace(s) + `"`
	}
	service, target := "", "default.target"
	if i.System {
		target = "multi-user.target"
		if i.User != "" {
			service += "User=" + i.User + "\n"
		} else {
			service += "DynamicUser=yes\n"
		}
		if i.Group != "" {
			service += "Group=" + i.Group + "\n"
		}
		service += "RuntimeDirectory=resource-leased\nRuntimeDirectoryMode=0755\nStateDirectory=resource-leased\n"
	}
	return fmt.Sprintf(`[Unit]
Description=resource-leased: cooperative local resource leases

[Service]
Type=simple
ExecStart=%s daemon --config %s
ExecReload=/bin/kill -HUP $MAINPID
Restart=on-failure
RestartSec=2
%s
[Install]
WantedBy=%s
`, q(i.bin()), q(i.ConfigPath), service, target)
}

// systemSettings are the config values of a system-wide daemon.
func (i *Installer) systemSettings() map[string]string {
	if !i.System {
		return nil
	}
	s := map[string]string{"socket": platform.SystemSocket(), "history_file": platform.SystemHistory()}
	if i.AllUsers {
		s["socket_mode"] = "0666"
	} else {
		s["socket_mode"] = "0660"
		s["http"] = "" // any local user could use it, whatever the group
	}
	return s
}

func (i *Installer) systemdInstall() error {
	if err := i.checkAccess(); err != nil {
		return err
	}
	// Ask before replacing anything: the running daemon still holds the leases.
	leases := i.ActiveLeases()
	if err := i.installBinary(); err != nil {
		return err
	}
	if err := i.writeConfig(i.systemSettings()); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(i.unit()), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(i.unit(), []byte(i.Unit()), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(i.Out, "wrote     %s\n", i.unit())
	if err := i.systemctl("daemon-reload"); err != nil {
		return err
	}
	if err := i.systemctl("enable", unitName); err != nil {
		return err
	}
	how := "systemctl --user restart " + unitName
	if i.System {
		how = "sudo systemctl restart " + unitName
	}
	return i.restart(leases, how, func() error { return i.systemctl("restart", unitName) })
}

func (i *Installer) systemdUninstall() error {
	// Failure here (e.g. the unit is already gone) must not block removal.
	if err := i.systemctl("disable", "--now", unitName); err != nil {
		fmt.Fprintf(i.Out, "warning: %v\n", err)
	}
	if err := i.remove(i.unit(), i.link(), i.bin()); err != nil {
		return err
	}
	return i.systemctl("daemon-reload")
}
