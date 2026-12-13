//go:build windows

package supervisor

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	stateKernel32   = syscall.NewLazyDLL("kernel32.dll")
	stateLockProc   = stateKernel32.NewProc("LockFileEx")
	stateUnlockProc = stateKernel32.NewProc("UnlockFileEx")
)

func withStateLock(path string, fn func() error) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	var overlapped syscall.Overlapped
	const lockExclusive = 2
	if result, _, callErr := stateLockProc.Call(uintptr(syscall.Handle(f.Fd())), lockExclusive, 0, 1, 0, uintptr(unsafe.Pointer(&overlapped))); result == 0 {
		return callErr
	}
	defer stateUnlockProc.Call(uintptr(syscall.Handle(f.Fd())), 0, 1, 0, uintptr(unsafe.Pointer(&overlapped)))
	return fn()
}
