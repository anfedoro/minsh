//go:build windows

package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"minsh/client/internal/fssecure"
)

const (
	processQueryLimitedInformation = 0x1000
	processTerminate               = 0x0001
	synchronize                    = 0x00100000
	waitObject0                    = 0
	waitTimeout                    = 0x102
	errorInvalidParameter          = 87
	jobObjectExtendedLimitInfo     = 9
	jobObjectLimitKillOnJobClose   = 0x00002000
	processSetQuota                = 0x0100
	createDetachedProcess          = 0x00000008
)

type jobBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobExtendedLimitInformation struct {
	BasicLimitInformation jobBasicLimitInformation
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

var kernel32 = syscall.NewLazyDLL("kernel32.dll")
var (
	openProcess          = kernel32.NewProc("OpenProcess")
	waitForSingleObject  = kernel32.NewProc("WaitForSingleObject")
	terminateProcess     = kernel32.NewProc("TerminateProcess")
	closeHandle          = kernel32.NewProc("CloseHandle")
	createJobObject      = kernel32.NewProc("CreateJobObjectW")
	setInformationJob    = kernel32.NewProc("SetInformationJobObject")
	assignJobProcess     = kernel32.NewProc("AssignProcessToJobObject")
	setHandleInformation = kernel32.NewProc("SetHandleInformation")
)

func spawnDetached(cfg Config, logPath string) (*os.Process, error) {
	if err := fssecure.RejectSymlinkPath(logPath); err != nil {
		return nil, err
	}
	log, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	cmd := exec.Command(cfg.Command[0], cfg.Command[1:]...)
	cmd.Env = environment(cfg.Env)
	cmd.Dir = cfg.Dir
	cmd.Stdout = log
	cmd.Stderr = log
	job, _, callErr := createJobObject.Call(0, 0)
	if job == 0 {
		return nil, fmt.Errorf("CreateJobObject: %w", callErr)
	}
	closeJob := func() { _, _, _ = closeHandle.Call(job) }
	limits := jobExtendedLimitInformation{BasicLimitInformation: jobBasicLimitInformation{LimitFlags: jobObjectLimitKillOnJobClose}}
	if result, _, callErr := setInformationJob.Call(job, jobObjectExtendedLimitInfo, uintptr(unsafe.Pointer(&limits)), unsafe.Sizeof(limits)); result == 0 {
		closeJob()
		return nil, fmt.Errorf("SetInformationJobObject: %w", callErr)
	}
	// Keeping an inheritable job handle in the detached process makes the job
	// live beyond this manager invocation and covers all of its descendants.
	if result, _, callErr := setHandleInformation.Call(job, 1, 1); result == 0 {
		closeJob()
		return nil, fmt.Errorf("SetHandleInformation: %w", callErr)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags:              createDetachedProcess,
		AdditionalInheritedHandles: []syscall.Handle{syscall.Handle(job)},
	}
	if err := cmd.Start(); err != nil {
		closeJob()
		return nil, err
	}
	processHandle, _, callErr := openProcess.Call(processTerminate|processSetQuota|processQueryLimitedInformation, 0, uintptr(cmd.Process.Pid))
	if processHandle == 0 {
		closeJob()
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("OpenProcess: %w", callErr)
	}
	if result, _, callErr := assignJobProcess.Call(job, processHandle); result == 0 {
		_, _, _ = closeHandle.Call(processHandle)
		closeJob()
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("AssignProcessToJobObject: %w", callErr)
	}
	_, _, _ = closeHandle.Call(processHandle)
	closeJob()
	return cmd.Process, nil
}
func openStartupLock(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}
func processRunning(pid int) (bool, error) {
	h, _, err := openProcess.Call(processQueryLimitedInformation|synchronize, 0, uintptr(pid))
	if h == 0 {
		if errno, ok := err.(syscall.Errno); ok && errno == errorInvalidParameter {
			return false, nil
		}
		return false, err
	}
	defer closeHandle.Call(h)
	result, _, err := waitForSingleObject.Call(h, 0)
	if result == waitTimeout {
		return true, nil
	}
	if result == waitObject0 {
		return false, nil
	}
	return false, err
}
func requestTerminate(pid int) error { return nil }
func forceTerminate(pid int) error {
	h, _, err := openProcess.Call(processTerminate, 0, uintptr(pid))
	if h == 0 {
		return err
	}
	defer closeHandle.Call(h)
	r, _, err := terminateProcess.Call(h, 1)
	if r == 0 {
		return err
	}
	return nil
}
func waitGone(ctx context.Context, pid int, timeout time.Duration) error {
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		ok, err := processRunning(pid)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		select {
		case <-c.Done():
			return c.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}
func waitStartup(p *os.Process, timeout time.Duration) error {
	time.Sleep(minDuration(timeout, 50*time.Millisecond))
	ok, _ := processRunning(p.Pid)
	if !ok {
		return errors.New("detached client exited during startup")
	}
	return nil
}
func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}
