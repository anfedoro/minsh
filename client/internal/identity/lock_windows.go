//go:build windows

package identity

import (
	"os"
	"syscall"
	"unsafe"
)

const lockFileExclusive = 0x00000002

var (
	kernel32       = syscall.NewLazyDLL("kernel32.dll")
	lockFileExProc = kernel32.NewProc("LockFileEx")
	unlockFileProc = kernel32.NewProc("UnlockFileEx")
)

func lockFile(f *os.File) (func(), error) {
	var overlapped syscall.Overlapped
	if err := callLockFileEx(f, &overlapped); err != nil {
		return nil, err
	}
	return func() { _ = callUnlockFileEx(f, &overlapped) }, nil
}

func openLockFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
}

func callLockFileEx(f *os.File, overlapped *syscall.Overlapped) error {
	r1, _, err := lockFileExProc.Call(
		uintptr(syscall.Handle(f.Fd())),
		lockFileExclusive,
		0,
		1,
		0,
		uintptr(unsafe.Pointer(overlapped)),
	)
	if r1 == 0 {
		return err
	}
	return nil
}

func callUnlockFileEx(f *os.File, overlapped *syscall.Overlapped) error {
	r1, _, err := unlockFileProc.Call(
		uintptr(syscall.Handle(f.Fd())),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(overlapped)),
	)
	if r1 == 0 {
		return err
	}
	return nil
}
