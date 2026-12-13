package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadPolicyDefaultsToDenyAndResolvesWorkspace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.toml")
	if err := os.WriteFile(path, []byte(`workspace = "data"
temporary_access = false

[policy]

[policy.tools]
"fs.read" = "allow"
"fs.write" = "ask"

[limits]
max_file_bytes = 1024`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workspace != filepath.Join(dir, "data") || cfg.FilesystemLimits.MaxFileBytes != 1024 || cfg.TemporaryAccess {
		t.Fatalf("configuration = %+v", cfg)
	}
	for name, want := range map[string]Decision{"fs.read": Allow, "fs.write": Ask, "proc.run": Deny, "unknown": Deny} {
		if got := cfg.Policy.DecisionFor(name); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
	resolved := cfg.Resolved()
	cfg.Policy.Tools["fs.read"] = Deny
	if resolved.Policy.DecisionFor("fs.read") != Allow {
		t.Fatal("resolved policy shares mutable configuration state")
	}
}

func TestLoadRejectsInvalidConfiguration(t *testing.T) {
	for name, body := range map[string]string{
		"missing_workspace": `[policy]
default = "allow"`,
		"null":          `null`,
		"unknown_field": `[polciy]`,
		"unknown_tool": `[policy]

[policy.tools]
"fs.reed" = "allow"`,
		"invalid_decision": `[policy]

[policy.tools]
"proc.run" = "yes"`,
		"invalid_default": `[policy]
default = "yes"`,
		"invalid_limits": `[limits]
max_file_bytes = 0`,
		"null_temporary_access": `temporary_access = null`,
		"duplicate_rule": `[policy.tools]
"fs.read" = "allow"
"fs.read" = "deny"`,
		"duplicate_field_case": `[policy]
default = "deny"
Default = "allow"`,
		"trailing_object": `{} {}`,
		"oversize":        `{}` + strings.Repeat(" ", 64*1024),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "policy.toml")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if err == nil {
				t.Fatal("invalid configuration was accepted")
			}
			if cfg.Policy.DecisionFor("proc.run") != Deny {
				t.Fatal("failed configuration returned an unrestricted policy")
			}
		})
	}
}
