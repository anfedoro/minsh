package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"minsh/client/stdio/internal/config"
	"minsh/client/stdio/internal/filesystem"
)

const capabilitiesURI = "minsh://capabilities"

func buildCapabilities(cfg config.MinshConfig, fs *filesystem.Service, temporary ...*filesystem.Service) ([]byte, error) {
	backend, source := backendKind(cfg.Backend)
	tools := []string{}
	decisions := map[string]config.Decision{}
	readEnabled := false
	for _, name := range toolOrder {
		decisions[name] = cfg.Policy.DecisionFor(name)
		if decisions[name] != config.Deny {
			tools = append(tools, name)
			readEnabled = readEnabled || toolAnnotations[name].ReadOnly
		}
	}
	writeEnabled := decisions["fs.write"] != config.Deny || decisions["fs.apply_edit"] != config.Deny
	temporaryRoot := ""
	if len(temporary) > 0 && temporary[0] != nil {
		temporaryRoot = filepath.ToSlash(temporary[0].Root())
	}
	projectRoot, selection := "", "per_call"
	if fs != nil {
		projectRoot, selection = filepath.ToSlash(fs.Root()), "fixed"
	}
	snapshot := map[string]any{
		"schema_version": "1",
		"product": map[string]any{
			"name": "minsh", "role": "machine_intelligence_shell",
			"version": "0.1.0", "contract": "machine-shell-v0",
		},
		"protocol": map[string]any{"transport": "mcp-stdio", "stdout": "json-rpc-only"},
		"platform": map[string]any{"os": runtime.GOOS, "arch": runtime.GOARCH},
		"backend":  map[string]any{"kind": backend, "source": source},
		"workspace": map[string]any{
			"mode": "confined", "root": projectRoot, "selection": selection, "access_root": filepath.ToSlash(cfg.Workspace),
			"path_input": "workspace_relative_or_temporary_absolute", "read": readEnabled, "write": writeEnabled,
			"atomic_write": writeEnabled, "hash_guarded_mutation": writeEnabled,
			"read_symlink_policy":                         "resolved_target_must_stay_inside_workspace",
			"mutation_symlink_policy":                     "symlink_or_reparse_boundary_forbidden",
			"recursive_search_follows_directory_symlinks": false,
			"read_open": "os.Root", "regular_files_only": true,
		},
		"temporary_directory": map[string]any{
			"enabled": temporaryRoot != "", "root": temporaryRoot, "scope": "entire_directory",
			"path_input": "absolute", "read": temporaryRoot != "" && readEnabled, "write": temporaryRoot != "" && writeEnabled,
			"filesystem_access": "os.Root", "cross_root_symlinks": false,
		},
		"process": map[string]any{
			"enabled":     decisions["proc.run"] != config.Deny,
			"direct_argv": true, "shell_execution": false, "stdin": true,
			"cwd": true, "env_overrides": true, "persistent_environment": false,
			"interactive_tty": false, "persistent_sessions": false,
			"process_tree_cleanup": true,
		},
		"search": map[string]any{"regex_dialect": "RE2 / Go regexp"},
		"isolation": map[string]any{
			"process": map[string]any{"child_identity": "same_os_user", "process_tree_cleanup": true, "sandbox": false},
			"network": map[string]any{"minsh_enforced": false, "mode": "unknown"},
		},
		"limits": map[string]any{
			"default_timeout_s":  cfg.DefaultTimeout,
			"max_stdout_bytes":   cfg.MaxProcessOutputBytes,
			"max_stderr_bytes":   cfg.MaxProcessOutputBytes,
			"max_read_bytes":     cfg.MaxReadBytes,
			"max_list_entries":   cfg.MaxListEntries,
			"max_search_results": cfg.MaxSearchResults,
			"filesystem":         cfg.FilesystemLimits,
		},
		"telemetry": map[string]any{"model_visible_default": false, "internal_sink": cfg.TelemetryLog != "off"},
		"policy":    map[string]any{"tools": decisions, "approval": "per_call_client_form_elicitation"},
		"features": map[string]any{
			"tools":     tools,
			"resources": []string{capabilitiesURI},
		},
	}
	return json.Marshal(snapshot)
}

func backendKind(configured string) (string, string) {
	switch strings.ToLower(strings.TrimSpace(configured)) {
	case "native", "container", "vm":
		return strings.ToLower(strings.TrimSpace(configured)), "configured"
	case "auto", "":
		if detectContainer() {
			return "container", "detected"
		}
		return "unknown", "unknown"
	default:
		return "unknown", "unknown"
	}
}

func detectContainer() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	b, err := os.ReadFile("/proc/1/cgroup")
	if err != nil {
		return false
	}
	s := string(b)
	return strings.Contains(s, "docker") || strings.Contains(s, "containerd") || strings.Contains(s, "kubepods")
}
