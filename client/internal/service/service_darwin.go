//go:build darwin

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

func agentPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", LaunchLabel+".plist"), nil
}

func domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }
func target() string { return domain() + "/" + LaunchLabel }

func install(ctx context.Context, c Config) error {
	plist, err := LaunchdPlist(c)
	if err != nil {
		return err
	}
	if err := fssecure.PreparePrivateDir(c.StateDir); err != nil {
		return fmt.Errorf("prepare state directory: %w", err)
	}
	path, err := agentPath()
	if err != nil {
		return err
	}
	return writeManaged(path, plist)
}

func uninstall(ctx context.Context, _ Config) error {
	path, err := agentPath()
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
	state, err := inspect(ctx, Config{})
	if err != nil {
		return err
	}
	if state.Loaded {
		if err := launchctl(ctx, "bootout", target()); err != nil {
			return err
		}
	}
	return removeManaged(path)
}

func start(ctx context.Context, _ Config) error {
	path, err := agentPath()
	if err != nil {
		return err
	}
	state, err := inspect(ctx, Config{})
	if err != nil {
		return err
	}
	if !state.Installed {
		return errors.New("LaunchAgent is not installed")
	}
	if state.Running {
		return nil
	}
	if state.Loaded {
		return launchctl(ctx, "kickstart", target())
	}
	return launchctl(ctx, "bootstrap", domain(), path)
}

func stop(ctx context.Context, _ Config) error {
	state, err := inspect(ctx, Config{})
	if err != nil || !state.Loaded {
		return err
	}
	return launchctl(ctx, "bootout", target())
}
func restart(ctx context.Context, c Config) error {
	if err := stop(ctx, c); err != nil {
		return err
	}
	return start(ctx, c)
}

func inspect(ctx context.Context, _ Config) (State, error) {
	path, err := agentPath()
	if err != nil {
		return State{}, err
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return State{Detail: "not installed"}, nil
	} else if err != nil {
		return State{}, err
	}
	out, err := exec.CommandContext(ctx, "launchctl", "print", target()).CombinedOutput()
	if err != nil {
		return State{Installed: true, Detail: "not loaded"}, nil
	}
	state := State{Installed: true, Loaded: true, Detail: "loaded"}
	for line := range strings.SplitSeq(string(out), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " = ")
		if !ok {
			continue
		}
		switch key {
		case "pid":
			state.PID, _ = strconv.Atoi(value)
		case "state":
			state.Running = value == "running"
		}
	}
	return state, nil
}

func launchctl(ctx context.Context, args ...string) error {
	out, err := exec.CommandContext(ctx, "launchctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("launchctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
