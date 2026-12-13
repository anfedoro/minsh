package integration

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"minsh/client/stdio/tests/wiretest"
)

func TestMachineShellDiscoveryAndCapabilities(t *testing.T) {
	bin := wiretest.BuildBinary(t)
	lines := wiretest.Handshake()
	lines = append(lines,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"minsh://capabilities"}}`,
	)
	res := wiretest.RunSession(t, bin, t.TempDir(), lines)
	if res.ExitCode != 0 {
		t.Fatalf("exit code %d; stderr: %s", res.ExitCode, res.Stderr)
	}
	res.AssertStdoutPurity(t, 4)
	res.ParseIDs(t)
	var tools struct {
		Result struct {
			Tools []struct {
				Name        string         `json:"name"`
				InputSchema map[string]any `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res.ByID[2], &tools); err != nil {
		t.Fatal(err)
	}
	if len(tools.Result.Tools) != 9 {
		t.Fatalf("tools = %d, want 9", len(tools.Result.Tools))
	}
	for _, tool := range tools.Result.Tools {
		if _, ok := tool.InputSchema["properties"]; !ok {
			t.Fatalf("%s has no input properties", tool.Name)
		}
	}
	var resources struct {
		Result struct {
			Resources []struct {
				URI  string `json:"uri"`
				MIME string `json:"mimeType"`
			} `json:"resources"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res.ByID[3], &resources); err != nil {
		t.Fatal(err)
	}
	if len(resources.Result.Resources) != 1 || resources.Result.Resources[0].URI != "minsh://capabilities" || resources.Result.Resources[0].MIME != "application/json" {
		t.Fatalf("resources = %s", res.ByID[3])
	}
	var read struct {
		Result struct {
			Contents []struct {
				URI  string `json:"uri"`
				MIME string `json:"mimeType"`
				Text string `json:"text"`
			} `json:"contents"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res.ByID[4], &read); err != nil {
		t.Fatal(err)
	}
	if len(read.Result.Contents) != 1 || read.Result.Contents[0].URI != "minsh://capabilities" || read.Result.Contents[0].MIME != "application/json" {
		t.Fatalf("resource read = %s", res.ByID[4])
	}
	if !strings.Contains(read.Result.Contents[0].Text, `"machine_intelligence_shell"`) {
		t.Fatalf("capability product missing: %s", read.Result.Contents[0].Text)
	}
	if strings.Contains(read.Result.Contents[0].Text, "MINSH_") {
		t.Fatalf("capability leaks environment names: %s", read.Result.Contents[0].Text)
	}
}

func writeFixture(workspace, name, content string) error {
	path := filepath.Join(workspace, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

func TestMachineShellTelemetryContract(t *testing.T) {
	bin := wiretest.BuildBinary(t)
	ws := t.TempDir()
	if err := writeFixture(ws, "a.txt", "needle\nother\nneedle\n"); err != nil {
		t.Fatal(err)
	}
	lines := wiretest.Handshake()
	lines = append(lines,
		wiretest.ToolCallLine(2, "fs.read", map[string]any{"path": "a.txt"}),
		wiretest.ToolCallLine(3, "search.text", map[string]any{"pattern": "needle", "telemetry": true}),
		wiretest.ToolCallLine(4, "proc.run", map[string]any{"argv": []string{"printf", "ok"}, "telemetry": true}),
	)
	res := wiretest.RunSession(t, bin, ws, lines)
	res.ParseIDs(t)
	for _, id := range []int{2, 3, 4} {
		if strings.Contains(string(res.ByID[id]), `"telemetry"`) == (id == 2) {
			t.Fatalf("telemetry presence for id %d: %s", id, res.ByID[id])
		}
	}
	var search struct {
		Result struct {
			Structured map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res.ByID[3], &search); err != nil {
		t.Fatal(err)
	}
	telemetry, ok := search.Result.Structured["telemetry"].(map[string]any)
	if !ok {
		t.Fatalf("search telemetry missing: %s", res.ByID[3])
	}
	if telemetry["duration_ms"].(float64) < 0 || telemetry["files_visited"].(float64) != 1 || telemetry["files_scanned"].(float64) != 1 || telemetry["matches_returned"].(float64) != 2 {
		t.Fatalf("search telemetry = %#v", telemetry)
	}
	var process struct {
		Result struct {
			Structured map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res.ByID[4], &process); err != nil {
		t.Fatal(err)
	}
	if _, ok := process.Result.Structured["duration_ms"]; ok {
		t.Fatal("process duration leaked at top level")
	}
	pt, ok := process.Result.Structured["telemetry"].(map[string]any)
	if !ok || pt["stdout_bytes"].(float64) != 2 {
		t.Fatalf("process telemetry = %#v", process.Result.Structured["telemetry"])
	}
}

func TestInternalTelemetryJSONLIsSafe(t *testing.T) {
	bin := wiretest.BuildBinary(t)
	workspace := t.TempDir()
	if err := writeFixture(workspace, "secret.txt", "do-not-log-this-content\n"); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "telemetry.jsonl")
	lines := append(wiretest.Handshake(), wiretest.ToolCallLine(2, "fs.read", map[string]any{"path": "secret.txt", "telemetry": true}))
	cmd := exec.Command(bin, "stdio", "--workspace", workspace, "--telemetry-log", logPath, "--config", wiretest.UnrestrictedPolicy(t, workspace))
	cmd.Stdin = bytes.NewBufferString(strings.Join(lines, "\n") + "\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("minsh: %v: %s", err, out)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"tool":"fs.read"`) || !strings.Contains(string(data), `"duration_ms"`) {
		t.Fatalf("incomplete telemetry: %s", data)
	}
	if strings.Contains(string(data), "do-not-log-this-content") || strings.Contains(string(data), "secret.txt") {
		t.Fatalf("telemetry contains sensitive request data: %s", data)
	}
}
