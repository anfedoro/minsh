//go:build windows

package procutil

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

const (
	jobObjectExtendedLimitInfo   = 9
	jobObjectLimitKillOnJobClose = 0x00002000
	processTerminate             = 0x0001
	processSetQuota              = 0x0100
	processQueryLimitedInfo      = 0x1000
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

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	createJobObject          = kernel32.NewProc("CreateJobObjectW")
	setInformationJobObject  = kernel32.NewProc("SetInformationJobObject")
	assignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
	openProcess              = kernel32.NewProc("OpenProcess")
	closeHandle              = kernel32.NewProc("CloseHandle")
)

func configure(_ *exec.Cmd) error { return nil }

func attachProcess(cmd *exec.Cmd) (func(), error) {
	handle, _, callErr := createJobObject.Call(0, 0)
	if handle == 0 {
		return nil, fmt.Errorf("CreateJobObject: %w", callErr)
	}
	job := syscall.Handle(handle)
	closeJob := func() { _, _, _ = closeHandle.Call(uintptr(job)) }

	limits := jobExtendedLimitInformation{
		BasicLimitInformation: jobBasicLimitInformation{LimitFlags: jobObjectLimitKillOnJobClose},
	}
	result, _, callErr := setInformationJobObject.Call(
		uintptr(job),
		jobObjectExtendedLimitInfo,
		uintptr(unsafe.Pointer(&limits)),
		unsafe.Sizeof(limits),
	)
	if result == 0 {
		closeJob()
		return nil, fmt.Errorf("SetInformationJobObject: %w", callErr)
	}

	processHandle, _, callErr := openProcess.Call(
		processTerminate|processSetQuota|processQueryLimitedInfo,
		0,
		uintptr(cmd.Process.Pid),
	)
	if processHandle == 0 {
		closeJob()
		return nil, fmt.Errorf("OpenProcess: %w", callErr)
	}
	defer func() { _, _, _ = closeHandle.Call(processHandle) }()

	result, _, callErr = assignProcessToJobObject.Call(uintptr(job), processHandle)
	if result == 0 {
		closeJob()
		return nil, fmt.Errorf("AssignProcessToJobObject: %w", callErr)
	}
	return closeJob, nil
}

func requestTermination(process *os.Process) { _ = process.Signal(os.Interrupt) }
func forceTermination(process *os.Process)   { _ = process.Kill() }
