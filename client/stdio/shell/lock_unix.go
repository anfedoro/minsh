//go:build linux || darwin

package shell

import (
	"golang.org/x/sys/unix"
	"os"
)

func lockJobs(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) }
