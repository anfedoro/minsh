package filesystem

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	minsherrors "minsh/client/stdio/internal/errors"
)

// ReadLimits bound individual files, directory enumeration, and search work.
type ReadLimits struct {
	MaxFileBytes         int64 `json:"max_file_bytes" toml:"max_file_bytes"`
	MaxSearchBytes       int64 `json:"max_search_bytes" toml:"max_search_bytes"`
	MaxSearchOutputBytes int64 `json:"max_search_output_bytes" toml:"max_search_output_bytes"`
	MaxSearchEntries     int   `json:"max_search_entries" toml:"max_search_entries"`
	MaxDirectoryEntries  int   `json:"max_directory_entries" toml:"max_directory_entries"`
}

// DefaultReadLimits returns finite limits for all filesystem read operations.
func DefaultReadLimits() ReadLimits {
	return ReadLimits{16 << 20, 64 << 20, 1 << 20, 10000, 10000}
}

// Validate rejects disabled or excessively large resource limits.
func (l ReadLimits) Validate() error {
	if l.MaxFileBytes <= 0 || l.MaxFileBytes > 64<<20 ||
		l.MaxSearchBytes <= 0 || l.MaxSearchBytes > 1<<30 ||
		l.MaxSearchOutputBytes <= 0 || l.MaxSearchOutputBytes > 16<<20 ||
		l.MaxSearchEntries <= 0 || l.MaxSearchEntries > 100000 ||
		l.MaxDirectoryEntries <= 0 || l.MaxDirectoryEntries > 100000 {
		return fmt.Errorf("invalid filesystem read limits")
	}
	return nil
}

var (
	errReadLimit  = errors.New("file exceeds the read byte limit")
	errNotRegular = errors.New("path is not a regular file")
)

// Close releases the pinned workspace directory handle.
func (s *Service) Close() error { return s.anchor.Close() }

func supportsRootedReads() bool {
	// These platforms implement Root with a pinned directory handle and
	// traversal-resistant opens. Do not silently downgrade on other targets.
	return runtime.GOOS == "linux" || runtime.GOOS == "darwin" || runtime.GOOS == "windows"
}

func (s *Service) openReadPath(raw string, root *os.File) (*os.File, string, error) {
	if s.noLinks {
		return s.openDirect(raw, root)
	}
	_, logical, err := s.safeReadPath(raw)
	if err != nil {
		return nil, "", err
	}
	file, err := s.anchor.OpenFile(logical, readOpenFlags(), 0)
	if err != nil {
		// Root rejects absolute symlinks. Preserve the not-found diagnostic
		// for a broken absolute link whose target is inside this workspace,
		// using only rooted metadata access for the diagnostic.
		if target, linkErr := s.anchor.Readlink(logical); linkErr == nil && filepath.IsAbs(target) && s.inside(filepath.Clean(target)) {
			if _, statErr := s.anchor.Stat(s.relativePosix(filepath.Clean(target))); errors.Is(statErr, os.ErrNotExist) {
				err = statErr
			}
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", minsherrors.NotFoundf("File not found: %s", raw)
		}
		return nil, "", minsherrors.Workspacef("Cannot open workspace path: %s", raw)
	}
	return file, logical, nil
}

func (s *Service) readRegular(ctx context.Context, raw string, limit int64) ([]byte, string, error) {
	return s.readInto(ctx, raw, limit, nil, nil)
}

func (s *Service) readInto(ctx context.Context, raw string, limit int64, scratch []byte, root *os.File) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	file, logical, err := s.openReadPath(raw, root)
	if err != nil {
		return nil, "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, "", minsherrors.Workspacef("Cannot stat workspace file: %s", raw)
	}
	if !info.Mode().IsRegular() {
		return nil, "", errNotRegular
	}
	if info.Size() > limit {
		return nil, "", errReadLimit
	}
	// Reserve an extra byte to detect growth past the limit on the open file.
	data := slices.Grow(scratch[:0], int(info.Size())+1)
	for {
		if err := ctx.Err(); err != nil {
			return data, "", err
		}
		if len(data) == cap(data) {
			data = slices.Grow(data, chunkSize)
		}
		size := min(chunkSize, cap(data)-len(data), int(limit)-len(data)+1)
		n, readErr := file.Read(data[len(data) : len(data)+size])
		data = data[:len(data)+n]
		if int64(len(data)) > limit {
			return data, "", errReadLimit
		}
		if readErr == io.EOF {
			return data, logical, nil
		}
		if readErr != nil {
			return data, "", minsherrors.Workspacef("Cannot read workspace file: %s", raw)
		}
	}
}

func (s *Service) readDirectory(ctx context.Context, raw string) ([]os.DirEntry, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	file, logical, err := s.openReadPath(raw, nil)
	if err != nil {
		return nil, "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.IsDir() {
		return nil, "", minsherrors.InvalidInputf("Path is not a directory: %s", raw)
	}
	entries, err := file.ReadDir(s.limits.MaxDirectoryEntries + 1)
	if err != nil && err != io.EOF {
		return nil, "", minsherrors.Workspacef("Cannot list workspace directory: %s", raw)
	}
	if len(entries) > s.limits.MaxDirectoryEntries {
		return nil, "", minsherrors.InvalidInputf("Directory exceeds the entry limit: %s", raw)
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	return entries, logical, nil
}

// Entries enumerates one directory through the same pinned root as reads.
func (s *Service) Entries(ctx context.Context, raw string) ([]os.DirEntry, error) {
	entries, _, err := s.readDirectory(ctx, raw)
	return entries, err
}

// Metadata uses the pinned descriptor rather than re-opening a directory entry by name.
func (s *Service) Metadata(name string) (os.FileInfo, error) {
	f, _, err := s.openReadPath(name, nil)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}
