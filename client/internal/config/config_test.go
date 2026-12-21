package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"minsh/client/internal/model"
)

func TestFilesystemCannotGrantExecution(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := model.Mount{Name: "docs", Type: "filesystem", Path: root, Permissions: []string{"list", "read"}}
	if err := ValidateMounts([]model.Mount{m}); err != nil {
		t.Fatal(err)
	}
	for _, permission := range []string{"exec", "execute"} {
		m.Permissions = []string{"read", permission}
		if err := ValidateMounts([]model.Mount{m}); err == nil {
			t.Errorf("accepted filesystem permission %q", permission)
		}
	}
	m.Permissions = []string{"read"}
	m.Command = []string{filepath.Join(root, "program")}
	if err := ValidateMounts([]model.Mount{m}); err == nil {
		t.Fatal("accepted a command on a filesystem mount")
	}
}

func TestLoadExampleAndResolvePolicyPath(t *testing.T) {
	configPath := filepath.Join("..", "..", "testdata", "config.example.toml")
	got, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if got.ProtocolVersion != 3 || got.MaxBundleMessages != 32 || got.MaxBundleBytes != 262144 {
		t.Fatalf("unexpected protocol or limits: %+v", got)
	}
	if got.Mux.Endpoint != "https://mux.example.test" {
		t.Errorf("endpoint = %q", got.Mux.Endpoint)
	}
	if got.Services[0].LocalID != "echo" || got.Services[0].Env["MODE"] != "test" {
		t.Errorf("service = %+v", got.Services[0])
	}
	if got.Services[1].LocalID != "alternate" {
		t.Errorf("local_id alias was not accepted: %+v", got.Services[1])
	}
	want, _ := filepath.Abs(filepath.Join(filepath.Dir(configPath), "policies", "supervisor.toml"))
	if got.Supervisor.PolicyFile != want {
		t.Errorf("policy_file = %q, want %q", got.Supervisor.PolicyFile, want)
	}
	wantResearch, _ := filepath.Abs(filepath.Join(filepath.Dir(configPath), "policies", "research.toml"))
	if got.Supervisor.PolicyProfiles["research"] != wantResearch {
		t.Errorf("research profile = %q, want %q", got.Supervisor.PolicyProfiles["research"], wantResearch)
	}
}

func TestNumericDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	data := "[server]\nendpoint=\"https://mux.example.test\"\n[device]\nname=\"host\"\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.MaxBundleMessages != 64 || got.MaxBundleBytes != 1_048_576 || got.MaxOutboundQueueDepth != 256 || got.MaxServiceQueueDepth != 64 || got.MaxConcurrentServiceOperations != 32 || got.ServiceStartupTimeoutSeconds != 10 {
		t.Fatalf("unexpected defaults: %+v", got)
	}
	wantPolicy, _ := filepath.Abs(filepath.Join(filepath.Dir(path), "supervisor-policy.toml"))
	if got.Supervisor.Enabled || got.Supervisor.PolicyFile != wantPolicy {
		t.Fatalf("unexpected supervisor defaults: %+v", got.Supervisor)
	}
}

func TestEndpointValidation(t *testing.T) {
	valid := []string{"http://127.0.0.1:0/", "https://mux.example.test", "https://[::1]:8443/"}
	for _, endpoint := range valid {
		if _, err := canonicalEndpoint(endpoint); err != nil {
			t.Errorf("%q rejected: %v", endpoint, err)
		}
	}
	invalid := []string{"", " http://mux.example.test", "http://mux.example.test ", "ftp://mux.example.test", "mux.example.test", "https://mux.example.test/path", "https://mux.example.test/?x=1", "https://mux.example.test/#x", "https://user:pass@mux.example.test", "https://mux.example.test:bad", "https://mux.example.test:65536", "https://:8443"}
	for _, endpoint := range invalid {
		if _, err := canonicalEndpoint(endpoint); err == nil {
			t.Errorf("%q was accepted", endpoint)
		}
	}
}

func TestServiceAndNumericValidation(t *testing.T) {
	base := "[server]\nendpoint = \"https://mux.example.test\"\n[device]\nname = \"host\"\n"
	for _, tc := range []struct{ name, extra string }{
		{"empty command", "[[services]]\nid=\"x\"\nname=\"x\"\ncommand=[]\n"},
		{"empty argument", "[[services]]\nid=\"x\"\nname=\"x\"\ncommand=[\"\"]\n"},
		{"zero bundle limit", "max_bundle_messages=0\n"},
		{"large bundle limit", "max_bundle_messages=1025\n"},
		{"zero startup timeout", "service_startup_timeout_seconds=0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			content := tc.extra + base
			if err := os.WriteFile(path, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("invalid configuration was accepted")
			}
		})
	}
}

