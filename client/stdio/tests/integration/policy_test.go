package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"minsh/client/stdio/internal/filesystem"
	"minsh/client/stdio/tests/wiretest"
)

func policySession(t *testing.T, workspace, policy string, opts *mcp.ClientOptions) (*mcp.ClientSession, context.Context) {
	t.Helper()
	policyPath := filepath.Join(t.TempDir(), "policy.toml")
	body := "workspace = " + strconv.Quote(filepath.Dir(workspace)) + "\n" + policy
	if err := os.WriteFile(policyPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(wiretest.BuildBinary(t), "stdio", "--config", policyPath, "--workspace", workspace)
	return connectPolicySession(t, cmd, opts)
}

func connectPolicySession(t *testing.T, cmd *exec.Cmd, opts *mcp.ClientOptions) (*mcp.ClientSession, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	client := mcp.NewClient(&mcp.Implementation{Name: "policy-test", Version: "1"}, opts)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session, ctx
}

func TestReadOnlyPolicyOverStdio(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(home, "projects", "repo")
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "sample.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	preset := filepath.Join(wiretest.ModuleRoot(t), "configs", "read-only.toml")
	cmd := exec.Command(wiretest.BuildBinary(t), "stdio", "--config", preset, "--workspace", "repo")
	cmd.Env = append(os.Environ(), "HOME="+home, "USERPROFILE="+home)
	session, ctx := connectPolicySession(t, cmd, nil)
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 6 {
		t.Fatalf("tools=%+v", tools.Tools)
	}
	for _, tool := range tools.Tools {
		if tool.Name != "pdf.info" && tool.Name != "pdf.read_pages" && tool.Name != "image.read" && tool.Name != "fs.read" && tool.Name != "fs.list" && tool.Name != "search.text" {
			t.Fatalf("forbidden tool advertised: %s", tool.Name)
		}
	}
	for name, args := range map[string]map[string]any{
		"fs.write":      {"path": "created.txt", "content": "forbidden"},
		"fs.apply_edit": {"path": "sample.txt", "old_text": "hello", "new_text": "forbidden", "expected_sha256": strings.Repeat("0", 64)},
		"proc.run":      {"argv": []string{"touch", filepath.Join(workspace, "process-marker")}},
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err == nil && !result.IsError {
			t.Fatalf("%s was accepted: %+v", name, result)
		}
	}
	for _, file := range []string{"created.txt", "process-marker"} {
		if _, err := os.Stat(filepath.Join(workspace, file)); !os.IsNotExist(err) {
			t.Fatalf("forbidden operation produced %s", file)
		}
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "fs.read", Arguments: map[string]any{"path": "missing", "telemetry": true}})
	if err != nil || !result.IsError {
		t.Fatalf("missing file result=%+v err=%v", result, err)
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "fs.read", Arguments: map[string]any{"path": "sample.txt"}})
	if err != nil || result.IsError {
		t.Fatalf("server failed after filesystem error: %+v %v", result, err)
	}
	resource, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: "minsh://capabilities"})
	if err != nil {
		t.Fatal(err)
	}
	var caps struct {
		Workspace struct {
			Root       string `json:"root"`
			AccessRoot string `json:"access_root"`
			Write      bool   `json:"write"`
		} `json:"workspace"`
		Process struct {
			Enabled bool `json:"enabled"`
		} `json:"process"`
		Features struct {
			Tools []string `json:"tools"`
		} `json:"features"`
	}
	if err := json.Unmarshal([]byte(resource.Contents[0].Text), &caps); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	if caps.Workspace.Root != filepath.ToSlash(root) || caps.Workspace.AccessRoot != filepath.ToSlash(filepath.Dir(root)) {
		t.Fatalf("wrong session roots: %+v", caps.Workspace)
	}
	if caps.Workspace.Write || caps.Process.Enabled || len(caps.Features.Tools) != 6 {
		t.Fatalf("incorrect capabilities: %s", resource.Contents[0].Text)
	}
}

func TestWritablePolicyConfinesSessionToProject(t *testing.T) {
	area := t.TempDir()
	project := filepath.Join(area, "first")
	sibling := filepath.Join(area, "second")
	for _, dir := range []string{project, sibling} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(sibling, "marker")
	if err := os.WriteFile(target, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	session, ctx := policySession(t, project, `temporary_access = false
[policy.tools]
"fs.read" = "allow"
"fs.write" = "allow"
"fs.apply_edit" = "allow"`, nil)
	call := func(name string, arguments map[string]any, wantError bool) {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
		if err != nil || result.IsError != wantError {
			t.Fatalf("%s %v: result=%+v err=%v", name, arguments, result, err)
		}
	}
	call("fs.write", map[string]any{"path": "local", "content": "inside"}, false)
	data, err := os.ReadFile(filepath.Join(project, "local"))
	if err != nil || string(data) != "inside" {
		t.Fatalf("project write: %q %v", data, err)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte("original")))
	for _, path := range []string{"../second/marker", target} {
		call("fs.read", map[string]any{"path": path}, true)
		call("fs.write", map[string]any{"path": path, "content": "changed", "expected_sha256": hash}, true)
		call("fs.apply_edit", map[string]any{"path": path, "expected_sha256": hash, "old_text": "original", "new_text": "changed"}, true)
	}
	data, err = os.ReadFile(target)
	if err != nil || string(data) != "original" {
		t.Fatalf("sibling marker: %q %v", data, err)
	}
}

