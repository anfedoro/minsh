//go:build !linux && !darwin && !windows

package shell

import "os"

func lockJobs(*os.File) error { return os.ErrPermission }
