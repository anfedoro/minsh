package service

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSystemdUserSession(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := userCommand(t.Context(), dir, "show"); err == nil {
		t.Fatal("missing user bus")
	}
	path := filepath.Join(dir, "bus")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	cmd, err := userCommand(t.Context(), dir, "show")
	if err != nil || !slices.Contains(cmd.Env, "XDG_RUNTIME_DIR="+dir) || os.Getenv("XDG_RUNTIME_DIR") != "" {
		t.Fatal("expected command-local runtime", err)
	}
	if userBus(dir, os.Getuid()+1) == nil {
		t.Fatal("accepted wrong owner")
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if userBus(dir, os.Getuid()) == nil {
		t.Fatal("accepted non-private runtime")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".real", path); err != nil {
		t.Fatal(err)
	}
	if userBus(dir, os.Getuid()) == nil {
		t.Fatal("accepted symlink")
	}
	for _, key := range []string{"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "custom")
			cmd, err := userCommand(t.Context(), dir, "show")
			if err != nil || cmd.Env != nil {
				t.Fatal("overrode explicit session", err)
			}
		})
	}
}
