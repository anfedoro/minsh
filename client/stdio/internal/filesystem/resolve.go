package filesystem

import (
	"os"
	"path/filepath"
	"strings"

	minsherrors "minsh/client/stdio/internal/errors"
)

// logicalPath validates and normalizes a raw workspace-relative path.
// It returns "." for the workspace root or a normalized path with "/"
// separators and no empty or "." components. ".." components and absolute
// paths are rejected before platform-native resolution.
func (s *Service) logicalPath(raw string, allowDot bool) (string, error) {
	if strings.ContainsRune(raw, 0) {
		return "", minsherrors.InvalidInputf("path must be a non-null string")
	}
	if isAbsolutePathLike(raw) {
		return "", minsherrors.Workspacef("absolute paths are not accepted; use a workspace-relative path")
	}
	normalized := strings.ReplaceAll(raw, "\\", "/")
	parts := make([]string, 0)
	for _, part := range strings.Split(normalized, "/") {
		if part == "" || part == "." {
			continue
		}
		parts = append(parts, part)
	}
	for _, part := range parts {
		if part == ".." {
			return "", minsherrors.Workspacef("path traversal is not accepted")
		}
	}
	if len(parts) == 0 {
		if !allowDot {
			return "", minsherrors.InvalidInputf("a file path is required")
		}
		return ".", nil
	}
	return strings.Join(parts, "/"), nil
}

// isAbsolutePathLike mirrors the pathlib checks: a POSIX absolute path, a
// Windows absolute or UNC path, or a Windows drive reference.
func isAbsolutePathLike(raw string) bool {
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") {
		return true
	}
	if len(raw) >= 2 && raw[1] == ':' && isASCIILetter(raw[0]) {
		return true
	}
	return false
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// safeReadPath resolves a workspace-relative read path and requires the
// result to stay inside the workspace. Links may be resolved only when the
// target remains inside the workspace.
func (s *Service) safeReadPath(raw string) (string, string, error) {
	logical, err := s.logicalPath(raw, true)
	if err != nil {
		return "", "", err
	}
	var candidate string
	if logical == "." {
		candidate = s.root
	} else {
		candidate = filepath.Join(s.root, logical)
	}
	resolved, err := resolveExistingPrefix(candidate)
	if err != nil {
		return "", "", minsherrors.Workspacef("Cannot resolve workspace path '%s': %v", raw, err)
	}
	if !s.inside(resolved) {
		return "", "", minsherrors.Workspacef("Path escapes workspace: %s", raw)
	}
	return resolved, s.relativePosix(resolved), nil
}

// safeMutationPath resolves a workspace-relative mutation path, requires it
// to stay inside the workspace, and rejects filesystem indirection in the
// target and every existing parent component.
func (s *Service) safeMutationPath(raw string) (string, string, error) {
	logical, err := s.logicalPath(raw, false)
	if err != nil {
		return "", "", err
	}
	candidate := filepath.Join(s.root, logical)
	resolved, err := resolveExistingPrefix(candidate)
	if err != nil {
		return "", "", minsherrors.Workspacef("Cannot resolve workspace path '%s': %v", raw, err)
	}
	if !s.inside(resolved) {
		return "", "", minsherrors.Workspacef("Path escapes workspace: %s", raw)
	}
	if err := s.rejectIndirection(candidate); err != nil {
		return "", "", err
	}
	return candidate, logical, nil
}

// inside reports whether an absolute path is the workspace root or a path below it.
func (s *Service) inside(path string) bool {
	if path == s.root {
		return true
	}
	return strings.HasPrefix(path, s.root+string(filepath.Separator))
}

// relativePosix returns the workspace-relative path with "/" separators, or "." for the root.
func (s *Service) relativePosix(path string) string {
	if path == s.root {
		return "."
	}
	relative := strings.TrimPrefix(path, s.root+string(filepath.Separator))
	return strings.ReplaceAll(relative, "\\", "/")
}

// rejectIndirection walks every component from the workspace root to the
// mutation path and rejects symlinks (and Windows junctions) anywhere in the chain.
func (s *Service) rejectIndirection(path string) error {
	if !s.inside(path) {
		return minsherrors.Workspacef("Mutation path is outside workspace")
	}
	relative := strings.TrimPrefix(path, s.root+string(filepath.Separator))
	current := s.root
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		if isIndirection(current) {
			return minsherrors.Workspacef("Mutation through filesystem indirection is forbidden: %s", part)
		}
	}
	return nil
}

// resolveExistingPrefix mirrors pathlib.Path.resolve(strict=False): it
// resolves symlinks in the longest existing prefix of the path and keeps the
// missing remainder verbatim.
func resolveExistingPrefix(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		return resolved, nil
	}
	parts := strings.Split(filepath.ToSlash(absolute), "/")
	if parts[0] != "" {
		parts = append([]string{""}, parts...)
	}
	for i := len(parts) - 1; i >= 1; i-- {
		prefix := strings.Join(parts[:i+1], "/")
		if prefix == "" {
			prefix = string(filepath.Separator)
		}
		if _, err := os.Stat(prefix); err != nil {
			continue
		}
		resolved, err := filepath.EvalSymlinks(prefix)
		if err != nil {
			return "", err
		}
		rest := parts[i+1:]
		if len(rest) == 0 {
			return resolved, nil
		}
		return filepath.Join(resolved, strings.Join(rest, string(filepath.Separator))), nil
	}
	return absolute, nil
}
