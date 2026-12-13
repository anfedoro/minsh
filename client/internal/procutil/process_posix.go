//go:build !windows

package procutil

import (
	"os"
	"os/exec"
	"syscall"
)

func configure(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return nil
}

func attachProcess(_ *exec.Cmd) (func(), error) { return func() {}, nil }

func requestTermination(process *os.Process) { _ = syscall.Kill(-process.Pid, syscall.SIGTERM) }
func forceTermination(process *os.Process) {
	_ = syscall.Kill(-process.Pid, syscall.SIGKILL)
	_ = process.Kill()
}
