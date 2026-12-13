// Package config holds startup configuration for the local MINSH MCP server.
package config

import (
	"maps"
	"os"
	"path/filepath"
	"strings"

	"minsh/client/stdio/internal/filesystem"
)

// Portable defaults mirrored from the Python implementation.
const (
	DefaultTimeoutSeconds   = 30.0
	DefaultMaxReadBytes     = 1024 * 1024
	DefaultMaxListEntries   = 1000
	DefaultMaxSearchResults = 1000
	DefaultMaxProcessOutput = 1024 * 1024
)

// MinshConfig holds server configuration without exposing transport-specific details.
type MinshConfig struct {
	Workspace             string
	DefaultTimeout        float64
	MaxReadBytes          int64
	MaxListEntries        int
	MaxSearchResults      int
	MaxProcessOutputBytes int64
	Backend               string
	TelemetryLog          string
	Policy                Policy
	FilesystemLimits      filesystem.ReadLimits
	TemporaryAccess       bool
}

// NewMinshConfig creates a config with portable defaults.
func NewMinshConfig(workspace string) MinshConfig {
	return MinshConfig{
		Workspace:             workspace,
		DefaultTimeout:        DefaultTimeoutSeconds,
		MaxReadBytes:          DefaultMaxReadBytes,
		MaxListEntries:        DefaultMaxListEntries,
		MaxSearchResults:      DefaultMaxSearchResults,
		MaxProcessOutputBytes: DefaultMaxProcessOutput,
		Backend:               backendFromEnvironment(),
		TelemetryLog:          os.Getenv("MINSH_TELEMETRY_LOG"),
		Policy:                Policy{Default: Allow},
		FilesystemLimits:      filesystem.DefaultReadLimits(),
		TemporaryAccess:       true,
	}
}

// Resolved returns a configuration whose workspace is an absolute cleaned
// path with existing symlink components resolved.
func (c MinshConfig) Resolved() MinshConfig {
	c.Workspace = resolveWorkspace(c.Workspace)
	c.Policy.Tools = maps.Clone(c.Policy.Tools)
	if strings.TrimSpace(c.Backend) == "" {
		c.Backend = "auto"
	}
	if strings.TrimSpace(c.TelemetryLog) == "" {
		c.TelemetryLog = "off"
	}
	return c
}

func backendFromEnvironment() string {
	if value := strings.TrimSpace(os.Getenv("MINSH_BACKEND")); value != "" {
		return value
	}
	return "auto"
}

// resolveWorkspace expands a leading "~" and resolves the workspace path.
func resolveWorkspace(raw string) string {
	expanded := expandUser(raw)
	absolute, err := filepath.Abs(expanded)
	if err != nil {
		return filepath.Clean(expanded)
	}
	if _, err := os.Stat(absolute); err == nil {
		if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
			return resolved
		}
	}
	return absolute
}

// expandUser replaces a leading "~" with the home directory, mirroring
// pathlib.Path.expanduser for the common "~" form.
func expandUser(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	if path == "~" {
		return home
	}
	return filepath.Join(home, path[2:])
}
