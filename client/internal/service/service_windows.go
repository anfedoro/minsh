//go:build windows

package service

import (
	"context"
	"errors"
	"golang.org/x/sys/windows"

	"minsh/client/internal/winservice"
)

func winConfig(c Config) winservice.Config {
	return winservice.Config{Name: Name, DisplayName: "MINSH Client", Description: "MINSH Client", Executable: c.Executable, ConfigPath: c.ConfigPath, StateDir: c.StateDir, Account: c.Account}
}

func install(_ context.Context, c Config) error   { return winservice.Install(winConfig(c)) }
func uninstall(_ context.Context, _ Config) error { return winservice.Uninstall(Name) }
func start(_ context.Context, _ Config) error     { return winservice.Start(Name) }
func stop(_ context.Context, _ Config) error      { return winservice.Stop(Name) }
func restart(_ context.Context, _ Config) error {
	if err := winservice.Stop(Name); err != nil {
		return err
	}
	return winservice.Start(Name)
}
func inspect(_ context.Context, _ Config) (State, error) {
	status, pid, err := winservice.Query(Name)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return State{Detail: "not installed"}, nil
		}
		return State{}, err
	}
	return State{PID: pid, Installed: true, Loaded: true, Running: status == "running", Detail: status}, nil
}
