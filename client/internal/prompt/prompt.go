// Package prompt locates a console input device when stdin is piped.
package prompt

import (
	"io"
	"os"
)

type stdinCloser struct{}

func (stdinCloser) Close() error { return nil }

func OpenInput() (io.Reader, io.Closer, error) {
	if info, err := os.Stdin.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
		return os.Stdin, stdinCloser{}, nil
	}
	file, err := openConsole()
	if err != nil {
		return nil, nil, err
	}
	return file, file, nil
}