func TestAskPolicyOverStdio(t *testing.T) {
	for _, action := range []string{"approve", "decline", "cancel", "false", "missing", "unsupported", "url_only", "rpc_error"} {
		t.Run(action, func(t *testing.T) {
			workspace := t.TempDir()
			var prompts atomic.Int64
			opts := &mcp.ClientOptions{}
			if action != "unsupported" {
				opts.ElicitationHandler = func(ctx context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					prompts.Add(1)
					if req.Params.Mode != "form" || !strings.Contains(req.Params.Message, "fs.write") || !strings.Contains(req.Params.Message, "file-") {
						t.Error("approval lacks operation details")
					}
					entries, err := os.ReadDir(workspace)
					if err != nil || len(entries) != int(prompts.Load())-1 {
						t.Error("operation ran before its approval")
					}
					switch action {
					case "approve":
						return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approved": true}}, nil
					case "false":
						return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approved": false}}, nil
					case "missing":
						return &mcp.ElicitResult{Action: "accept", Content: map[string]any{}}, nil
					case "rpc_error":
						return nil, context.Canceled
					default:
						return &mcp.ElicitResult{Action: action}, nil
					}
				}
			}
			if action == "url_only" {
				opts.Capabilities = &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{URL: &mcp.URLElicitationCapabilities{}}}
			}
			session, ctx := policySession(t, workspace, `[policy]

[policy.tools]
"fs.write" = "ask"`, opts)
			count := 1
			if action == "approve" {
				count = 2
			}
			for i := 0; i < count; i++ {
				name := []string{"file-one", "file-two"}[i]
				result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "fs.write", Arguments: map[string]any{"path": name, "content": "approved fixture"}})
				if err != nil && action != "missing" && action != "rpc_error" {
					t.Fatal(err)
				}
				if err == nil && result.IsError == (action == "approve") {
					encoded, _ := json.Marshal(result)
					t.Fatalf("unexpected result: %s", encoded)
				}
				_, statErr := os.Stat(filepath.Join(workspace, name))
				if (statErr == nil) != (action == "approve") {
					t.Fatalf("approval side effect mismatch: %v", statErr)
				}
			}
			wantPrompts := int64(count)
			if action == "unsupported" || action == "url_only" {
				wantPrompts = 0
			}
			if prompts.Load() != wantPrompts {
				t.Fatalf("prompts=%d want %d", prompts.Load(), wantPrompts)
			}
		})
	}
}

func TestAskPolicyLegacyStdio(t *testing.T) {
	workspace := t.TempDir()
	policyPath := filepath.Join(t.TempDir(), "policy.toml")
	if err := os.WriteFile(policyPath, []byte("workspace = "+strconv.Quote(filepath.Dir(workspace))+"\n"+`[policy]

[policy.tools]
"fs.write" = "ask"`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, wiretest.BuildBinary(t), "stdio", "--workspace", workspace, "--config", policyPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); cancel(); _ = cmd.Wait() })
	enc, dec := json.NewEncoder(stdin), json.NewDecoder(stdout)
	send := func(value any) {
		t.Helper()
		if err := enc.Encode(value); err != nil {
			t.Fatal(err)
		}
	}
	receive := func() map[string]json.RawMessage {
		t.Helper()
		var message map[string]json.RawMessage
		if err := dec.Decode(&message); err != nil {
			t.Fatalf("read MCP response: %v", err)
		}
		return message
	}
	send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{
		"protocolVersion": "2025-11-25", "clientInfo": map[string]string{"name": "legacy-policy-test", "version": "1"},
		"capabilities": map[string]any{"elicitation": map[string]any{}},
	}})
	initialize := receive()
	if !bytes.Contains(initialize["result"], []byte(`"protocolVersion":"2025-11-25"`)) {
		t.Fatalf("wrong protocol: %s", initialize["result"])
	}
	send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{
		"name": "fs.write", "arguments": map[string]any{"path": "approved.txt", "content": "fixture"},
	}})
	approval := receive()
	if string(approval["method"]) != `"elicitation/create"` {
		t.Fatalf("missing approval: %+v", approval)
	}
	if _, err := os.Stat(filepath.Join(workspace, "approved.txt")); !os.IsNotExist(err) {
		t.Fatal("write ran before approval")
	}
	send(map[string]any{"jsonrpc": "2.0", "id": approval["id"], "result": map[string]any{
		"action": "accept", "content": map[string]bool{"approved": true},
	}})
	result := receive()
	if string(result["id"]) != "2" || bytes.Contains(result["result"], []byte(`"isError":true`)) {
		t.Fatalf("legacy approval failed: %+v", result)
	}
	if content, err := os.ReadFile(filepath.Join(workspace, "approved.txt")); err != nil || string(content) != "fixture" {
		t.Fatalf("approved write failed: %q %v", content, err)
	}
}

