//go:build !linux && !darwin

package filesystem

import "os"

func readOpenFlags() int { return os.O_RDONLY }

func (s *Service) openDirect(string, *os.File) (*os.File, string, error) {
	return nil, "", os.ErrPermission
}
