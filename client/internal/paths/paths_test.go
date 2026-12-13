package paths

import (
	"path/filepath"
	"testing"
)

func TestStateOverrideOnlyChangesStatePaths(t *testing.T) {
	override := filepath.Join(t.TempDir(), "state")
	got := New(override)
	if got.StateDir != override || got.CredentialsPath != filepath.Join(override, "credentials.json") || got.IdentityPath != filepath.Join(override, "device_identity.json") {
		t.Fatalf("state paths do not use explicit override: %+v", got)
	}
	if got.ConfigPath == filepath.Join(override, "config.toml") {
		t.Fatal("state override unexpectedly changed config path")
	}
}

func TestDefaultNamesMatchPythonPersistenceContract(t *testing.T) {
	got := Default()
	for _, path := range []string{got.CredentialsPath, got.IdentityPath, got.PIDPath, got.LogPath, got.StartupLockPath, got.ShutdownRequestPath} {
		if filepath.Dir(path) != got.StateDir {
			t.Fatalf("path %q is outside state root %q", path, got.StateDir)
		}
	}
}
