//go:build windows

package prompt

import "os"

func openConsole() (*os.File, error) { return os.OpenFile("CONIN$", os.O_RDONLY, 0) }
