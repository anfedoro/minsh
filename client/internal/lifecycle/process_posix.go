//go:build !windows

package lifecycle

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"minsh/client/internal/fssecure"
)

func spawnDetached(cfg Config, logPath string) (*os.Process, error) {
	if err := fssecure.RejectSymlinkPath(logPath); err != nil {
		return nil, err
	}
	log, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	cmd := exec.Command(cfg.Command[0], cfg.Command[1:]...)
	cmd.Env = environment(cfg.Env)
	cmd.Dir = cfg.Dir
	cmd.Stdin = nil
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd.Process, nil
}

func openStartupLock(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
}
func processRunning(pid int) (bool, error) {
	if err := syscall.Kill(pid, 0); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return false, nil
		}
		if errors.Is(err, syscall.EPERM) {
			return false, err
		}
		return false, err
	}
	return !linuxZombie(pid), nil
}
func requestTerminate(pid int) error { return syscall.Kill(-pid, syscall.SIGTERM) }
func forceTerminate(pid int) error {
	err := syscall.Kill(-pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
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
		t := time.NewTimer(50 * time.Millisecond)
		select {
		case <-c.Done():
			t.Stop()
			return c.Err()
		case <-t.C:
		}
	}
}
func waitStartup(p *os.Process, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ok, _ := processRunning(p.Pid)
		if !ok {
			return errors.New("detached client exited during startup")
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil
}
func linuxZombie(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	fields := strings.Fields(string(b))
	return len(fields) > 2 && fields[2] == "Z"
}
