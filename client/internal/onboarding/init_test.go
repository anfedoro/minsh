package onboarding

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"minsh/client/internal/config"
	"minsh/client/internal/model"
)

func TestInitializeWritesPrivateConfigAndStateDirectory(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config", "config.toml")
	stateDir := filepath.Join(root, "state")
	options := InitOptions{NonInteractive: true, Endpoint: "https://mux.example.test", DeviceName: "test-host", DeviceDescription: "test workstation"}
	var output bytes.Buffer
	if err := Initialize(configPath, stateDir, options, nil, &output); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Mux.Endpoint != options.Endpoint || loaded.Device.Name != options.DeviceName || loaded.Device.Description != options.DeviceDescription {
		t.Fatalf("loaded config = %+v", loaded)
	}
	configInfo, err := os.Stat(configPath)
	if err != nil {
		t.Fatal(err)
	}
	stateInfo, err := os.Stat(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && (configInfo.Mode().Perm() != 0600 || stateInfo.Mode().Perm() != 0700) {
		t.Fatalf("config mode = %o, state mode = %o", configInfo.Mode().Perm(), stateInfo.Mode().Perm())
	}
}

func TestInitializeDoesNotOverwriteWithoutConsent(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config.toml")
	original := []byte("preserve this config\n")
	if err := os.WriteFile(configPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	options := InitOptions{NonInteractive: true, Endpoint: "https://mux.example.test", DeviceName: "test-host"}
	if err := Initialize(configPath, filepath.Join(root, "state"), options, nil, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("Initialize() error = %v, want explicit overwrite guidance", err)
	}
	got, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatalf("existing config changed to %q", got)
	}
}

func TestInitializeRequiresInteractiveOverwriteConfirmation(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config.toml")
	original := []byte("existing contents\n")
	if err := os.WriteFile(configPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	options := InitOptions{Endpoint: "https://mux.example.test", DeviceName: "test-host"}
	if err := Initialize(configPath, filepath.Join(root, "state"), options, strings.NewReader("n\n"), &bytes.Buffer{}); err == nil {
		t.Fatal("declined overwrite unexpectedly succeeded")
	}
	got, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatalf("existing config changed to %q", got)
	}
}

func TestInterruptedWizardDoesNotAcceptRemainingDefaults(t *testing.T) {
	for _, input := range []string{"", "\nwork-laptop\n\n", "\nwork-laptop\n\nn\n\n"} {
		root := t.TempDir()
		path := filepath.Join(root, "config.toml")
		err := Initialize(path, filepath.Join(root, "state"), InitOptions{}, strings.NewReader(input), nil)
		if err == nil {
			t.Fatal("incomplete wizard input unexpectedly succeeded")
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("interrupted wizard wrote a configuration: %v", err)
		}
	}
}

func TestInitializeInteractivePromptsAndAddsStdioService(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config.toml")
	stateDir := filepath.Join(root, "state")
	input := "\nwork-laptop\n\nn\n\ny\necho\n/usr/bin/echo ready\nlookup, describe\ny\n"
	var output bytes.Buffer
	if err := Initialize(configPath, stateDir, InitOptions{}, strings.NewReader(input), &output); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Mux.Endpoint != defaultEndpoint || loaded.Device.Name != "work-laptop" || loaded.Supervisor.Enabled {
		t.Fatalf("interactive config = %+v", loaded)
	}
	if len(loaded.Mounts) != 1 || loaded.Mounts[0].Name != "echo" || strings.Join(loaded.Mounts[0].AllowTools, ",") != "lookup,describe" || strings.Join(loaded.Mounts[0].Command, " ") != "/usr/bin/echo ready" {
		t.Fatalf("interactive service config = %+v", loaded.Services)
	}
}

func TestInitializeReplacesOnlyAfterInteractiveConsent(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config.toml")
	if err := os.WriteFile(configPath, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	input := "y\nhttps://mux.example.test\nnew-host\nnew device\nn\n\nn\ny\n"
	if err := Initialize(configPath, filepath.Join(root, "state"), InitOptions{}, strings.NewReader(input), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Mux.Endpoint != "https://mux.example.test" || loaded.Device.Name != "new-host" {
		t.Fatalf("overwritten config = %+v", loaded)
	}
}

func TestReviewBeforeSaving(t *testing.T) {
	for _, answer := range []string{"n\n", "\n", ""} {
		root := t.TempDir()
		cfg, state := filepath.Join(root, "profile", "config.toml"), filepath.Join(root, "state")
		share := filepath.Join(root, "files")
		if err := os.Mkdir(share, 0700); err != nil {
			t.Fatal(err)
		}
		opts := InitOptions{Share: share, Endpoint: "https://example.test", DeviceName: "sample", DeviceDescription: "test", SupervisorSet: true,
			AddService: true, ServiceID: "mail", ServiceCommand: []string{filepath.Join(root, "mail-reader"), "private-argument"}, AllowTools: []string{"list_mail"}}
		var output bytes.Buffer
		if err := Initialize(cfg, state, opts, strings.NewReader(answer), &output); err == nil {
			t.Fatal("expected cancelled setup")
		}
		for _, name := range []string{cfg, state} {
			if _, err := os.Stat(name); !os.IsNotExist(err) {
				t.Fatal("unexpected write", name)
			}
		}
		for _, want := range []string{"example.test", "workspace", "files", "list, read, search", "**/.env", "mail", "list_mail", "enabled: false", "Save this configuration?"} {
			if !strings.Contains(output.String(), want) || strings.Contains(output.String(), "private-argument") {
				t.Fatal("unexpected access summary", output.String())
			}
		}
	}
}

func TestSplitCommandHonorsQuotesWithoutShellExpansion(t *testing.T) {
	got, err := splitCommand(`uvx --from "mcp server" package --path 'a b' $HOME`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"uvx", "--from", "mcp server", "package", "--path", "a b", "$HOME"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("splitCommand() = %#v, want %#v", got, want)
	}
}

func TestShareIncludesReadOnlyServiceAndRejectsClientFiles(t *testing.T) {
	root := t.TempDir()
	share := filepath.Join(root, "share")
	if err := os.Mkdir(share, 0700); err != nil {
		t.Fatal(err)
	}
	init := func(dir string) error {
		return Initialize(filepath.Join(root, "config", "config.toml"), dir, InitOptions{
			NonInteractive: true, Share: share, Endpoint: "https://minsh.example.org", DeviceName: "test",
		}, nil, nil)
	}
	if init(filepath.Join(share, "state")) == nil {
		t.Fatal("shared client credentials")
	}
	if runtime.GOOS != "windows" {
		alias := filepath.Join(root, "alias")
		if err := os.Symlink(share, alias); err != nil {
			t.Fatal(err)
		}
		if init(filepath.Join(alias, "new", "state")) == nil {
			t.Fatal("shared credentials through a symlink")
		}
	}
	if err := init(filepath.Join(root, "state")); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(root, "config", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Services) != 0 || len(cfg.Mounts) != 1 || cfg.Mounts[0].Path != share || cfg.Mounts[0].Type != "filesystem" {
		t.Fatal("missing embedded service")
	}
}

func TestClientPlatformWindowsPrivateSubtree(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(home, "AppData", "Local", "minsh")
	cfg := filepath.Join(state, "config.toml")
	m := model.Mount{Name: "home", Type: "filesystem", Path: home, Exclude: homeExclusions("windows")}
	if err := config.ValidateMounts([]model.Mount{m}, cfg, state); err != nil {
		t.Fatal(err)
	}
	if !m.Excluded("appdata/Local/minsh/config.toml") || !m.ChildExclusions(".")("APPDATA") || !m.Excluded("NTUSER.DAT") || m.Excluded("Documents/example.txt") {
		t.Fatal("unexpected Windows profile exclusions", m.Exclude)
	}
	m.Exclude = []string{"AppData/Local/minsh"}
	if config.ValidateMounts([]model.Mount{m}, cfg, state) == nil {
		t.Fatal("narrow exclusion accepted instead of the full private subtree")
	}
}

func TestClientPlatformHomeShareRequiresPrivateSubtrees(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg := filepath.Join(home, ".config", "minsh", "config.toml")
	state := filepath.Join(home, ".local", "state", "minsh")
	if runtime.GOOS == "windows" {
		state = filepath.Join(home, "AppData", "Local", "minsh")
		cfg = filepath.Join(state, "config.toml")
	}
	err = Initialize(cfg, state, InitOptions{NonInteractive: true, Share: home, DeviceName: "dev"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := config.LoadPrivate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{".local/state/minsh/credentials.json", ".config/minsh/config.toml", ".ssh", "Library/Application Support/minsh", "projects/demo/.env"} {
		if !profile.Mounts[0].Excluded(path) {
			t.Errorf("missing exclusion for %q", path)
		}
	}
	for _, patterns := range [][]string{nil, {".config"}, {".local"}, {".config/minsh/config.toml", ".local/state/minsh/credentials.json"}} {
		profile.Mounts[0].Exclude = patterns
		if config.ValidateMounts(profile.Mounts, cfg, state) == nil {
			t.Errorf("accepted incomplete exclusions: %v", patterns)
		}
	}
}
