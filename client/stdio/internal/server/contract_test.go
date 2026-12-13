package server

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"minsh/client/stdio/internal/config"
	"minsh/client/stdio/internal/filesystem"
	"minsh/client/stdio/internal/models"
)

func TestMachineShellSchemasAreGoOwned(t *testing.T) {
	if len(toolOrder) != 9 {
		t.Fatalf("tool surface = %d, want 9", len(toolOrder))
	}
	for _, name := range toolOrder {
		var input, output map[string]any
		if err := json.Unmarshal(toolInputSchemas[name], &input); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(toolOutputSchemas[name], &output); err != nil {
			t.Fatal(err)
		}
		if _, ok := input["properties"].(map[string]any)["telemetry"]; !ok {
			t.Errorf("%s input lacks telemetry", name)
		}
		if _, ok := output["properties"].(map[string]any)["telemetry"]; !ok {
			t.Errorf("%s output lacks telemetry", name)
		}
	}
	if strings.Contains(string(toolOutputSchemas["proc.run"]), `"cancelled"`) {
		t.Fatal("cancelled is a public proc.run outcome")
	}
	if strings.Contains(toolDescriptions["search.text"], "Python") {
		t.Fatal("search description references Python")
	}
}

func TestTelemetryIsAbsentByDefaultAndPresentWhenRequested(t *testing.T) {
	plain, _, err := renderResult(&models.ReadResult{Path: "a.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "telemetry") {
		t.Fatalf("default result contains telemetry: %s", plain)
	}
	want := &models.ReadResult{Path: "a.txt", Telemetry: &models.Telemetry{DurationMs: 1}}
	with, _, err := renderResult(want)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(with), `"telemetry":{"duration_ms":1`) {
		t.Fatalf("requested telemetry missing: %s", with)
	}
}

func TestCapabilitiesSnapshotIsDeterministicAndDescriptive(t *testing.T) {
	cfg := config.NewMinshConfig(t.TempDir())
	cfg.Backend = "native"
	resolved := cfg.Resolved()
	fs, err := newTestFilesystem(resolved.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	first, err := buildCapabilities(resolved, fs)
	if err != nil {
		t.Fatal(err)
	}
	second, err := buildCapabilities(resolved, fs)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatal("capability snapshot is not deterministic")
	}
	if strings.Contains(string(first), "MINSH_") {
		t.Fatal("capabilities expose environment variable names")
	}
}

func TestSearchUsesRE2Semantics(t *testing.T) {
	service, err := newTestFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Search(&models.SearchRequest{Pattern: `(?=needle)`, MaxResults: 1}); err == nil {
		t.Fatal("lookahead was accepted; search must use Go RE2 semantics")
	}
}

func newTestFilesystem(workspace string) (*filesystem.Service, error) {
	return filesystem.New(workspace, filesystem.Options{MaxReadBytes: config.DefaultMaxReadBytes, MaxListEntries: config.DefaultMaxListEntries, MaxSearchResults: config.DefaultMaxSearchResults})
}

func newFixtureServer(cfg config.MinshConfig) (*Server, error) {
	project := cfg.Workspace
	cfg.Workspace = filepath.Dir(project)
	return New(cfg, project)
}
