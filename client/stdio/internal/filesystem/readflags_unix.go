//go:build linux || darwin

package filesystem

import (
	"os"
	"syscall"
)

// Nonblocking opens prevent a raced-in FIFO from waiting for a writer.
func readOpenFlags() int { return os.O_RDONLY | syscall.O_NONBLOCK | syscall.O_NOCTTY }
