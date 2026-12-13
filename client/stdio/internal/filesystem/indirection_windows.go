//go:build windows

package filesystem

import (
	"os"
	"syscall"
)

// isIndirection reports whether the path is a filesystem indirection target:
// a symlink or a reparse point such as a directory junction. Missing or
// inaccessible paths are not indirections, mirroring pathlib behavior.
func isIndirection(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	handle, err := syscall.Open(path, os.O_RDONLY, 0)
	if err != nil {
		return false
	}
	defer syscall.Close(handle)
	var fileInfo syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(handle, &fileInfo); err != nil {
		return false
	}
	return fileInfo.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}
