//go:build !linux && !darwin && !windows

package service

import (
	"context"
	"errors"
)

var errUnsupported = errors.New("background services are not supported on this platform")

func install(context.Context, Config) error          { return errUnsupported }
func uninstall(context.Context, Config) error        { return errUnsupported }
func start(context.Context, Config) error            { return errUnsupported }
func stop(context.Context, Config) error             { return errUnsupported }
func restart(context.Context, Config) error          { return errUnsupported }
func inspect(context.Context, Config) (State, error) { return State{}, errUnsupported }
