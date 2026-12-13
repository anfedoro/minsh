//go:build !windows

package filesystem

import "os"

// isIndirection reports whether the path is a filesystem indirection target
// (a symlink on POSIX). Missing or inaccessible paths are not indirections,
// mirroring pathlib which swallows the lookup errors.
func isIndirection(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeSymlink != 0
}
