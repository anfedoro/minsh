//go:build !windows

package executor

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// setProcessGroup runs the child as the leader of its own process group, the
// POSIX equivalent of Python start_new_session=True: killpg reaches the whole
// tree.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// processJob is a no-op placeholder on POSIX; the process group already
// covers descendant termination.
type processJob struct{}

func newProcessJob(pid int) *processJob { return &processJob{} }

func closeProcessJob(job *processJob) {}

// terminateProcessTreeImpl signals the child's process group: SIGTERM, then
// SIGKILL after terminateGrace. The final reap is bounded and suppressed,
// mirroring Python _terminate_process.
func terminateProcessTreeImpl(cmd *exec.Cmd, job *processJob, exited chan processExit) error {
	if cmd.Process == nil {
		return nil
	}
	pid := cmd.Process.Pid
	if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
	// The group can outlive its leader. Wait for the group, not just the
	// direct child, before deciding that escalation is unnecessary.
	deadline := time.Now().Add(terminateGrace)
	for time.Now().Before(deadline) {
		if errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	select {
	case <-exited:
		return nil
	case <-time.After(streamDrainBudget):
		return nil
	}
}
