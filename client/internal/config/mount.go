package config

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode"

	"minsh/client/internal/model"
)

func containsPath(dir, target string) bool {
	rel, err := filepath.Rel(dir, target)
	return err == nil && filepath.IsLocal(rel)
}

// Resolve existing ancestors even when the state directory is not yet created.
func privatePath(name string) (string, error) {
	p, err := filepath.Abs(name)
	if err != nil {
		return "", err
	}
	var tail []string
	for {
		root, err := filepath.EvalSymlinks(p)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				root = filepath.Join(root, tail[i])
			}
			return root, nil
		}
		if !os.IsNotExist(err) || filepath.Dir(p) == p {
			return "", err
		}
		tail = append(tail, filepath.Base(p))
		p = filepath.Dir(p)
	}
}

func ValidateMounts(mounts []model.Mount, private ...string) error {
	names := map[string]bool{"agents.md": true, "proc": true}
	var roots []string
	for _, m := range mounts {
		name := strings.ToLower(m.Node())
		if names[name] || m.Name == "" || m.Name == "." || m.Name == ".." || strings.ContainsAny(m.Name, "/\\") || strings.IndexFunc(m.Name, unicode.IsControl) >= 0 {
			return errors.New("invalid or duplicate mount name")
		}
		names[name] = true
		switch m.Type {
		case "filesystem":
			if m.Discovery != "" || len(m.Command)+len(m.AllowTools) > 0 || m.ToolModes != nil || !filepath.IsAbs(m.Path) {
				return errors.New("filesystem mount requires an absolute directory")
			}
			root, e := filepath.EvalSymlinks(m.Path)
			fi, err := os.Stat(root)
			if e != nil || err != nil || !fi.IsDir() || filepath.Dir(root) == root || filepath.Clean(m.Path) != root {
				return errors.New("mount must be an existing canonical non-root directory")
			}
			for _, other := range roots {
				if containsPath(root, other) || containsPath(other, root) {
					return errors.New("overlapping filesystem mounts")
				}
			}
			roots = append(roots, root)
			for _, name := range private {
				p, err := privatePath(name)
				if err != nil || containsPath(p, root) {
					return errors.New("mount overlaps private client files")
				}
				if containsPath(root, p) {
					// A home mount must hide the whole top-level subtree.
					// Hiding just the current file misses temporary files and future state.
					rel, err := filepath.Rel(root, p)
					top, _, nested := strings.Cut(filepath.ToSlash(rel), "/")
					if err != nil || !nested || !m.Excluded(top) {
						return errors.New("mount overlaps private client files")
					}
				}
			}
			for rel, bits := range m.Rules {
				if !ValidRule(rel, bits) || m.Excluded(rel) {
					return invalidMode
				}
			}
			for _, p := range m.Permissions {
				switch p {
				case "list", "read", "search", "image", "pdf", "create", "write", "delete":
				default:
					return fmt.Errorf("invalid permission on mount %q", m.Name)
				}
			}
			for _, pat := range m.Exclude {
				if !filepath.IsLocal(pat) || strings.Contains(pat, "\\") || len(pat) > 512 {
					return errors.New("invalid exclusion")
				}
				for _, seg := range strings.Split(pat, "/") {
					if _, err := path.Match(seg, ""); err != nil || seg == ".." || seg == "" || seg == "." {
						return errors.New("invalid exclusion pattern")
					}
				}
			}
		case "mcp":
			if m.Discovery != "" && m.Discovery != "auto" {
				return errors.New("MCP discovery must be auto or omitted")
			}
			if m.Discovery == "auto" && len(m.AllowTools) != 0 {
				return errors.New("remove allow_tools before enabling automatic discovery")
			}
			if m.Path != "" || len(m.Rules)+len(m.Permissions)+len(m.Exclude) != 0 || len(m.Command) == 0 || !filepath.IsAbs(m.Command[0]) {
				return errors.New("MCP mount requires an absolute executable and no filesystem options")
			}
			for _, a := range m.Command {
				if strings.ContainsRune(a, 0) {
					return errors.New("invalid program argument")
				}
			}
			for _, t := range m.AllowTools {
				if t == "" || t == "*" || strings.IndexFunc(t, unicode.IsControl) >= 0 {
					return errors.New("allow_tools must contain explicit names")
				}
			}
			for tool, mode := range m.ToolModes {
				if tool == "" || tool == "*" || strings.IndexFunc(tool, unicode.IsControl) >= 0 ||
					m.Discovery != "auto" && !slices.Contains(m.AllowTools, tool) {
					return errors.New("tool_modes requires an exact tool name permitted by the mount")
				}
				if mode != "allow" && mode != "ask" && mode != "deny" {
					return errors.New("tool_modes values must be allow, ask or deny")
				}
			}
		default:
			return errors.New("unknown mount type")
		}
	}
	return nil
}

// ValidatePrograms is for operator diagnostics. A missing provider at runtime
// must not prevent unrelated mounts from starting.
func ValidatePrograms(mounts []model.Mount) error {
	for _, m := range mounts {
		if m.Type != "mcp" {
			continue
		}
		info, err := os.Stat(m.Command[0])
		if err != nil || !info.Mode().IsRegular() ||
			(runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(m.Command[0]), ".exe")) ||
			(runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0) {
			return fmt.Errorf("mount %s: MCP program unavailable", m.Name)
		}
	}
	return nil
}
