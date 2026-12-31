// Copyright 2026 Valentyn Shybanov
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/olostan/resource-leased/internal/platform"
)

// ServiceName names the Windows service and the per-user startup entry.
const ServiceName = "resource-leased"

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

// replace moves src over dst. A running program cannot be overwritten on
// Windows, but it can be renamed out of the way.
func replace(src, dst string) error {
	old := dst + ".old"
	_ = os.Remove(old)
	if err := os.Rename(dst, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		return err
	}
	_ = os.Remove(old) // fails while it runs; the next upgrade removes it
	return nil
}

func (i *Installer) winDir() string {
	if i.System {
		return filepath.Join(os.Getenv("ProgramFiles"), ServiceName)
	}
	return filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", ServiceName)
}

func (i *Installer) winLog() string {
	return filepath.Join(filepath.Dir(i.ConfigPath), "daemon.log")
}

func (i *Installer) winArgs() []string {
	return []string{"daemon", "--config", i.ConfigPath, "--log-file", i.winLog()}
}

func (i *Installer) windowsInstall() error {
	if i.Group != "" || i.AllUsers || i.User != "" {
		return errors.New("--group, --all-users and --user are not used on Windows: every local user may use a system daemon")
	}
	leases := i.ActiveLeases()
	bin := filepath.Join(i.winDir(), binName+".exe")
	if err := os.MkdirAll(i.winDir(), 0o755); err != nil {
		return err
	}
	// The running daemon keeps its file, so this works before stopping it.
	for _, dst := range []string{bin, filepath.Join(i.winDir(), linkName+".exe")} {
		if err := copyExecutable(i.Source, dst); err != nil {
			return fmt.Errorf("install binary: %w", err)
		}
		fmt.Fprintf(i.Out, "installed %s\n", dst)
	}
	var err error
	if i.System {
		err = i.windowsSystem(bin, leases)
	} else {
		err = i.windowsUser(bin, leases)
	}
	if err == nil {
		fmt.Fprintf(i.Out, "\nAdd this folder to your PATH to run rlease:\n  %s\n", i.winDir())
	}
	return err
}

// windowsUser starts the daemon at logon through the registry.
func (i *Installer) windowsUser(bin string, leases int) error {
	if err := i.writeConfig(nil); err != nil {
		return err
	}
	words := []string{syscall.EscapeArg(bin)}
	for _, a := range append(i.winArgs(), "--detach") {
		words = append(words, syscall.EscapeArg(a))
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.SetStringValue(ServiceName, strings.Join(words, " ")); err != nil {
		return err
	}
	fmt.Fprintf(i.Out, "starts at logon: HKCU\\%s\\%s\n", runKey, ServiceName)
	return i.restart(leases, "sign out and in again", func() error {
		if err := i.stopUserDaemon(); err != nil {
			return err
		}
		return exec.Command(bin, append(i.winArgs(), "--detach")...).Run()
	})
}

// stopUserDaemon stops the daemon recorded next to its socket, if it runs.
func (i *Installer) stopUserDaemon() error {
	data, err := os.ReadFile(platform.UserSocket() + ".pid")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return nil
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return nil // already gone
	}
	defer windows.CloseHandle(h)
	// The PID may have been reused: only stop our own program.
	name := make([]uint16, windows.MAX_PATH)
	size := uint32(len(name))
	if err := windows.QueryFullProcessImageName(h, 0, &name[0], &size); err != nil {
		return nil
	}
	if !strings.HasPrefix(strings.ToLower(filepath.Base(windows.UTF16ToString(name[:size]))), binName) {
		return nil
	}
	if err := windows.TerminateProcess(h, 0); err != nil {
		return fmt.Errorf("stop the running daemon: %w", err)
	}
	if _, err := windows.WaitForSingleObject(h, 5000); err != nil {
		return err
	}
	// A killed daemon cannot tidy up after itself.
	return i.remove(platform.UserSocket(), platform.UserSocket()+".pid")
}

