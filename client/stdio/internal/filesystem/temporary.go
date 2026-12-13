package filesystem

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// SystemTemporaryDirectory is /tmp on Unix and the account's OS temporary
// directory on Windows. TMPDIR cannot broaden the Unix exception.
func SystemTemporaryDirectory() string {
	if runtime.GOOS == "windows" {
		return os.TempDir()
	}
	return "/tmp"
}

// ValidateTemporaryDirectory prevents platform fallback or configuration
// mistakes from turning the temporary exception into a whole-volume/home grant.
func ValidateTemporaryDirectory(root string) error {
	if !filepath.IsAbs(root) || filepath.Dir(root) == root {
		return fmt.Errorf("system temporary directory must be a non-root absolute directory")
	}
	if runtime.GOOS == "windows" {
		home, _ := os.UserHomeDir()
		for _, wide := range []string{home, os.Getenv("SystemRoot"), os.Getenv("WINDIR")} {
			if wide != "" && strings.EqualFold(filepath.Clean(root), filepath.Clean(wide)) {
				return fmt.Errorf("system temporary directory must not fall back to the home or Windows directory")
			}
		}
	}
	return nil
}

// RelativeToRoot accepts an absolute path under exactly this root. It rejects
// traversal before normalization, and never resolves untrusted symlinks here.
func RelativeToRoot(root, raw string) (string, bool) {
	if !isAbsolutePathLike(raw) || strings.ContainsRune(raw, 0) {
		return "", false
	}
	normalized := strings.ReplaceAll(raw, "\\", "/")
	for _, component := range strings.Split(normalized, "/") {
		if component == ".." {
			return "", false
		}
	}
	base := strings.TrimRight(filepath.ToSlash(root), "/")
	if len(normalized) < len(base) {
		return "", false
	}
	equal := normalized[:len(base)] == base
	if runtime.GOOS == "windows" {
		equal = strings.EqualFold(normalized[:len(base)], base)
	}
	if !equal {
		return "", false
	}
	if len(normalized) == len(base) {
		return ".", true
	}
	if normalized[len(base)] != '/' {
		return "", false
	}
	return strings.TrimPrefix(normalized[len(base):], "/"), true
}

func (s *Service) resultPath(logical string) string {
	if s.absoluteResults {
		return filepath.ToSlash(filepath.Join(s.root, logical))
	}
	return logical
}
