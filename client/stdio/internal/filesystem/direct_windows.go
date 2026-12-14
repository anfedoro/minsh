package filesystem

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func readOpenFlags() int { return os.O_RDONLY }

// Resolve one component at a time against the open parent. Check the
// returned handle before using it, including its long name (no DOS aliases).
func openChild(parent *os.File, part string) (*os.File, error) {
	if !filepath.IsLocal(part) || strings.ContainsAny(part, ":/\\") || strings.TrimRight(part, ". ") != part {
		return nil, os.ErrPermission
	}
	name, err := windows.NewNTUnicodeString(part)
	if err != nil {
		return nil, err
	}
	defer runtime.KeepAlive(parent)
	attrs := windows.OBJECT_ATTRIBUTES{RootDirectory: windows.Handle(parent.Fd()), ObjectName: name, Attributes: windows.OBJ_DONT_REPARSE}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	var h windows.Handle
	var status windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&h, windows.FILE_GENERIC_READ, &attrs, &status, nil, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		windows.FILE_OPEN, windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &info) != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		(info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 && info.NumberOfLinks != 1) {
		windows.CloseHandle(h)
		return nil, os.ErrPermission
	}
	buf := make([]uint16, 512)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	if err == nil && n >= uint32(len(buf)) && n <= 32768 {
		buf = make([]uint16, n+1)
		n, err = windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	}
	if err != nil || n >= uint32(len(buf)) || filepath.Base(windows.UTF16ToString(buf[:n])) != part {
		windows.CloseHandle(h)
		return nil, os.ErrPermission
	}
	return os.NewFile(uintptr(h), part), nil
}

func (s *Service) openDirect(raw string, root *os.File) (*os.File, string, error) {
	logical, err := s.logicalPath(raw, root == nil)
	if err != nil {
		return nil, "", err
	}
	parent := root
	if parent == nil {
		parent, err = s.anchor.Open(".")
		if err != nil {
			return nil, "", err
		}
		if logical == "." {
			return parent, logical, nil
		}
	}
	for _, part := range strings.Split(logical, "/") {
		child, err := openChild(parent, part)
		if parent != root {
			parent.Close()
		}
		if err != nil {
			return nil, "", err
		}
		parent = child
	}
	return parent, logical, nil
}
