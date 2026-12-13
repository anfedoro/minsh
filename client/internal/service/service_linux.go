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
	out, err := exec.CommandContext(ctx, "systemctl", "--user", "show", "--property=ActiveState,ExecMainStatus", UnitName).CombinedOutput()
	if err != nil {
		return State{Installed: true, Detail: strings.TrimSpace(string(out))}, fmt.Errorf("inspect user service: %w", err)
	}
	props := make(map[string]string)
	for line := range strings.SplitSeq(string(out), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			props[key] = value
		}
	}
	state := props["ActiveState"]
	if state == "failed" && props["ExecMainStatus"] == strconv.Itoa(CredentialsRejectedExitCode) {
		state = "tunnel credentials rejected; check the endpoint and run login"
	}
	return State{Installed: true, Loaded: true, Running: state == "active", Detail: state}, nil
}

func run(ctx context.Context, args ...string) error {
	all := append([]string{"--user"}, args...)
	cmd := exec.CommandContext(ctx, "systemctl", all...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
