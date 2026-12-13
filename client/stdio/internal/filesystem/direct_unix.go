//go:build linux || darwin

package filesystem

import (
	"os"
	"runtime"
	"strings"

	"golang.org/x/sys/unix"
)

// A scan may lend its root handle until all readers finish. Never share
// a descendant across reads: a rename can remove it from the visible tree.
func (s *Service) openDirect(raw string, root *os.File) (*os.File, string, error) {
	logical, e := s.logicalPath(raw, root == nil)
	if e != nil {
		return nil, "", e
	}
	borrowed := root != nil
	if !borrowed {
		root, e = s.anchor.Open(".")
		if e != nil {
			return nil, "", e
		}
		if logical == "." {
			return root, logical, nil
		}
		defer root.Close()
	}
	// Only the final file needs an os.File and a runtime poll descriptor.
	base := int(root.Fd())
	defer runtime.KeepAlive(root)
	// A borrowed descriptor can outlive a permission change. Opening a
	// child checks search permission, but not read access to the root.
	if borrowed {
		if err := unix.Faccessat(base, ".", unix.R_OK, unix.AT_EACCESS); err != nil {
			return nil, "", err
		}
	}
	parent := base
	flags := readOpenFlags() | unix.O_CLOEXEC | unix.O_NOFOLLOW
	for remaining := logical; ; {
		part, rest, more := strings.Cut(remaining, "/")
		mode := flags
		if more {
			mode |= unix.O_DIRECTORY
		}
		fd, err := unix.Openat(parent, part, mode, 0)
		if parent != base {
			unix.Close(parent)
		}
		if err != nil {
			return nil, "", err
		}
		if !more {
			var st unix.Stat_t
			if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT == unix.S_IFREG && st.Nlink > 1 {
				unix.Close(fd)
				return nil, "", os.ErrPermission
			}
			return os.NewFile(uintptr(fd), part), logical, nil
		}
		parent, remaining = fd, rest
	}
}
