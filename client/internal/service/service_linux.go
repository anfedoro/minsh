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
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || int(info.Sys().(*syscall.Stat_t).Uid) != uid {
		return fmt.Errorf("%s must be a private directory owned by UID %d (0700)", dir, uid)
	}
	bus := filepath.Join(dir, "bus")
	info, err = os.Lstat(bus)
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
	_, runtimeSet := os.LookupEnv("XDG_RUNTIME_DIR")
	_, busSet := os.LookupEnv("DBUS_SESSION_BUS_ADDRESS")
	if !runtimeSet && !busSet {
		if err := userBus(dir, os.Getuid()); err != nil {
			return nil, fmt.Errorf("user bus unavailable: %w (check your login session with loginctl user-status)", err)
		}
		cmd.Env = append(cmd.Environ(), "XDG_RUNTIME_DIR="+dir)
	}
	return cmd, nil
}

func systemctl(ctx context.Context, args ...string) ([]byte, error) {
	cmd, err := userCommand(ctx, "/run/user/"+strconv.Itoa(os.Getuid()), args...)
	if err != nil {
		return nil, err
	}
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("systemctl --user %s: %w (check the user bus and systemctl --user status %s)", args[0], err, UnitName)
	}
	return out, nil
}
