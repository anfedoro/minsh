package integration

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"minsh/client/stdio/internal/config"
	"minsh/client/stdio/tests/wiretest"
)

func TestConfigureThenStartMCP(t *testing.T) {
	bin := wiretest.BuildBinary(t)
	workspace := t.TempDir()
	path := filepath.Join(t.TempDir(), "policy.toml")
	if err := os.WriteFile(filepath.Join(workspace, "sample.txt"), []byte("configured\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "stdio", "--configure", "--config", path, "--workspace", filepath.Dir(workspace))
	cmd.Stdin = strings.NewReader(strings.Repeat("\n", 11) + "yes\n")
	var output, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("configure: %v, stderr=%s", err, stderr.String())
	}
	if !strings.Contains(output.String(), "Saved ") || strings.Contains(output.String(), `"jsonrpc"`) {
		t.Fatalf("configuration did not finish independently of MCP: %s", output.String())
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "configuration-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: exec.Command(bin, "stdio", "--config", path, "--workspace", workspace)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 6 {
		t.Fatalf("configured tools: %+v, %v", tools, err)
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "fs.read", Arguments: map[string]any{"path": "sample.txt"}})
	if err != nil || result.IsError {
		t.Fatalf("configured read: %+v, %v", result, err)
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "proc.run", Arguments: map[string]any{"argv": []string{"invalid"}}})
	if err == nil && !result.IsError {
		t.Fatal("configuration unexpectedly enabled process execution")
	}
}

func TestConfigureEOFExitsWithoutStartingMCP(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.toml")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, wiretest.BuildBinary(t), "stdio", "--configure", "--config", path)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err == nil || !strings.Contains(stderr.String(), "cancelled") {
		t.Fatalf("EOF did not cancel configuration: %v, %s", err, stderr.String())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("EOF created a configuration: %v", err)
	}
}

func TestFirstRunCreatesAndReusesDefaultTOML(t *testing.T) {
	bin := wiretest.BuildBinary(t)
	home := t.TempDir()
	workspace := filepath.Join(home, "projects")
	if err := os.MkdirAll(filepath.Join(workspace, "repo"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MINSH_CONFIG", "")
	t.Setenv("MINSH_WORKSPACE", "repo")
	path := filepath.Join(home, ".config", "minsh", "minsh.toml")
	list := func(cwd string) []string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "stdio")
		cmd.Dir = cwd
		client := mcp.NewClient(&mcp.Implementation{Name: "first-run-test", Version: "1"}, nil)
		session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		response, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range response.Tools {
			names = append(names, tool.Name)
		}
		slices.Sort(names)
		return names
	}
	if got := list(workspace); !slices.Equal(got, []string{"fs.list", "fs.read", "image.read", "pdf.info", "pdf.read_pages", "search.text"}) {
		t.Fatalf("first launch tools: %v", got)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workspace != workspace || !cfg.TemporaryAccess {
		t.Fatalf("unexpected first-run settings: %+v", cfg)
	}
	body := []byte("workspace = " + strconv.Quote(workspace) + "\n# operator policy\n[policy.tools]\n\"fs.list\" = 'allow'\n")
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	if got := list(t.TempDir()); !slices.Equal(got, []string{"fs.list"}) {
		t.Fatalf("second launch tools: %v", got)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, body) {
		t.Fatalf("configuration changed: %q, %v", data, err)
	}
}
