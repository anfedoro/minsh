//go:build !linux && !darwin

package shell

import "os"

func lockJobs(*os.File) error { return os.ErrPermission }
