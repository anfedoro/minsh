package runtime

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"minsh/client/internal/identity"
	"minsh/client/internal/model"
	"minsh/client/internal/version"
)

func TestShellPermissionContext(t *testing.T) {
	m := shellRequest{Type: "request", ID: "id", Caller: "grant", Permissions: 2}
	if !m.valid() {
		t.Fatal("full grant rejected")
	}
	m.Type = "scoped_request"
	if m.valid() {
		t.Fatal("missing custom policy accepted")
	}
	m.Rules = map[string]string{}
	if !m.valid() {
		t.Fatal("explicit deny-all rejected")
	}
	for _, change := range []func(*shellRequest){
		func(r *shellRequest) { r.Type = "request" },
		func(r *shellRequest) { r.Caller = "" },
		func(r *shellRequest) { r.Permissions = 0 },
		func(r *shellRequest) { r.Permissions = 1 },
		func(r *shellRequest) { r.Permissions = 3 },
	} {
		bad := m
		change(&bad)
		if bad.valid() {
			t.Fatal("invalid permission context accepted", bad)
		}
	}
}

func TestNewControlDoesNotLoadConfig(t *testing.T) {
	stateDir := t.TempDir()
	configPath := filepath.Join(stateDir, "malformed.toml")
	if err := os.WriteFile(configPath, []byte("not = [valid"), 0o600); err != nil {
		t.Fatal(err)
	}

	c := NewControl(Options{ConfigPath: configPath, StateDir: stateDir})
	if c == nil {
		t.Fatal("NewControl returned nil")
	}
	if c.Paths.ConfigPath != configPath || c.Paths.StateDir != stateDir {
		t.Fatalf("control paths = %#v", c.Paths)
	}
}

func TestConfiguredQueueAndIndependentStartupWiring(t *testing.T) {
	c := &Client{Config: model.Config{
		MaxOutboundQueueDepth: 17, MaxServiceQueueDepth: 23,
		ServiceStartupTimeoutSeconds: 2.5,
		Services:                     []model.ServiceConfig{{LocalID: "svc", Name: "Service", Command: []string{"service"}}},
	}}
	items, err := c.endpoints()
	if err != nil {
		t.Fatal(err)
	}
	serviceConfig := reflect.ValueOf(items[0]).Elem().FieldByName("cfg")
	if got := int(serviceConfig.FieldByName("QueueDepth").Int()); got != 23 {
		t.Fatalf("local service queue depth = %d, want 23", got)
	}
	if got := time.Duration(serviceConfig.FieldByName("StartupTimeout").Int()); got != 2500*time.Millisecond {
		t.Fatalf("local service startup timeout = %s, want 2.5s", got)
	}
	if got := time.Duration(serviceConfig.FieldByName("Grace").Int()); got == 2500*time.Millisecond {
		t.Fatalf("local service grace must remain independent from startup timeout: %s", got)
	}
	engine := c.newEngine(nil)
	if engine.Config.DataQueueDepth != 17 {
		t.Fatalf("tunnel data queue depth = %d, want 17", engine.Config.DataQueueDepth)
	}
}

func TestHelloUsesReplacementIdentityAndBuildVersion(t *testing.T) {
	c := &Client{Config: model.Config{Device: model.DeviceConfig{Name: "host"}}}
	e := c.newEngine(nil)
	if got := e.Config.Hello.Client["name"]; got != "minsh-client" {
		t.Fatalf("hello product identity = %q", got)
	}
	if got := e.Config.Hello.Client["version"]; got != version.Current() {
		t.Fatalf("hello version = %q, want %q", got, version.Current())
	}
}

func TestPreflightReusesPythonShapedStateWithoutNewDevice(t *testing.T) {
	stateDir := t.TempDir()
	endpoint := "https://mux.example.test"
	active, err := identity.Generate(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	connector := "connector-python"
	realm := "realm-python"
	active.ConnectorID = &connector
	active.RealmID = &realm
	identityJSON, err := json.MarshalIndent(active, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	// Write external JSON directly, without using either Go persistence store.
	files := map[string][]byte{
		"device_identity.json": identityJSON,
		"credentials.json":     []byte(`{"access_token": "token-python", "connector_id": "connector-python", "mux_endpoint": "https://mux.example.test", "realm_id": "realm-python", "tunnel_id": "tunnel-python"}` + "\n"),
		"config.toml": []byte(`protocol_version = 3
[server]
endpoint = "https://mux.example.test"
[device]
name = "devhost"
[supervisor]
enabled = true
policy_file = "supervisor-policy.toml"
[[services]]
id = "codebase-memory"
name = "Codebase Memory"
command = ["/local/bin/codebase-memory-mcp"]
[[services]]
id = "codex"
name = "Codex"
command = ["/local/bin/codex-mcp"]
env = { CODEX_BIN = "/local/bin/codex", CODEX_APPROVAL_POLICY = "require_approval", CODEX_SANDBOX = "workspace-write" }
`),
		"supervisor-policy.toml": []byte("version = \"1.4\"\npolicy_type = \"coding\"\npolicy = \"Existing host policy\"\n"),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(stateDir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := New(Options{ConfigPath: filepath.Join(stateDir, "config.toml"), StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	id, record, err := c.Preflight()
	if err != nil {
		t.Fatalf("Preflight() rejected reusable Python-shaped state: %v", err)
	}
	if id.ConnectorID == nil || *id.ConnectorID != connector || record.ConnectorID != connector {
		t.Fatal("preflight changed the existing connector identity")
	}
	if id.KeyID != active.KeyID || id.PrivateKey != active.PrivateKey || record.TunnelID != "tunnel-python" || record.RealmID == nil || *record.RealmID != realm {
		t.Fatal("preflight did not reuse existing identity and tunnel state")
	}
	if got := c.Config.Services[1].Env; got["CODEX_APPROVAL_POLICY"] != "require_approval" || got["CODEX_SANDBOX"] != "workspace-write" {
		t.Fatal("existing Codex execution settings were not preserved")
	}
	r, err := c.registry()
	if err != nil {
		t.Fatal(err)
	}
	var serviceIDs []string
	for _, item := range r.Inventory().Services {
		serviceIDs = append(serviceIDs, item.LocalID)
	}
	if !reflect.DeepEqual(serviceIDs, []string{"codebase-memory", "codex", "supervisor-policy"}) {
		t.Fatalf("replacement inventory = %v", serviceIDs)
	}
	for name, before := range files {
		after, err := os.ReadFile(filepath.Join(stateDir, name))
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("migration preflight modified %s", name)
		}
	}
}
