package service

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLaunchAgentRestartWaitsForReplacement(t *testing.T) {
	old := State{Installed: true, Loaded: true, Running: true, PID: 41}
	down := State{Installed: true}
	next := State{Installed: true, Loaded: true, Running: true, PID: 42}
	states := []State{old, old, down, down, old, next}
	var calls []string
	err := restartLaunchAgent(t.Context(), func(context.Context) (State, error) {
		calls = append(calls, "print")
		s := states[0]
		states = states[1:]
		return s, nil
	}, func(context.Context) error {
		calls = append(calls, "bootout")
		return nil
	}, func(context.Context) error {
		calls = append(calls, "bootstrap")
		return nil
	})
	if err != nil || strings.Join(calls, " ") != "print bootout print print bootstrap print print print" {
		t.Fatal(calls, err)
	}
}

func TestLaunchAgentRestartFailures(t *testing.T) {
	failed := errors.New("exit status 1")
	if s, err := launchAgentState("Bad request.\nCould not find service \"org.minsh.client\" in domain for user gui: 501", failed); err != nil || s.Loaded || !s.Installed {
		t.Fatal(s, err)
	}
	if _, err := launchAgentState("operation not permitted", failed); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	for _, loaded := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Millisecond)
		var booted, started bool
		err := restartLaunchAgent(ctx, func(context.Context) (State, error) {
			return State{Installed: true, Loaded: loaded}, nil
		}, func(context.Context) error { booted = true; return nil }, func(context.Context) error { started = true; return nil })
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || booted != loaded || started == loaded {
			t.Fatal(loaded, booted, started, err)
		}
	}
}

func TestSystemdUnitQuotesEveryArgumentAndUsesUserTarget(t *testing.T) {
	cfg := Config{Executable: "/home/user/bin/mcp client", ConfigPath: `/home/user/a"b/config.toml`, StateDir: "/home/user/state/$tmp%name"}
	unit, err := SystemdUnit(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ExecStart=\"/home/user/bin/mcp client\"",
		`/home/user/a\"b/config.toml`,
		"$$tmp%%name",
		"Restart=on-failure",
		"RestartPreventExitStatus=77",
		"WantedBy=default.target",
		managedTag,
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("systemd unit does not contain %q:\n%s", want, unit)
		}
	}
}

func TestLaunchdPlistEscapesArgumentsAndSetsLoginBehavior(t *testing.T) {
	cfg := Config{Executable: "/Users/test/mcp&client", ConfigPath: `/Users/test/a"b/config.toml`, StateDir: "/Users/test/state"}
	plist, err := LaunchdPlist(cfg)
	if err != nil {
		t.Fatal(err)
	}
	decoder := xml.NewDecoder(strings.NewReader(plist))
	for {
		if _, err := decoder.Token(); err != nil {
			if err == io.EOF {
				break
			}
			t.Fatalf("invalid plist XML: %v", err)
		}
	}
	for _, want := range []string{"&amp;", "&quot;", "<key>RunAtLoad</key><true/>", "<key>KeepAlive</key><true/>", managedTag} {
		if !strings.Contains(plist, want) {
			t.Errorf("LaunchAgent plist does not contain %q:\n%s", want, plist)
		}
	}
}

func TestWriteManagedRefusesUnownedFileAndReplacesOwnedFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "client.service")
	if err := os.WriteFile(path, []byte("user-owned unit"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeManaged(path, "new definition"); err == nil {
		t.Fatal("unmanaged unit was replaced")
	}
	if managed, err := isManaged(path); err == nil || managed {
		t.Fatalf("unmanaged unit preflight = %t, %v; want refusal", managed, err)
	}
	first := "# " + managedTag + "\nold\n"
	if err := os.WriteFile(path, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	if managed, err := isManaged(path); err != nil || !managed {
		t.Fatalf("managed unit preflight = %t, %v; want managed", managed, err)
	}
	second := "# " + managedTag + "\nnew\n"
	if err := writeManaged(path, second); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != second {
		t.Fatalf("definition = %q, want %q", got, second)
	}
}

func TestManagedDefinitionOperationsRejectSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("# "+managedTag+"\nowned\n"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := writeManaged(link, "replacement"); err == nil {
		t.Fatal("managed symlink was replaced")
	}
	if err := removeManaged(link); err == nil {
		t.Fatal("managed symlink was removed")
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("symlink was modified: %v", err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "# "+managedTag+"\nowned\n" {
		t.Fatalf("symlink target changed: %q, %v", data, err)
	}
}

func TestWriteManagedPreservesSharedDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission check")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(dir, "another.service")
	if err := os.WriteFile(sibling, []byte("another service"), 0644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "client.service")
	for _, contents := range []string{"# " + managedTag + "\nfirst\n", "# " + managedTag + "\nsecond\n"} {
		if err := writeManaged(path, contents); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(dir)
		if err != nil || info.Mode().Perm() != 0755 {
			t.Fatalf("shared directory permissions changed: %v", err)
		}
		info, err = os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("service definition is not private: %v", err)
		}
		if data, err := os.ReadFile(sibling); err != nil || string(data) != "another service" {
			t.Fatal("another application's service changed")
		}
	}
	if err := os.WriteFile(path, []byte("unmanaged"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := writeManaged(path, "replacement"); err == nil {
		t.Fatal("unmanaged definition was replaced")
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0755 {
		t.Fatal("refused installation changed directory permissions")
	}
}

func TestWriteManagedRejectsSharedWritableDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission check")
	}
	for _, mode := range []os.FileMode{0775, 0777} {
		dir := t.TempDir()
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "client.service")
		if err := writeManaged(path, "# "+managedTag); err == nil {
			t.Fatalf("shared-writable service directory %o was accepted", mode)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("refused installation created a service definition")
		}
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != mode {
			t.Fatal("refused installation changed directory permissions")
		}
	}
}

func TestLaunchctlPrint(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		running      bool
		pid          int
	}{
		{"running with active coalitions", `gui/501/org.minsh.client = {
	state = running
	program = /path/to/minsh
	pid = 90327
	last exit code = (never exited)
	resource coalition = {
		state = active
	}
	jetsam coalition = {
		state = active
	}
}`, true, 90327},
		{"stopped with nested process", `gui/501/org.minsh.client = {
    state = waiting
    child = {
        state = running
        pid = 123
    }
}`, false, 0},
		{"nested PID after job PID", "\tpid = 42\n\tstate = running\n\t\tpid = 99\n", true, 42},
		{"no job state", "\tactive count = 0\n\t\tstate = running\n", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := State{Installed: true, Loaded: true, Detail: "loaded", Running: tc.running, PID: tc.pid}
			if got := parseLaunchctlPrint(tc.output); got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}
