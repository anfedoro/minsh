//go:build linux

package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"minsh/client/internal/fssecure"
)

func unitPath() (string, error) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(configDir, "systemd", "user", UnitName), nil
}

func install(ctx context.Context, c Config) error {
	unit, err := SystemdUnit(c)
	if err != nil {
		return err
	}
	// Check before creating or replacing the unit, even on a reinstall.
	if err := CheckUserSession(ctx); err != nil {
		return err
	}
	if err := fssecure.PreparePrivateDir(c.StateDir); err != nil {
		return fmt.Errorf("prepare state directory: %w", err)
	}
	path, err := unitPath()
	if err != nil {
		return err
	}
	if err := writeManaged(path, unit); err != nil {
		return err
	}
	if err := run(ctx, "daemon-reload"); err != nil {
		return err
	}
	return run(ctx, "enable", UnitName)
}

func uninstall(ctx context.Context, c Config) error {
	path, err := unitPath()
	if err != nil {
		return err
	}
	if err := fssecure.RejectSymlinkPath(filepath.Dir(path)); err != nil {
		return fmt.Errorf("service directory is unsafe: %w", err)
	}
	managed, err := isManaged(path)
	if err != nil {
		return err
	}
	if !managed {
		return nil
	}
	if err := run(ctx, "disable", "--now", UnitName); err != nil {
		return err
	}
	if err := removeManaged(path); err != nil {
		return err
	}
	return run(ctx, "daemon-reload")
}

func start(ctx context.Context, _ Config) error   { return run(ctx, "start", UnitName) }
func stop(ctx context.Context, _ Config) error    { return run(ctx, "stop", UnitName) }
func restart(ctx context.Context, _ Config) error { return run(ctx, "restart", UnitName) }

func inspect(ctx context.Context, _ Config) (State, error) {
	path, err := unitPath()
	if err != nil {
		return State{}, err
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return State{Detail: "not installed"}, nil
	} else if err != nil {
		return State{}, err
	}
	out, err := systemctl(ctx, "show", "--property=ActiveState,ExecMainStatus,MainPID", UnitName)
	if err != nil {
		return State{Installed: true, Detail: "unknown"}, err
	}
	props := make(map[string]string)
	for line := range strings.SplitSeq(string(out), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			props[key] = value
		}
	}
	state := props["ActiveState"]
	if state == "" {
		return State{Installed: true, Detail: "unknown"}, errors.New("systemctl did not report service state")
	}
	pid, _ := strconv.Atoi(props["MainPID"])
	if state == "failed" && props["ExecMainStatus"] == strconv.Itoa(CredentialsRejectedExitCode) {
		state = "tunnel credentials rejected; check the endpoint and run login"
	}
	return State{PID: pid, Installed: true, Loaded: true, Running: state == "active", Detail: state}, nil
}

func run(ctx context.Context, args ...string) error {
	_, err := systemctl(ctx, args...)
	return err
}

func userBus(dir string, uid int) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("runtime directory %s is missing", dir)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || int(info.Sys().(*syscall.Stat_t).Uid) != uid {
		return fmt.Errorf("%s must be a private directory owned by UID %d (0700)", dir, uid)
	}
	bus := filepath.Join(dir, "bus")
	info, err = os.Lstat(bus)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("user bus socket %s is missing", bus)
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 || int(info.Sys().(*syscall.Stat_t).Uid) != uid {
		return fmt.Errorf("%s must be a user-owned socket", bus)
	}
	return unix.Access(bus, unix.W_OK)
}

func userCommand(ctx context.Context, dir string, args ...string) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...)
	if cmd.Err != nil {
		return nil, errors.New("systemctl unavailable. Install systemd or check PATH. Use 'minsh run' for foreground operation")
	}
	_, runtimeSet := os.LookupEnv("XDG_RUNTIME_DIR")
	_, busSet := os.LookupEnv("DBUS_SESSION_BUS_ADDRESS")
	if !runtimeSet && !busSet {
		if err := userBus(dir, os.Getuid()); err != nil {
			return nil, sessionUnavailable(err.Error())
		}
		cmd.Env = append(cmd.Environ(), "XDG_RUNTIME_DIR="+dir)
	}
	return cmd, nil
}

func sessionUnavailable(reason string) error {
	uid := os.Getuid()
	return fmt.Errorf("systemd user session unavailable for UID %d (%s).\n"+
		"  Log in directly as the MINSH user and check: loginctl user-status %[1]d\n"+
		"  For startup at boot and after logout, an administrator can run:\n"+
		"    sudo loginctl enable-linger %[1]d\n"+
		"    sudo systemctl start user@%[1]d.service\n"+
		"  To install after login, run as the MINSH user: minsh service install && minsh service start\n"+
		"  Without a user service, use 'minsh run' in the foreground", uid, reason)
}

// CheckUserSession queries the manager itself. A socket can outlive a session,
// and the MINSH unit need not exist yet.
func CheckUserSession(ctx context.Context) error {
	return checkUserSession(ctx, runtimeDir())
}

func runtimeDir() string {
	return "/run/user/" + strconv.Itoa(os.Getuid())
}

func checkUserSession(ctx context.Context, dir string) error {
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd, err := userCommand(probe, dir, "show", "--property=Version", "--value")
	if err != nil {
		return err
	}
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if probe.Err() != nil {
		return sessionUnavailable("systemctl --user show: " + probe.Err().Error())
	}
	if err != nil || strings.TrimSpace(string(out)) == "" {
		return sessionUnavailable("systemctl --user show failed. Check XDG_RUNTIME_DIR and DBUS_SESSION_BUS_ADDRESS")
	}
	return nil
}

func systemctl(ctx context.Context, args ...string) ([]byte, error) {
	cmd, err := userCommand(ctx, runtimeDir(), args...)
	if err != nil {
		return nil, err
	}
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("systemctl --user %s: %w (check the user bus and systemctl --user status %s)", args[0], err, UnitName)
	}
	return out, nil
}
