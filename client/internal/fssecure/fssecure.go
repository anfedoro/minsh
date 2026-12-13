// Package fssecure provides small, private-file persistence primitives.
package fssecure

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// PreparePrivateDir creates path and applies private POSIX permissions.
// Windows uses the directory's normal ACLs; Unix mode bits are not portable.
func PreparePrivateDir(path string) error {
	if err := RejectSymlinkPath(path); err != nil {
		return err
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0002 != 0 {
		return errors.New("private directory is world-writable")
	}
	return os.Chmod(path, 0700)
}

// CreatePrivateTemp creates a 0600 temporary file in dir. The caller must
// finalize it with FinalizePrivateTemp or remove it after an error.
func CreatePrivateTemp(dir, pattern string) (*os.File, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" {
		if err := f.Chmod(0600); err != nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
			return nil, err
		}
	}
	return f, nil
}

// FinalizePrivateTemp durably replaces destination with f's contents.
// POSIX syncs the file, renames over the existing destination, and syncs the
// containing directory. Windows uses an atomic replace-existing Win32 move;
// Windows filesystem and storage devices still determine the practical
// durability of a flushed file, so this is not a power-loss guarantee.
func FinalizePrivateTemp(f *os.File, destination string) error {
	if f == nil {
		return errors.New("temporary file is nil")
	}
	temporary := f.Name()
	removeTemporary := true
	defer func() {
		if removeTemporary {
			_ = os.Remove(temporary)
		}
	}()
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if info, err := os.Lstat(destination); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return errors.New("destination is not a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := finalizeReplacement(temporary, destination); err != nil {
		return err
	}
	removeTemporary = false
	if runtime.GOOS != "windows" {
		if err := syncDirectory(filepath.Dir(destination)); err != nil {
			return err
		}
	}
	return nil
}

// WritePrivateFile writes data through the private durable replacement path.
func WritePrivateFile(path string, data []byte) error {
	parent := filepath.Dir(path)
	if err := PreparePrivateDir(parent); err != nil {
		return fmt.Errorf("prepare private directory: %w", err)
	}
	f, err := CreatePrivateTemp(parent, "."+filepath.Base(path)+".")
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return err
	}
	return FinalizePrivateTemp(f, path)
}

// WritePrivateFileExclusive creates a private file only when the destination
// does not already exist. The temporary file and destination share a directory
// so linking is atomic and cannot replace an existing config.
func WritePrivateFileExclusive(path string, data []byte) error {
	parent := filepath.Dir(path)
	if err := PreparePrivateDir(parent); err != nil {
		return fmt.Errorf("prepare private directory: %w", err)
	}
	f, err := CreatePrivateTemp(parent, "."+filepath.Base(path)+".")
	if err != nil {
		return err
	}
	temporary := f.Name()
	defer os.Remove(temporary)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Link(temporary, path); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if err := syncDirectory(parent); err != nil {
			return err
		}
	}
	return nil
}

// SyncDirectory flushes directory metadata where the platform supports it.
func SyncDirectory(path string) error { return syncDirectory(path) }

// RejectSymlinkPath rejects symlinked path components without following them.
// It also rejects non-directory intermediate components. Missing final and
// trailing components are allowed so callers can create them safely.
func RejectSymlinkPath(path string) error {
	clean, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return err
	}
	volume := filepath.VolumeName(clean)
	remainder := strings.TrimPrefix(clean, volume)
	current := volume + string(os.PathSeparator)
	for _, component := range strings.Split(strings.Trim(remainder, string(os.PathSeparator)), string(os.PathSeparator)) {
		if component == "" {
			continue
		}
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("path contains a symlink")
		}
		if !info.IsDir() && current != clean {
			return errors.New("path contains a non-directory component")
		}
	}
	return nil
}