// windowsSystem installs a service running as LocalSystem, which may see every
// process whose lease it watches.
func (i *Installer) windowsSystem(bin string, leases int) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("service manager (run as Administrator): %w", err)
	}
	defer m.Disconnect()
	s, err := m.OpenService(ServiceName)
	installed := err == nil

	dir := filepath.Dir(i.ConfigPath)
	// Any user may create folders in ProgramData. A service running as
	// LocalSystem must not read a config someone else planted there.
	if !installed {
		if err := trustedOwner(i.ConfigPath); err != nil {
			return err
		}
	}
	run := filepath.Dir(platform.SystemSocket())
	state := filepath.Dir(platform.SystemHistory())
	for _, d := range []string{dir, run, state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if err := i.writeConfig(map[string]string{"socket": platform.SystemSocket(), "history_file": platform.SystemHistory()}); err != nil {
		return err
	}
	// SIDs: SYSTEM, Administrators, Users. Users may connect, not configure.
	const system, admins, users = "*S-1-5-18", "*S-1-5-32-544", "*S-1-5-32-545"
	for _, args := range [][]string{
		{dir, "/setowner", admins, "/t", "/c", "/q"},
		{dir, "/inheritance:r", "/grant:r", system + ":(OI)(CI)F", admins + ":(OI)(CI)F", users + ":(OI)(CI)RX", "/q"},
		{run, "/grant:r", users + ":(OI)(CI)M", "/q"},
	} {
		if err := i.Run("icacls", args...); err != nil {
			return err
		}
	}

	cfg := mgr.Config{StartType: mgr.StartAutomatic, DisplayName: "resource-leased", Description: "Cooperative local resource leases"}
	if installed {
		old, err := s.Config()
		if err != nil {
			return err
		}
		old.StartType = mgr.StartAutomatic
		words := []string{syscall.EscapeArg(bin)}
		for _, a := range i.winArgs() {
			words = append(words, syscall.EscapeArg(a))
		}
		old.BinaryPathName = strings.Join(words, " ")
		if err := s.UpdateConfig(old); err != nil {
			return err
		}
	} else if s, err = m.CreateService(ServiceName, bin, cfg, i.winArgs()...); err != nil {
		return err
	}
	defer s.Close()
	restart := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: 2 * time.Second}
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{restart, restart, restart}, 86400); err != nil {
		return err
	}
	return i.restart(leases, "Restart-Service "+ServiceName, func() error {
		if err := stopService(s); err != nil {
			return err
		}
		return s.Start()
	})
}

// trustedOwner accepts a missing file, or one owned by an administrator.
func trustedOwner(path string) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return nil
	}
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	if owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) || owner.IsWellKnown(windows.WinLocalSystemSid) {
		return nil
	}
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err == nil && owner.Equals(me.User.Sid) {
		return nil
	}
	return fmt.Errorf("%s belongs to another account; check it and delete it first", path)
}

func stopService(s *mgr.Service) error {
	st, err := s.Query()
	if err != nil || st.State == svc.Stopped {
		return err
	}
	if _, err := s.Control(svc.Stop); err != nil {
		return err
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if st, err = s.Query(); err != nil || st.State == svc.Stopped {
			return err
		}
	}
	return errors.New("the service did not stop")
}

func (i *Installer) windowsUninstall() error {
	if i.System {
		m, err := mgr.Connect()
		if err != nil {
			return fmt.Errorf("service manager (run as Administrator): %w", err)
		}
		defer m.Disconnect()
		if s, err := m.OpenService(ServiceName); err == nil {
			defer s.Close()
			if err := stopService(s); err != nil {
				fmt.Fprintf(i.Out, "warning: %v\n", err)
			}
			if err := s.Delete(); err != nil {
				return err
			}
			fmt.Fprintln(i.Out, "removed service "+ServiceName)
		}
	} else {
		if k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE); err == nil {
			_ = k.DeleteValue(ServiceName)
			k.Close()
		}
		if err := i.stopUserDaemon(); err != nil {
			fmt.Fprintf(i.Out, "warning: %v\n", err)
		}
	}
	for _, n := range []string{linkName + ".exe", binName + ".exe"} {
		p := filepath.Join(i.winDir(), n)
		if err := i.remove(p); err != nil {
			// Uninstalling with the installed program itself: it is running.
			if err := os.Rename(p, p+".old"); err != nil {
				return err
			}
			fmt.Fprintf(i.Out, "in use, delete later: %s.old\n", p)
		}
	}
	return nil
}
