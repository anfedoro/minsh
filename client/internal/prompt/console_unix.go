//go:build !windows

package prompt

import "os"

func openConsole() (*os.File, error) { return os.OpenFile("/dev/tty", os.O_RDONLY, 0) }
