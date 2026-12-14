package shell

import (
	"os"

	"golang.org/x/sys/windows"
)

// Closing the job store releases this nonblocking byte-range lock.
func lockJobs(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
}
