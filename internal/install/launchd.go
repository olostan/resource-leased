// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
)

// Label names the launchd job.
const Label = "io.github.olostan.resource-leased"

const macSystemDir = "/Library/Application Support/resource-leased"

func (i *Installer) plist() string {
	if i.System {
		return i.system("/Library/LaunchDaemons/" + Label + ".plist")
	}
	return filepath.Join(i.Home, "Library", "LaunchAgents", Label+".plist")
}

func (i *Installer) launchLog() string {
	if i.System {
		return i.system(macSystemDir + "/state/daemon.log")
	}
	return filepath.Join(i.Home, "Library", "Logs", "resource-leased.log")
}

func (i *Installer) domain() string {
	if i.System {
		return "system"
	}
	return "gui/" + strconv.Itoa(i.UID)
}

// Plist renders the launchd job of the installer's choices.
func (i *Installer) Plist() string {
	esc := func(s string) string {
		var b bytes.Buffer
		xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	account := ""
	if i.System {
		name := i.User
		if name == "" {
			name = "nobody"
		}
		account = "\t<key>UserName</key><string>" + esc(name) + "</string>\n"
		if i.Group != "" {
			account += "\t<key>GroupName</key><string>" + esc(i.Group) + "</string>\n"
		}
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>daemon</string>
		<string>--config</string>
		<string>%s</string>
	</array>
%s	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
	<key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`, Label, esc(i.bin()), esc(i.ConfigPath), account, esc(i.launchLog()))
}

// ownDirs creates the directories the service account writes to.
func (i *Installer) ownDirs() error {
	name := i.User
	if name == "" {
		name = "nobody"
	}
	uid, gid := -1, -1
	if i.Root == "" { // tests have no accounts to hand files to
		u, err := user.Lookup(name)
		if err != nil {
			return err
		}
		if uid, err = strconv.Atoi(u.Uid); err != nil {
			return err
		}
		if i.Group != "" {
			g, err := user.LookupGroup(i.Group)
			if err != nil {
				return err
			}
			if gid, err = strconv.Atoi(g.Gid); err != nil {
				return err
			}
		}
	}
	for _, d := range []string{"run", "state"} {
		dir := i.system(macSystemDir + "/" + d)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			return err
		}
		if i.Root == "" {
			if err := os.Chown(dir, uid, gid); err != nil {
				return err
			}
		}
	}
	return nil
}

func (i *Installer) launchdInstall() error {
	if err := i.checkAccess(); err != nil {
		return err
	}
	leases := i.ActiveLeases()
	if err := i.installBinary(); err != nil {
		return err
	}
	if err := i.writeConfig(i.systemSettings()); err != nil {
		return err
	}
	if i.System {
		if err := i.ownDirs(); err != nil {
			return err
		}
	}
	for _, d := range []string{filepath.Dir(i.plist()), filepath.Dir(i.launchLog())} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(i.plist(), []byte(i.Plist()), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(i.Out, "wrote     %s\n", i.plist())
	target := i.domain() + "/" + Label
	how := "launchctl kickstart -k " + target
	if i.System {
		how = "sudo " + how
	}
	return i.restart(leases, how, func() error {
		// Unload first so that a changed plist is read; it may not be loaded.
		_ = i.Run("launchctl", "bootout", target)
		if err := i.Run("launchctl", "enable", target); err != nil {
			return err
		}
		return i.Run("launchctl", "bootstrap", i.domain(), i.plist())
	})
}

func (i *Installer) launchdUninstall() error {
	if err := i.Run("launchctl", "bootout", i.domain()+"/"+Label); err != nil {
		fmt.Fprintf(i.Out, "warning: %v\n", err)
	}
	return i.remove(i.plist(), i.link(), i.bin())
}
