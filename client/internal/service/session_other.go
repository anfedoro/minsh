//go:build !linux

package service

import "context"

// CheckUserSession is only needed for Linux user services.
func CheckUserSession(context.Context) error { return nil }
