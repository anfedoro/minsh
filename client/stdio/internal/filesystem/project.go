package filesystem

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// OpenProject pins a strict descendant of the access root. Only ordinary
// directory components may be selected as a session's root.
func (s *Service) OpenProject(path string) (*Service, error) {
	if relative, ok := RelativeToRoot(s.root, path); ok {
		path = relative
	}
	logical, err := s.logicalPath(path, false)
	if err != nil {
		return nil, err
	}
	parent := s.anchor
	for _, name := range strings.Split(logical, "/") {
		info, err := parent.Lstat(name)
		if err != nil || !info.IsDir() {
			if parent != s.anchor {
				parent.Close()
			}
			return nil, fmt.Errorf("project path must contain only existing directories")
		}
		next, err := parent.OpenRoot(name)
		if parent != s.anchor {
			parent.Close()
		}
		if err != nil {
			return nil, err
		}
		opened, err := next.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			next.Close()
			return nil, fmt.Errorf("project directory changed during selection")
		}
		parent = next
	}
	project := *s
	project.root = filepath.Join(s.root, logical)
	project.anchor = parent
	return &project, nil
}
