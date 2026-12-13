package config

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"minsh/client/stdio/internal/filesystem"
)

// Decision controls one tool invocation. Ask requires approval for every call.
type Decision string

const (
	Allow Decision = "allow"
	Deny  Decision = "deny"
	Ask   Decision = "ask"
)

// toolNames is the complete set of operations understood by policy files.
var toolNames = [...]string{"fs.read", "fs.list", "search.text", "fs.write", "fs.apply_edit", "proc.run", "image.read", "pdf.info", "pdf.read_pages"}

// Policy is resolved once at startup and cannot be changed through MCP.
type Policy struct {
	Default Decision            `toml:"default"`
	Tools   map[string]Decision `toml:"tools"`
}

// DecisionFor returns deny for unknown operations and unspecified defaults.
func (p Policy) DecisionFor(name string) Decision {
	known := false
	for _, tool := range toolNames {
		known = known || tool == name
	}
	if !known {
		return Deny
	}
	if decision, ok := p.Tools[name]; ok {
		return decision
	}
	if p.Default == "" {
		return Deny
	}
	return p.Default
}

// Validate rejects misspelled operations and unsupported policy decisions.
func (p Policy) Validate() error {
	valid := func(d Decision) bool { return d == Allow || d == Deny || d == Ask }
	if p.Default != "" && !valid(p.Default) {
		return fmt.Errorf("invalid default policy decision %q", p.Default)
	}
	for name, decision := range p.Tools {
		known := false
		for _, tool := range toolNames {
			known = known || tool == name
		}
		if !known || !valid(decision) {
			return fmt.Errorf("invalid policy rule %q: %q", name, decision)
		}
	}
	return nil
}

// FileConfig is the operator-owned startup configuration.
type FileConfig struct {
	Workspace       string                `toml:"workspace"`
	Policy          Policy                `toml:"policy"`
	Limits          filesystem.ReadLimits `toml:"limits"`
	TemporaryAccess *bool                 `toml:"temporary_access"`
}

// Load reads a strict TOML configuration and denies omitted operations by default.
func Load(path string) (MinshConfig, error) {
	cfg := NewMinshConfig("")
	cfg.Policy = Policy{}
	file, err := os.Open(path)
	if err != nil {
		return cfg, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 64*1024+1))
	if err != nil || len(data) > 64*1024 {
		return cfg, fmt.Errorf("configuration exceeds the 64 KiB read limit or cannot be read")
	}
	temporaryAccess := true
	settings := FileConfig{Limits: filesystem.DefaultReadLimits(), TemporaryAccess: &temporaryAccess}
	meta, err := toml.NewDecoder(bytes.NewReader(data)).Decode(&settings)
	if err != nil {
		return cfg, fmt.Errorf("invalid TOML configuration: %w", err)
	}
	if keys := meta.Undecoded(); len(keys) > 0 {
		return cfg, fmt.Errorf("unknown configuration key: %s", keys[0])
	}
	if len(meta.Keys()) == 0 {
		return cfg, fmt.Errorf("empty TOML configuration")
	}
	for _, key := range meta.Keys() {
		for _, part := range key {
			if strings.ToLower(part) != part {
				return cfg, fmt.Errorf("configuration keys must be lowercase: %s", key)
			}
		}
	}
	if err := settings.Policy.Validate(); err != nil {
		return cfg, err
	}
	if err := settings.Limits.Validate(); err != nil {
		return cfg, err
	}
	if settings.TemporaryAccess == nil {
		return cfg, fmt.Errorf("temporary_access must be a boolean")
	}
	if strings.TrimSpace(settings.Workspace) == "" {
		return cfg, fmt.Errorf("configuration requires a workspace access root")
	}
	cfg.Workspace = settings.Workspace
	if !filepath.IsAbs(cfg.Workspace) && cfg.Workspace != "~" && !strings.HasPrefix(cfg.Workspace, "~/") {
		cfg.Workspace = filepath.Join(filepath.Dir(path), cfg.Workspace)
	}
	cfg.Policy = settings.Policy
	cfg.FilesystemLimits = settings.Limits
	cfg.TemporaryAccess = *settings.TemporaryAccess
	return cfg, nil
}
