//go:build windows

package executor

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"time"
	"unsafe"
)

// kernel32 job-object API, called through the standard-library LazyDLL so the
// port adds no new dependencies (the Python implementation uses ctypes for
// the same calls).
var (
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	procOpenProcess        = kernel32.NewProc("OpenProcess")
	procCreateJobObjectW   = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJob  = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJob = kernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject = kernel32.NewProc("TerminateJobObject")
	procCloseHandle        = kernel32.NewProc("CloseHandle")
)

const (
	processTerminate               = 0x0001
	processQueryLimitedInformation = 0x0100
	jobObjectExtendedLimitInfo     = 9
	jobObjectLimitKillOnJobClose   = 0x2000
	creationNewProcessGroup        = 0x00000200
)

type jobIoCounters struct {
	readOperations  uint64
	writeOperations uint64
	otherOperations uint64
	readTransfer    uint64
	writeTransfer   uint64
	otherTransfer   uint64
}

type jobBasicLimitInfo struct {
	perProcessUserTimeLimit int64
	perJobUserTimeLimit     int64
	limitFlags              uint32
	minWorkingSetSize       uintptr
	maxWorkingSetSize       uintptr
	activeProcessLimit      uint32
	affinity                uintptr
	priorityClass           uint32
	schedulingClass         uint32
}

type jobExtendedLimitInfo struct {
	basic              jobBasicLimitInfo
	io                 jobIoCounters
	processMemoryLimit uintptr
	jobMemoryLimit     uintptr
	peakProcessMemory  uintptr
	peakJobMemory      uintptr
}

// processJob keeps the child and its descendants in one kill-on-close job,
// mirroring Python _WindowsJob.
type processJob struct {
	handle syscall.Handle
}

// setProcessGroup starts the child in a new process group
// (CREATE_NEW_PROCESS_GROUP), mirroring the Python creationflags.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: creationNewProcessGroup}
}

// newProcessJob attaches the child to a kill-on-close job object. Failures
// (for example nested-job restrictions) return nil so direct-child
// termination remains available, mirroring Python.
func newProcessJob(pid int) *processJob {
	job, err := createProcessJob(pid)
	if err != nil {
		return nil
	}
	return job
}

func createProcessJob(pid int) (*processJob, error) {
	job, _, createErr := procCreateJobObjectW.Call(0, 0)
	if job == 0 {
		return nil, lastError(createErr, "CreateJobObjectW failed")
	}
	pj := &processJob{handle: syscall.Handle(job)}

	proc, _, openErr := procOpenProcess.Call(
		uintptr(processTerminate|processQueryLimitedInformation), 0, uintptr(pid))
	if proc == 0 {
		pj.close()
		return nil, lastError(openErr, "OpenProcess failed")
	}
	defer procCloseHandle.Call(proc)

	info := jobExtendedLimitInfo{}
	info.basic.limitFlags = jobObjectLimitKillOnJobClose
	if _, _, setErr := procSetInformationJob.Call(
		uintptr(pj.handle), uintptr(jobObjectExtendedLimitInfo),
		uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Sizeof(info))); setErr != nil {
		pj.close()
		return nil, lastError(setErr, "SetInformationJobObject failed")
	}
	if _, _, assignErr := procAssignProcessToJob.Call(uintptr(pj.handle), proc); assignErr != nil {
		pj.close()
		return nil, lastError(assignErr, "AssignProcessToJobObject failed")
	}
	return pj, nil
}

func (j *processJob) close() {
	if j.handle != 0 {
		procCloseHandle.Call(uintptr(j.handle))
		j.handle = 0
	}
}

func closeProcessJob(job *processJob) {
	if job != nil {
		job.close()
	}
}

// terminateProcessTreeImpl terminates the job (or the direct child when no
// job is attached) and waits up to streamDrainBudget for the reap, mirroring
// the Windows branch of Python _terminate_process (no SIGTERM grace there).
func terminateProcessTreeImpl(cmd *exec.Cmd, job *processJob, exited chan processExit) error {
	if cmd.Process == nil {
		return nil
	}
	if job != nil && job.handle != 0 {
		procTerminateJobObject.Call(uintptr(job.handle), 1)
	} else {
		_ = cmd.Process.Kill()
	}
	select {
	case <-exited:
		return nil
	case <-time.After(streamDrainBudget):
		return nil
	}
}

func lastError(err error, msg string) error {
	if errno, ok := err.(syscall.Errno); ok && errno != 0 {
		return fmt.Errorf("%s: %w", msg, errno)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", msg, err)
	}
	return errors.New(msg)
}
