package integration

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"minsh/client/stdio/tests/wiretest"
)

func TestPerCallProjectsOverSharedStdio(t *testing.T) {
	root := t.TempDir()
	for _, project := range []string{"first", "second"} {
		dir := filepath.Join(root, project)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "marker"), []byte(project), 0600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "policy.toml")
	if err := os.WriteFile(path, []byte("workspace = "+strconv.Quote(root)+"\n[policy]\ndefault = 'allow'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MINSH_WORKSPACE", "")
	cmd := exec.Command(wiretest.BuildBinary(t), "stdio", "--config", path)
	session, ctx := connectPolicySession(t, cmd, nil)
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 9 {
		t.Fatalf("tool count: %d", len(tools.Tools))
	}
	for _, tool := range tools.Tools {
		data, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Required   []string
			Properties map[string]struct{ Type string }
		}
		if err := json.Unmarshal(data, &schema); err != nil || !slices.Contains(schema.Required, "project") || schema.Properties["project"].Type != "string" {
			t.Fatalf("invalid %s project schema: %s", tool.Name, data)
		}
	}
	// Both requests use the same relative filename on the same MCP session.
	var group sync.WaitGroup
	for _, project := range []string{"first", "second"} {
		group.Go(func() {
			result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "fs.read", Arguments: map[string]any{"project": project, "path": "marker"}})
			if err != nil || result.IsError {
				t.Errorf("read %s: %+v %v", project, result, err)
				return
			}
			data, err := json.Marshal(result.StructuredContent)
			var read struct{ Content string }
			if err != nil || json.Unmarshal(data, &read) != nil || read.Content != project {
				t.Errorf("read %s returned %s", project, data)
			}
		})
	}
	group.Wait()
	for _, args := range []map[string]any{
		{}, {"project": nil}, {"project": ""}, {"project": "."}, {"project": ".."},
		{"project": root}, {"project": t.TempDir()}, {"project": "missing"},
		{"project": "first", "path": "../second"},
		// The temporary directory also requires a valid project.
		{"path": os.TempDir()},
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "fs.list", Arguments: args})
		if err != nil || !result.IsError {
			t.Fatalf("expected tool error for %v: %+v %v", args, result, err)
		}
	}
	// Startup-pinned sessions retain the original tool contract.
	fixed, fixedCtx := connectPolicySession(t, exec.Command(wiretest.BuildBinary(t), "stdio", "--config", path, "--workspace", "first"), nil)
	result, err := fixed.CallTool(fixedCtx, &mcp.CallToolParams{Name: "fs.read", Arguments: map[string]any{"project": "second", "path": "marker"}})
	if err != nil || !result.IsError {
		t.Fatalf("fixed project override: %+v %v", result, err)
	}
}
