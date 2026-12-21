package update

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"minsh/client/internal/fssecure"
	"minsh/client/internal/service"
	"minsh/client/internal/winservice"
)

func installationError(bin string, info os.FileInfo) string {
	// Detached mode tracks the original PID. Windows cannot preserve it on exec.
	if strings.EqualFold(filepath.Base(bin), "minsh.exe") && os.Getenv("MINSH_CLIENT_DETACHED_CHILD") != "1" &&
		fssecure.PrivateFile(bin, info) && fssecure.PrivateFile(filepath.Dir(bin), nil) {
		return ""
	}
	return "install"
}

func move(from, to string) error {
	a, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	b, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	return windows.MoveFile(a, b)
}

func (p *Plan) replace() error {
	// Windows can rename a running executable, but cannot overwrite it.
	if err := move(p.bin, p.backup); err != nil {
		return err
	}
	if err := move(p.temp, p.bin); err != nil {
		_ = move(p.backup, p.bin)
		return err
	}
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "--service" {
		args = []string{"--resume-updated-service"}
	}
	cmd := exec.Command(p.bin, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		if move(p.bin, p.temp) == nil {
			_ = move(p.backup, p.bin)
		}
		return err
	}
	return cmd.Process.Release()
}

// ResumeService waits for the previous service entry point to return.
func ResumeService() error {
	for range 120 {
		status, _, err := winservice.Query(service.Name)
		if err != nil {
			return err
		}
		if status == "stopped" {
			return winservice.Start(service.Name)
		}
		time.Sleep(250 * time.Millisecond)
	}
	return os.ErrDeadlineExceeded
}
