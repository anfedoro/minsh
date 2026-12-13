//go:build !windows

package localservice

import (
	"os"
	"syscall"
	"testing"
)

func assertProcessGone(t *testing.T, pid int) {
	t.Helper()
	if process, err := os.FindProcess(pid); err == nil {
		if err := process.Signal(syscall.Signal(0)); err == nil {
			t.Fatalf("child process %d is still alive", pid)
		}
	}
}
