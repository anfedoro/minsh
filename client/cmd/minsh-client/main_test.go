package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"minsh/client/internal/cli"
	"minsh/client/internal/runtime"
)

func TestLifecycleCommandsDoNotLoadConfig(t *testing.T) {
	stateDir := t.TempDir()
	configPath := filepath.Join(stateDir, "malformed.toml")
	if err := os.WriteFile(configPath, []byte("not = [valid"), 0o600); err != nil {
		t.Fatal(err)
	}

	commands := []string{
		"init --non-interactive", "status", "doctor", "config validate", "config show", "stop",
		"service install", "service uninstall", "service start", "service stop", "service restart", "service status",
	}
	for _, input := range commands {
		t.Run(input, func(t *testing.T) {
			args := append([]string{"--config", configPath, "--state-dir", stateDir}, strings.Fields(input)...)
			cmd, err := cli.Parse(args)
			if err != nil {
				t.Fatal(err)
			}
			client, err := newClientForCommand(cmd, runtime.Options{ConfigPath: configPath, StateDir: stateDir})
			if err != nil {
				t.Fatalf("newClientForCommand() = %v", err)
			}
			if client.Paths.ConfigPath != configPath {
				t.Fatalf("config path = %q, want %q", client.Paths.ConfigPath, configPath)
			}
		})
	}
}
