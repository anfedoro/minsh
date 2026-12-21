//go:build !windows

// Package winservice exposes the Windows SCM boundary without making other
// packages conditional at build time.
package winservice

import (
	"context"
	"errors"
)

var ErrUnsupported = errors.New("Windows Service Control Manager is unavailable on this platform")

func DomainController() bool { return false }

type Runtime func(context.Context) error

func Install(Config) error              { return ErrUnsupported }
func Uninstall(string) error            { return ErrUnsupported }
func Start(string) error                { return ErrUnsupported }
func Stop(string) error                 { return ErrUnsupported }
func Query(string) (string, int, error) { return "", 0, ErrUnsupported }
func Run(Config, Runtime) error         { return ErrUnsupported }
