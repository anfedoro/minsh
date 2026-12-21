package doctor

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"minsh/client/internal/config"
	"minsh/client/internal/credentials"
	"minsh/client/internal/identity"
	"minsh/client/internal/model"
	"minsh/client/internal/paths"
	"minsh/client/internal/service"
)

func TestRunChecksLocalStateAndNeverPrintsAccessToken(t *testing.T) {
	var requests atomic.Int32
	var status atomic.Int32
	status.Store(http.StatusUnauthorized)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(int(status.Load()))
	}))
	defer server.Close()

	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	if err := os.Mkdir(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	p := paths.New(stateDir)
	p.ConfigPath = filepath.Join(root, "config", "config.toml")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.Write(p.ConfigPath, model.Config{
		Mux:    model.MuxConfig{Endpoint: server.URL},
		Device: model.DeviceConfig{Name: "doctor-test"},
		Mounts: []model.Mount{{Type: "mcp", Name: "test", Command: []string{executable}, AllowTools: []string{"test"}}},
	}, false); err != nil {
		t.Fatal(err)
	}

	active, err := identity.Generate(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	connector := "connector-test"
	active.ConnectorID = &connector
	if err := identity.NewStore(p.IdentityPath).Write(active); err != nil {
		t.Fatal(err)
	}
	secret := "must-never-appear-in-doctor-output"
	if err := credentials.NewCredentialStore(p.CredentialsPath).Write(credentials.CredentialRecord{
		MuxEndpoint: server.URL, ConnectorID: connector, TunnelID: "tunnel-test", AccessToken: secret,
	}); err != nil {
		t.Fatal(err)
	}

	previous := inspectService
	inspectService = func(context.Context, service.Config) (service.State, error) {
		return service.State{Detail: "not installed"}, nil
	}
	t.Cleanup(func() { inspectService = previous })
	var output bytes.Buffer
	err = Run(context.Background(), p, executable, &output, false)
	if err == nil {
		t.Fatal("Run() passed despite rejected tunnel credentials")
	}
	text := output.String()
	for _, want := range []string{"binary version", "config exists / parses", "config permissions", "state directory", "credentials", "device identity", "MINSH endpoint reachable", "authentication usable", "mount test.mcp: executable present", "background service"} {
		if !strings.Contains(text, want) {
			t.Errorf("doctor output is missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, secret) {
		t.Fatal("doctor output contains an access token")
	}
	if requests.Load() != 2 {
		t.Fatal("expected endpoint and tunnel checks")
	}
	status.Store(http.StatusBadGateway)
	output.Reset()
	if Run(t.Context(), p, executable, &output, false) == nil || !strings.Contains(output.String(), "HTTP 502") || requests.Load() != 3 {
		t.Fatal("unexpected response should stop tunnel authentication")
	}
	if err := os.Chmod(p.ConfigPath, 0644); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if Run(t.Context(), p, executable, &output, false) == nil || requests.Load() != 3 {
		t.Fatal("network request with a non-private config")
	}
	if err := os.Remove(p.ConfigPath); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if Run(t.Context(), p, executable, &output, false) == nil || requests.Load() != 3 {
		t.Fatal("network request without a config")
	}
}

func TestProbeEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	status, err := probeEndpoint(context.Background(), server.URL)
	if err != nil || status != http.StatusServiceUnavailable {
		t.Fatalf("probeEndpoint() = %d, %v", status, err)
	}
}

func TestRunReportsUnenrolledIdentityAsNotReady(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	if err := os.Mkdir(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	p := paths.New(stateDir)
	p.ConfigPath = filepath.Join(root, "config", "config.toml")
	if err := config.Write(p.ConfigPath, model.Config{
		Mux:    model.MuxConfig{Endpoint: "http://127.0.0.1:0"},
		Device: model.DeviceConfig{Name: "doctor-test"},
	}, false); err != nil {
		t.Fatal(err)
	}
	active, err := identity.Generate("http://127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := identity.NewStore(p.IdentityPath).Write(active); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	previous := inspectService
	inspectService = func(context.Context, service.Config) (service.State, error) {
		return service.State{Detail: "not installed"}, nil
	}
	t.Cleanup(func() { inspectService = previous })
	var output bytes.Buffer
	if err := Run(context.Background(), p, executable, &output, false); err == nil {
		t.Fatal("Run() passed with an unenrolled identity and missing credentials")
	}
	text := output.String()
	if !strings.Contains(text, "device identity: device identity is not enrolled; run login") {
		t.Fatalf("doctor output did not report the unenrolled identity:\n%s", text)
	}
	if !strings.Contains(text, "authentication usable: skipped because credentials or device identity are unavailable") {
		t.Fatalf("doctor output did not skip auth without credentials:\n%s", text)
	}
}

// TestDoctorProvider is a subprocess fixture. Record every start and tool call.
func TestDoctorProvider(t *testing.T) {
	args := os.Args
	if len(args) < 5 || args[len(args)-3] != "--" {
		return
	}
	marker := args[len(args)-2]
	if os.WriteFile(marker, []byte("started"), 0600) != nil {
		os.Exit(1)
	}
	if strings.HasSuffix(marker, "broken") {
		os.Stderr.WriteString(args[len(args)-1])
		os.Exit(1)
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	for _, name := range []string{"list", "private_tool"} {
		s.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			os.WriteFile(marker+".called", nil, 0600)
			return &mcp.CallToolResult{}, nil
		})
	}
	if s.Run(context.Background(), &mcp.StdioTransport{}) != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func TestProviderDiagnostics(t *testing.T) {
	previous := inspectService
	inspectService = func(context.Context, service.Config) (service.State, error) { return service.State{}, nil }
	t.Cleanup(func() { inspectService = previous })
	root := t.TempDir()
	p := paths.New(filepath.Join(root, "state"))
	p.ConfigPath = filepath.Join(root, "config", "config.toml")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const secret = "private-argument"
	mount := func(name string, allow ...string) model.Mount {
		return model.Mount{Type: "mcp", Name: name, Command: []string{exe, "-test.run=^TestDoctorProvider$", "--", filepath.Join(root, name), secret}, AllowTools: allow}
	}
	cfg := model.Config{Device: model.DeviceConfig{Name: "demo"}, Mounts: []model.Mount{mount("ready", "list", "list"), mount("disabled")}}
	write := func() {
		t.Helper()
		if err := config.Write(p.ConfigPath, cfg, true); err != nil {
			t.Fatal(err)
		}
	}
	check := func(probe, success bool, want ...string) {
		t.Helper()
		var out bytes.Buffer
		err := Run(t.Context(), p, exe, &out, probe)
		if (err == nil) != success {
			t.Fatal(err, out.String())
		}
		for _, value := range want {
			if !strings.Contains(out.String(), value) {
				t.Fatal(value, out.String())
			}
		}
		for _, value := range []string{secret, "private_tool", "all configured executables exist"} {
			if strings.Contains(out.String(), value) {
				t.Fatal(out.String())
			}
		}
		for _, m := range cfg.Mounts {
			if _, err := os.Stat(filepath.Join(root, m.Name+".called")); !os.IsNotExist(err) {
				t.Fatal("unexpected tools/call", m.Name)
			}
		}
	}
	absent := func(name string) {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatal("unexpected launch", name)
		}
	}
	write()
	check(true, false, "catalog check skipped")
	if err := os.Mkdir(p.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	check(false, true, "executable present")
	absent("ready")
	if runtime.GOOS == "linux" {
		t.Run("optional user session", func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			t.Setenv("XDG_RUNTIME_DIR", dir)
			for _, providers := range []bool{false, true} {
				var output bytes.Buffer
				err := Run(t.Context(), p, exe, &output, providers)
				if err != nil || !strings.Contains(output.String(), "! background service: systemctl unavailable") ||
					strings.Contains(output.String(), "not installed (optional)") {
					t.Fatal(err, output.String())
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte("#!/bin/sh\necho 257\n"), 0700); err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			if err := Run(t.Context(), p, exe, &output, false); err != nil ||
				!strings.Contains(output.String(), "✓ systemd user session: reachable") ||
				!strings.Contains(output.String(), "✓ background service: not installed (optional)") {
				t.Fatal(err, output.String())
			}
		})
	}
	check(true, true, "ready.mcp: catalog verified, 1 allowed", "no tools allowed")
	absent("disabled")
	auto := mount("automatic")
	auto.Discovery = "auto"
	cfg.Mounts = append(cfg.Mounts, auto)
	write()
	check(true, true, "automatic.mcp: catalog verified, 2 discovered")
	missing := mount("missing", "list")
	missing.Command[0] = filepath.Join(root, "does-not-exist")
	cfg.Mounts = append([]model.Mount{missing, mount("broken", "list"), mount("partial", "list", "missing")}, cfg.Mounts...)
	write()
	check(true, false, "missing.mcp: MCP program unavailable", "broken.mcp: service unavailable", "partial.mcp: catalog missing 1", "ready.mcp: catalog verified")
	absent("disabled")
}
