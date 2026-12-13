//go:build !windows

package fssecure

import (
	"os"
	"path/filepath"
)

func finalizeReplacement(temporary, destination string) error {
	return os.Rename(temporary, destination)
}

func syncDirectory(path string) error {
	directory, err := os.Open(filepath.Clean(path))
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