func TestPolicyStartupAndEnvironment(t *testing.T) {
	bin := wiretest.BuildBinary(t)
	for _, scenario := range []string{"missing", "invalid", "environment"} {
		t.Run(scenario, func(t *testing.T) {
			workspace := t.TempDir()
			path := filepath.Join(t.TempDir(), "policy.toml")
			if scenario == "invalid" {
				if err := os.WriteFile(path, []byte(`[policy]
default = "typo"`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			args := []string{"--workspace", workspace, "--config", path}
			if scenario == "environment" {
				args = []string{"--workspace", workspace}
				if err := os.WriteFile(path, []byte("workspace = "+strconv.Quote(filepath.Dir(workspace))+"\n[policy.tools]\n\"fs.read\"=\"allow\"\n\"fs.list\"=\"allow\"\n\"search.text\"=\"allow\""), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.CommandContext(ctx, bin, append([]string{"stdio"}, args...)...)
			cmd.Env = append(os.Environ(), "MINSH_CONFIG="+path)
			lines := append(wiretest.Handshake(), `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
			cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if scenario != "environment" {
				if err == nil || stdout.Len() != 0 || stderr.Len() == 0 {
					t.Fatalf("invalid policy did not fail closed: %v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
				}
				return
			}
			if err != nil {
				t.Fatalf("environment policy: %v stderr=%s", err, stderr.String())
			}
			var found bool
			for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
				var envelope struct {
					ID     int `json:"id"`
					Result struct {
						Tools []mcp.Tool `json:"tools"`
					} `json:"result"`
				}
				if err := json.Unmarshal([]byte(line), &envelope); err != nil {
					t.Fatal(err)
				}
				if envelope.ID == 2 {
					found = true
					if len(envelope.Result.Tools) != 3 {
						t.Fatalf("environment policy was ignored: %s", line)
					}
				}
			}
			if !found {
				t.Fatal("missing tools response")
			}
		})
	}
}

func TestTemporaryExceptionOverStdio(t *testing.T) {
	workspace := t.TempDir()
	temporary, err := os.MkdirTemp(filesystem.SystemTemporaryDirectory(), "minsh-temp-stdio-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(temporary) })
	file := filepath.Join(temporary, "fixture.txt")
	if err := os.WriteFile(file, []byte("temporary fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session, ctx := policySession(t, workspace, `temporary_access = true

[policy]

[policy.tools]
"fs.read" = "allow"
"fs.list" = "allow"
"search.text" = "allow"`, nil)
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "fs.read", Arguments: map[string]any{"path": file}})
	if err != nil || result.IsError {
		t.Fatalf("temporary read failed: %+v %v", result, err)
	}
	for tool, args := range map[string]map[string]any{
		"fs.list": {"path": temporary}, "search.text": {"root": temporary, "pattern": "temporary fixture"},
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("temporary %s failed: %+v %v", tool, result, err)
		}
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "fs.write", Arguments: map[string]any{"path": file, "content": "forbidden"}})
	if err == nil && !result.IsError {
		t.Fatal("temporary exception bypassed the read-only policy")
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "temporary fixture\n" {
		t.Fatal("read-only temporary fixture was modified")
	}
	for _, path := range []string{filesystem.SystemTemporaryDirectory() + "/../outside", filesystem.SystemTemporaryDirectory() + "-lookalike/file"} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "fs.read", Arguments: map[string]any{"path": path}})
		if err == nil && !result.IsError {
			t.Fatalf("boundary bypass accepted: %s", path)
		}
	}
	outside := filepath.VolumeName(file) + string(filepath.Separator)
	if err := os.Symlink(outside, filepath.Join(temporary, "escape")); err == nil {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "fs.list", Arguments: map[string]any{"path": filepath.Join(temporary, "escape")}})
		if err == nil && !result.IsError {
			t.Fatal("temporary symlink escaped its root")
		}
	}
	disabled, disabledCtx := policySession(t, workspace, `temporary_access = false

[policy]

[policy.tools]
"fs.read" = "allow"`, nil)
	result, err = disabled.CallTool(disabledCtx, &mcp.CallToolParams{Name: "fs.read", Arguments: map[string]any{"path": file}})
	if err == nil && !result.IsError {
		t.Fatal("disabled temporary exception was ignored")
	}
}