func TestProtocolIsFixed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	data := "protocol_version=1\n[server]\nendpoint=\"https://mux.example.test\"\n[device]\nname=\"host\"\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("protocol version 1 was accepted")
	}
}

func TestLoadRealTOMLFeatures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	data := `# A valid TOML document with multiline values and comments.
[server]
endpoint = "https://mux.example.test/" # trailing comment

[device]
name = "host # literal"
description = """Development
host"""

[[services]]
id = "echo"
name = "Echo"
command = [
  "/usr/bin/echo", # preserve this array item
  "ready",
]
env = { "MODE" = "test # literal", EMPTY = "" }
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}

	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Device.Name != "host # literal" || got.Device.Description != "Development\nhost" {
		t.Fatalf("device metadata = %+v", got.Device)
	}
	if len(got.Services) != 1 || len(got.Services[0].Command) != 2 || got.Services[0].Command[1] != "ready" {
		t.Fatalf("service command = %+v", got.Services)
	}
	if got.Services[0].Env["MODE"] != "test # literal" || got.Services[0].Env["EMPTY"] != "" {
		t.Fatalf("service environment = %+v", got.Services[0].Env)
	}
}

func TestLoadMultilineArray(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	data := `[server]
endpoint = "https://mux.example.test"
[device]
name = "host"
[[services]]
id = "echo"
name = "Echo"
command = [
  "/usr/bin/echo",
  "ready",
]
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Services) != 1 || len(got.Services[0].Command) != 2 {
		t.Fatalf("service command = %+v", got.Services)
	}
}

func TestNumericBounds(t *testing.T) {
	base := "[server]\nendpoint=\"https://mux.example.test\"\n[device]\nname=\"host\"\n"
	limits := map[string]int{
		"max_bundle_messages":               1024,
		"max_bundle_bytes":                  16_777_216,
		"max_outbound_queue_depth":          16_384,
		"max_service_queue_depth":           4096,
		"max_concurrent_service_operations": 256,
	}
	for key, limit := range limits {
		for _, value := range []int{limit, limit + 1, 0} {
			t.Run(fmt.Sprintf("%s=%d", key, value), func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "config.toml")
				data := key + "=" + strconv.Itoa(value) + "\n" + base
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
				_, err := Load(path)
				if (value == limit && err != nil) || (value != limit && err == nil) {
					t.Fatalf("Load(%s=%d) error = %v", key, value, err)
				}
			})
		}
	}
}

func TestMissingRequiredFields(t *testing.T) {
	for name, data := range map[string]string{
		"device":          "[server]\nendpoint=\"https://mux.example.test\"\n",
		"service name":    "[server]\nendpoint=\"https://mux.example.test\"\n[device]\nname=\"host\"\n[[services]]\nid=\"x\"\ncommand=[\"run\"]\n",
		"service command": "[server]\nendpoint=\"https://mux.example.test\"\n[device]\nname=\"host\"\n[[services]]\nid=\"x\"\nname=\"X\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("configuration with a missing required field was accepted")
			}
		})
	}
}

func TestDefaultConfigPathAndLoadConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("XDG_CONFIG_HOME is not used by os.UserConfigDir on Windows")
	}
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	path := DefaultConfigPath()
	wantPath := filepath.Join(configHome, "minsh", "config.toml")
	if path != wantPath {
		t.Fatalf("DefaultConfigPath() = %q, want %q", path, wantPath)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	data := "[server]\nendpoint=\"https://mux.example.test\"\n[device]\nname=\"host\"\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(); err != nil {
		t.Fatal(err)
	}
}

func TestUnicodeTextRuneBoundaries(t *testing.T) {
	base := "[server]\nendpoint=\"https://mux.example.test\"\n[device]\nname=\"host\"\n"
	for _, tc := range []struct {
		name  string
		value string
		valid bool
	}{
		{"name at 128 runes", strings.Repeat("界", 128), true},
		{"name at 129 runes", strings.Repeat("界", 129), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			data := strings.Replace(base, "name=\"host\"", "name=\""+tc.value+"\"", 1)
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(path)
			if (err == nil) != tc.valid {
				t.Fatalf("Load() error = %v, valid = %t", err, tc.valid)
			}
		})
	}
}

func TestExplicitEmptyPolicyFileResolvesToConfigDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	data := "[server]\nendpoint=\"https://mux.example.test\"\n[device]\nname=\"host\"\n[supervisor]\npolicy_file=\"\"\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.Abs(dir)
	if got.Supervisor.PolicyFile != want {
		t.Fatalf("policy_file = %q, want %q", got.Supervisor.PolicyFile, want)
	}
}

