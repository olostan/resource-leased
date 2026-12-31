// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

// Package install sets up and removes the daemon as a background service: per
// user or system-wide, with systemd, launchd or the Windows service manager.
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
)

// Installer holds the choices, paths and side effects of install and uninstall.
type Installer struct {
	OS         string // runtime.GOOS
	Home       string
	Root       string // prefix of system paths; "" outside tests
	ConfigPath string
	Source     string // binary to install
	Out        io.Writer

	System   bool   // for the whole machine, not one user
	Group    string // system: members may use the daemon
	AllUsers bool   // system: every local user may use it
	User     string // system, Linux: account to run as instead of a dynamic one
	UID      int    // user ID, for launchd

	Run          func(name string, args ...string) error
	ActiveLeases func() int // 0 if no daemon is reachable
}

// Run executes a command, keeping its output for the error.
func Run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Install is safe to run again to upgrade.
func (i *Installer) Install() error {
	switch i.OS {
	case "linux":
		return i.systemdInstall()
	case "darwin":
		return i.launchdInstall()
	case "windows":
		return i.windowsInstall()
	}
	return i.unsupported()
}

// Uninstall removes the service and binary. The config file is kept.
func (i *Installer) Uninstall() error {
	if n := i.ActiveLeases(); n > 0 {
		fmt.Fprintf(i.Out, "warning: dropping %d active lease(s)\n", n)
	}
	var err error
	switch i.OS {
	case "linux":
		err = i.systemdUninstall()
	case "darwin":
		err = i.launchdUninstall()
	case "windows":
		err = i.windowsUninstall()
	default:
		return i.unsupported()
	}
	if err == nil {
		fmt.Fprintf(i.Out, "kept    %s\n", i.ConfigPath)
	}
	return err
}

func (i *Installer) unsupported() error {
	return fmt.Errorf("no service installer for %s; run `resource-leased daemon` with your service manager", i.OS)
}

// system is a path that only an administrator can write.
func (i *Installer) system(path string) string { return filepath.Join(i.Root, path) }

// bin and link are the daemon binary and its short name on Linux and macOS.
func (i *Installer) binDir() string {
	if i.System {
		return i.system("/usr/local/bin")
	}
	return filepath.Join(i.Home, ".local", "bin")
}
func (i *Installer) bin() string  { return filepath.Join(i.binDir(), binName) }
func (i *Installer) link() string { return filepath.Join(i.binDir(), linkName) }

// checkAccess makes a system install say who may use the daemon.
func (i *Installer) checkAccess() error {
	if i.System && (i.Group == "") == !i.AllUsers {
		return errors.New("a system install needs --group NAME (its members may use the daemon) or --all-users")
	}
	if !i.System && (i.Group != "" || i.AllUsers || i.User != "") {
		return errors.New("--group, --all-users and --user need --system")
	}
	return nil
}

// installBinary places the binary and the rlease symlink.
func (i *Installer) installBinary() error {
	if err := os.MkdirAll(i.binDir(), 0o755); err != nil {
		return err
	}
	if fi, err := os.Lstat(i.link()); err == nil && fi.Mode()&fs.ModeSymlink == 0 {
		return fmt.Errorf("%s exists and is not a symlink; not overwriting", i.link())
	}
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
	return nil
}

// writeConfig creates the config file, keeping an existing one. settings are
// the values that differ from the built-in defaults.
func (i *Installer) writeConfig(settings map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(i.ConfigPath), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(i.ConfigPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	switch {
	case errors.Is(err, fs.ErrExist):
		fmt.Fprintf(i.Out, "kept      %s\n", i.ConfigPath)
		return nil
	case err != nil:
		return err
	}
	_, werr := f.WriteString(Config(settings))
	// Chmod: the umask must not hide a system config from the service account.
	if err := errors.Join(werr, f.Chmod(0o644), f.Close()); err != nil {
		return err
	}
	fmt.Fprintf(i.Out, "created   %s\n", i.ConfigPath)
	return nil
}

// Config returns the default configuration with settings applied.
func Config(settings map[string]string) string {
	text := config.Default
	var added []string
	for _, key := range []string{"http", "socket", "socket_mode", "history_file"} {
		value, ok := settings[key]
		if !ok {
			continue
		}
		if key == "http" {
			text = strings.Replace(text, `http: "`+config.DefaultHTTPAddr+`"`, fmt.Sprintf("http: %q", value), 1)
			continue
		}
		added = append(added, fmt.Sprintf("%s: %q", key, value))
	}
	if len(added) == 0 {
		return text
	}
	header, rest, _ := strings.Cut(text, "\n")
	return header + "\n\n# Set by install.\n" + strings.Join(added, "\n") + "\n" + rest
}

// restart restarts the service, unless that would forget held leases.
func (i *Installer) restart(leases int, how string, restart func() error) error {
	if leases > 0 {
		fmt.Fprintf(i.Out, "\nNOT restarting: %d active lease(s) would be lost. When idle, run:\n  %s\n(Config changes alone need no restart: rlease reload)\n", leases, how)
		return nil
	}
	if err := restart(); err != nil {
		return err
	}
	fmt.Fprintln(i.Out, "enabled and started resource-leased")
	return nil
}

func (i *Installer) remove(paths ...string) error {
	for _, p := range paths {
		switch err := os.Remove(p); {
		case err == nil:
			fmt.Fprintf(i.Out, "removed %s\n", p)
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
	}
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
	// Windows has no file modes to set.
	if cerr := tmp.Chmod(0o755); cerr != nil && filepath.Ext(dst) != ".exe" {
		err = errors.Join(err, cerr)
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return replace(tmp.Name(), dst)
}
