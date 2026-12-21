package service

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSystemdUserSession(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	uid := strconv.Itoa(os.Getuid())
	missing := filepath.Join(dir, "absent")
	for _, path := range []string{missing, dir} {
		err := checkUserSession(t.Context(), path)
		for _, hint := range []string{path, "is missing", "loginctl user-status " + uid, "enable-linger " + uid, "user@" + uid + ".service", "minsh run"} {
			if err == nil || !strings.Contains(err.Error(), hint) {
				t.Fatalf("missing hint %q in %v", hint, err)
			}
		}
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created runtime directory")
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
	if err := checkUserSession(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "systemctl --user show failed") {
		t.Fatal("a socket alone must not pass the session check", err)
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

func TestInstallRequiresReachableUserManager(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "private-address")
	t.Setenv("PATH", dir)
	cfg := Config{Executable: filepath.Join(dir, "minsh"), ConfigPath: filepath.Join(dir, "config.toml"), StateDir: filepath.Join(dir, "state")}
	unit := filepath.Join(dir, "systemd", "user", UnitName)
	if err := Install(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "systemctl unavailable") {
		t.Fatal(err)
	}
	fake := `#!/bin/sh
echo "$*" >> "$XDG_RUNTIME_DIR/calls"
case "$*" in
  "--user show --property=Version --value")
    echo "$DBUS_SESSION_BUS_ADDRESS" >&2
    echo "$VERSION"
    ;;
  "--user daemon-reload"|"--user enable minsh.service") exit 0 ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VERSION", "")
	if err := Install(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "systemd user session unavailable") || strings.Contains(err.Error(), "private-address") {
		t.Fatal(err)
	}
	for _, path := range []string{unit, cfg.StateDir} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected path %s: %v", path, err)
		}
	}
	old := "# " + managedTag + "\nold\n"
	if err := writeManaged(unit, old); err != nil {
		t.Fatal(err)
	}
	if err := Install(t.Context(), cfg); err == nil {
		t.Fatal("reinstall without a manager")
	}
	if data, err := os.ReadFile(unit); err != nil || string(data) != old {
		t.Fatal("replaced existing unit", err)
	}
	t.Setenv("VERSION", "257")
	if err := Install(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	want := strings.Repeat("--user show --property=Version --value\n", 3) + "--user daemon-reload\n--user enable minsh.service\n"
	if calls, err := os.ReadFile(filepath.Join(dir, "calls")); err != nil || string(calls) != want {
		t.Fatalf("unexpected systemctl calls %q: %v", calls, err)
	}
}

func TestUserSessionProbeRespectsDeadline(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("XDG_RUNTIME_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte("#!/bin/sh\nexec /bin/sleep 15\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := CheckUserSession(ctx); err == nil || !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatal(err)
	}
}
