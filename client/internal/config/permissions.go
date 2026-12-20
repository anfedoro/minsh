package config

import (
	"bytes"
	"errors"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
	"minsh/client/internal/fssecure"
	"minsh/client/internal/model"
)

// Mutation bits record intent only. No shell command can use them.
const FileBits = "lrsipcwd"

var actions = []string{"list", "read", "search", "image", "pdf", "create", "write", "delete"}
var invalidMode = errors.New("invalid permission or resource path")

func Mode(permissions []string) string {
	var mode string
	for i, name := range actions {
		if slices.Contains(permissions, name) {
			mode += string(FileBits[i])
		}
	}
	return mode
}

func ValidRule(name, mode string) bool {
	if len(name) > 1024 || len(mode) > len(FileBits) || name == "" || strings.HasPrefix(name, "/") || name == ".." || strings.HasPrefix(name, "../") || path.Clean(name) != name || name == "." || strings.ContainsAny(name, "\\:") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return false
	}
	for i, bit := range mode {
		if !strings.ContainsRune(FileBits, bit) || strings.ContainsRune(mode[:i], bit) {
			return false
		}
	}
	return true
}

func inherited(m model.Mount, rel string) string {
	for p := rel; p != "."; p = path.Dir(p) {
		if bits, ok := m.Rules[p]; ok {
			return bits
		}
	}
	return Mode(m.Permissions)
}

func changeMode(m *model.Mount, delta, rel string) error {
	if len(delta) < 2 || (delta[0] != '+' && delta[0] != '-') {
		return invalidMode
	}
	add := delta[0] == '+'
	if m.Type == "mcp" {
		escaped, ok := strings.CutPrefix(rel, "bin/")
		name, err := url.PathUnescape(escaped)
		if !ok || delta[1:] != "x" || err != nil || name == "" || name == "." || name == ".." || url.PathEscape(name) != escaped {
			return invalidMode
		}
		if m.Discovery == "auto" {
			if add {
				if m.ToolModes[name] == "deny" {
					delete(m.ToolModes, name)
				}
			} else {
				if m.ToolModes == nil {
					m.ToolModes = map[string]string{}
				}
				m.ToolModes[name] = "deny"
			}
			return nil
		}
		if add && !slices.Contains(m.AllowTools, name) {
			m.AllowTools = append(m.AllowTools, name)
		}
		if !add {
			m.AllowTools = slices.DeleteFunc(m.AllowTools, func(t string) bool { return t == name })
			delete(m.ToolModes, name)
		}
		return nil
	}
	if !ValidRule(m.Name, delta[1:]) || rel != "" && (!ValidRule(rel, "") || m.Excluded(rel)) {
		return invalidMode
	}
	current := Mode(m.Permissions)
	if rel != "" {
		current = inherited(*m, rel)
	}
	var bits string
	var names []string
	for i, bit := range FileBits {
		allowed := strings.ContainsRune(current, bit)
		if strings.ContainsRune(delta[1:], bit) {
			if add && rel != "" && i < 5 && !slices.Contains(m.Permissions, actions[i]) {
				return errors.New("permission exceeds mount ceiling")
			}
			allowed = add
		}
		if allowed {
			bits += string(bit)
			names = append(names, actions[i])
		}
	}
	if rel == "" {
		m.Permissions = names
	} else {
		if m.Rules == nil {
			m.Rules = map[string]string{}
		}
		m.Rules[rel] = bits
	}
	return nil
}

// Chmod is local operator functionality. Never expose it as a shell operation.
func Chmod(file, state, delta, target string) error {
	name, rel, _ := strings.Cut(target, "/")
	if !ValidRule(target, "") {
		return invalidMode
	}
	lock, err := os.OpenFile(file+".chmod.lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("cannot lock configuration for chmod")
	}
	defer os.Remove(lock.Name())
	defer lock.Close()
	raw, err := PrivateSnapshot(file)
	if err != nil {
		return err
	}
	if _, err = Decode(file, raw); err != nil {
		return err
	}
	var values fileConfig
	if _, err = toml.Decode(string(raw), &values); err != nil {
		return invalidMode
	}
	for i := range values.Mounts {
		m := &values.Mounts[i]
		if m.Node() != name {
			continue
		}
		if err = changeMode(m, delta, rel); err != nil {
			return err
		}
		if err = ValidateMounts(values.Mounts, file, state); err != nil {
			return err
		}
		data, err := encode(values)
		if err != nil {
			return err
		}
		if _, err = Decode(file, data); err != nil {
			return err
		}
		current, err := PrivateSnapshot(file)
		if err != nil || !bytes.Equal(raw, current) {
			return errors.New("configuration changed during chmod")
		}
		return fssecure.WritePrivateFile(file, data)
	}
	return errors.New("unknown mount")
}