func TestSymlinkedConfigDirectoryResolvesPolicyPath(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	linkDir := filepath.Join(root, "link")
	if err := os.MkdirAll(filepath.Join(realDir, "policies"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "config.toml"), []byte("[server]\nendpoint=\"https://mux.example.test\"\n[device]\nname=\"host\"\n[supervisor]\npolicy_file=\"policies/policy.toml\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	got, err := Load(filepath.Join(linkDir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	realPath, err := filepath.EvalSymlinks(realDir)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.Abs(filepath.Join(realPath, "policies", "policy.toml"))
	if got.Supervisor.PolicyFile != want {
		t.Fatalf("policy_file = %q, want %q", got.Supervisor.PolicyFile, want)
	}
}

func TestWriteValidatesAndFormatsConfigWithoutEnvironmentSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.toml")
	value := model.Config{
		Mux:    model.MuxConfig{Endpoint: "https://mux.example.test"},
		Device: model.DeviceConfig{Name: "workstation", Description: "test"},
		Services: []model.ServiceConfig{{
			LocalID: "server", Name: "Server", Command: []string{"node", "server.js"},
			Env: map[string]string{"API_TOKEN": "secret-value", "MODE": "test"},
		}},
	}
	if err := Write(path, value, false); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, value, false); !os.IsExist(err) {
		t.Fatalf("second Write() error = %v, want already exists", err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Services[0].Env["API_TOKEN"] != "secret-value" {
		t.Fatal("config write changed the stored environment")
	}
	formatted, err := Format(loaded, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(formatted, "secret-value") || !strings.Contains(formatted, "[REDACTED]") {
		t.Fatalf("formatted config did not redact environment values:\n%s", formatted)
	}
	if _, err := Format(loaded, false); err != nil {
		t.Fatalf("Format() = %v", err)
	}
}

func TestLocalOnly(t *testing.T) {
	name := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(name, []byte("[device]\nname=\"host\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(name)
	if err != nil || c.Mux.Endpoint != "" {
		t.Fatal(err)
	}
}

func TestDiscoveryPolicy(t *testing.T) {
	m := model.Mount{Name: "demo", Type: "mcp", Command: []string{filepath.Join(t.TempDir(), "provider")}, Discovery: "auto", ToolModes: map[string]string{"remove": "deny", "save": "ask"}}
	if err := ValidateMounts([]model.Mount{m}); err != nil {
		t.Fatal(err)
	}
	if err := changeMode(&m, "+x", "bin/save"); err != nil || m.ToolModes["save"] != "ask" {
		t.Fatal(m, err)
	}
	if err := changeMode(&m, "-x", "bin/find"); err != nil || m.ToolModes["find"] != "deny" {
		t.Fatal(m, err)
	}
	if err := changeMode(&m, "+x", "bin/find"); err != nil || m.ToolModes["find"] != "" || len(m.AllowTools) != 0 {
		t.Fatal(m, err)
	}
	for _, change := range []func(*model.Mount){
		func(x *model.Mount) { x.Discovery = "yes" },
		func(x *model.Mount) { x.AllowTools = []string{"save"} },
		func(x *model.Mount) { x.ToolModes = map[string]string{"*": "allow"} },
		func(x *model.Mount) { x.Type = "filesystem"; x.Path = t.TempDir(); x.Command = nil; x.ToolModes = nil },
	} {
		bad := m
		change(&bad)
		if ValidateMounts([]model.Mount{bad}) == nil {
			t.Fatal("accepted", bad)
		}
	}
}

func TestClientPlatformTOMLDiagnostics(t *testing.T) {
	for _, tc := range []struct{ input, position, reason string }{
		{"[[mounts]]\r\ndiscovery = \"auto\"\r\n]", "line 3, column 1", "stray bracket"},
		{"[device]\nname = secret_value", "line 2, column 8", "in quotes"},
		{"[device]\nname = \"secret_value", "line 2", "unterminated"},
		{"[device]\nname = \"secret_value\"\nname = \"another\"", "line 3", "duplicate"},
		{"[[mounts]]\ncommand = [\"secret_value\"\n \"other\"]", "line 3", "comma"},
		{"[[mounts]]\ncommand = \"secret_value\"", "line 2", "array"},
		{"[[mounts]]\ndiscovery = [\"secret_value\"]", "line 2", "quoted string"},
		{"[[mounts]]\npath = \"C:\\Users\\secret_value\"", "line 2", "escape"},
		{"[device]\nname = 'Привет' ]", "line 2, column 17", "stray bracket"},
		{"[[services]]\n[services.env]\nsecret_key = 123", "line 3", "quoted string"},
	} {
		_, err := Decode("config.toml", []byte(tc.input))
		if err == nil || !strings.Contains(err.Error(), tc.position) || !strings.Contains(err.Error(), tc.reason) || strings.Contains(err.Error(), "secret") {
			t.Errorf("want %s and %s without raw input, got %v", tc.position, tc.reason, err)
		}
	}
}
