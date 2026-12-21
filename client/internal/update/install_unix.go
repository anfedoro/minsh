//go:build !windows

package update

import (
	"os"
	"path/filepath"
	"syscall"
)

func installationError(bin string, old os.FileInfo) string {
	dir, err := os.Stat(filepath.Dir(bin))
	if err != nil || filepath.Base(bin) != "minsh" {
		return "install"
	}
	for _, info := range []os.FileInfo{old, dir} {
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return "install"
		}
		if stat.Uid != uint32(os.Geteuid()) {
			return "install_owner"
		}
	}
	if dir.Mode().Perm()&0022 != 0 {
		return "install_directory"
	}
	if old.Mode().Perm()&0022 != 0 {
		return "install_binary"
	}
	return ""
}

func (p *Plan) replace() error {
	if err := os.Link(p.bin, p.backup); err != nil {
		return err
	}
	if err := os.Rename(p.temp, p.bin); err != nil {
		os.Remove(p.backup)
		return err
	}
	err := syscall.Exec(p.bin, os.Args, os.Environ())
	if restore := os.Rename(p.backup, p.bin); restore != nil {
		return restore
	}
	return err
}

func ResumeService() error { return os.ErrInvalid }
