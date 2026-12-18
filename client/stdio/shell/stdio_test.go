package shell

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestStdioBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the real client")
	}
	p, dir, _ := fixture(t)
	pdf, err := os.ReadFile("../tests/integration/testdata/text-and-scan.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "scan.pdf"), pdf, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	exe := filepath.Join(t.TempDir(), "minsh")
	if b, err := exec.CommandContext(ctx, "go", "build", "-o", exe, "../../cmd/minsh-client").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, b)
	}
	t.Run("confirm once", func(t *testing.T) {
		local, _, counter := fixture(t)
		setToolModes(t, local.ConfigPath, `{search="ask"}`)
		cmd := exec.CommandContext(ctx, exe, "--config", local.ConfigPath, "--state-dir", local.StateDir, "stdio")
		prompts := make(chan string, 4)
		answers := make(chan bool, 2)
		answers <- false
		answers <- true
		options := &mcp.ClientOptions{ElicitationHandler: func(ctx context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			prompts <- r.Params.Message
			select {
			case ok := <-answers:
				return &mcp.ElicitResult{Action: "accept", Content: object{"confirmed": ok}}, nil
			default:
				return &mcp.ElicitResult{Action: "cancel"}, nil
			}
		}}
		session, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, options).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		for _, allowed := range []bool{false, true} {
			r, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "minsh", Arguments: object{"command": "/demo.host/sample.mcp/bin/search --query private-input"}})
			if err != nil || r.IsError == allowed || len(prompts) != 1 {
				t.Fatal(err, show(r), len(prompts))
			}
			if message := <-prompts; !strings.Contains(message, "sample.mcp/bin/search") || strings.Contains(message, "private-input") {
				t.Fatal(message)
			}
		}
		if data, err := os.ReadFile(counter); err != nil || strings.Count(string(data), "\n") != 1 {
			t.Fatal(err, string(data))
		}
	})
	t.Run("local Ask", func(t *testing.T) {
		local, _, counter := fixture(t)
		setToolModes(t, local.ConfigPath, `{search="ask"}`)
		cmd := exec.CommandContext(ctx, exe, "--config", local.ConfigPath, "--state-dir", local.StateDir, "stdio")
		session, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		for _, prefix := range []string{"", "nohup "} {
			r, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "minsh", Arguments: object{"command": prefix + "/demo.host/sample.mcp/bin/search --query test"}})
			if err != nil || !r.IsError || !strings.Contains(show(r), "confirmation required") {
				t.Fatal(err, show(r))
			}
		}
		if _, err := os.Stat(counter); !os.IsNotExist(err) {
			t.Fatal("provider received a call", err)
		}
	})
	cmd := exec.CommandContext(ctx, exe, "--config", p.ConfigPath, "--state-dir", p.StateDir, "stdio")
	cmd.Stderr = os.Stderr
	session, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "minsh" {
		t.Fatalf("tools %v %v", tools, err)
	}
	for _, line := range []string{
		"ls /", "ls / --json", "ls /demo.host/docs | head -1 --json", "find /demo.host/docs -name '*.pdf'",
		"/demo.host/sample.mcp/bin/search --help",
		`echo '{"query":"Router"}' | /demo.host/sample.mcp/bin/search | jq '.results[].name' | sort | uniq`,
		"cat /demo.host/docs/scan.pdf --json",
		"cat /demo.host/docs/scan.pdf --pages 1 --format text --json",
		"cat /demo.host/docs/scan.pdf --pages 2 --json",
		`echo '{"pages":[2],"format":"image"}' | cat /demo.host/docs/scan.pdf`,
		"cat /demo.host/docs/scan.pdf --pages 2 --format image",
		"cat /demo.host/docs/scan.pdf --pages 2 --format png",
	} {
		r, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "minsh", Arguments: object{"command": line}})
		if err != nil {
			t.Fatal(line, err)
		}
		if r.IsError {
			t.Fatal(line, show(r))
		}
		if line == "ls /" && r.StructuredContent != nil {
			t.Fatal("duplicate response")
		}
		if strings.HasSuffix(line, "--json") && len(r.Content) > 0 {
			if item, ok := r.Content[0].(*mcp.TextContent); ok {
				var decoded map[string]any
				if json.Unmarshal([]byte(item.Text), &decoded) != nil || decoded == nil || r.StructuredContent == nil {
					t.Fatal(line, "invalid JSON fallback")
				}
			}
		}
		if strings.Contains(line, "scan.pdf") {
			metadata, ok := r.StructuredContent.(map[string]any)
			if !ok || metadata["page_count"] != float64(2) {
				t.Fatal(line, "missing or wrong document page count")
			}
		}
		if strings.Contains(line, "image") || strings.HasSuffix(line, " png") {
			if len(r.Content) != 1 {
				t.Fatal(line, "expected exactly one image")
			}
			img, ok := r.Content[0].(*mcp.ImageContent)
			if !ok || img.MIMEType != "image/png" {
				t.Fatal(line, "invalid image")
			}
			page, err := png.Decode(bytes.NewReader(img.Data))
			if err != nil || page.Bounds().Dx() != 512 || page.Bounds().Dy() != 1024 {
				t.Fatal(line, "invalid scan dimensions or PNG", err)
			}
			for y := range page.Bounds().Dy() {
				for x := range page.Bounds().Dx() {
					r, g, b, a := page.At(x, y).RGBA()
					if r != 65535 || g != 0 || b != 0 || a != 65535 {
						t.Fatalf("expected opaque red at (%d,%d), got %d,%d,%d,%d", x, y, r, g, b, a)
					}
				}
			}
		}
	}
}

func TestOutputModeProjection(t *testing.T) {
	for _, line := range []string{"cat /x | --json", "grep /x '--json'", "grep /x word\\ --json", "ls /"} {
		if raw, flag := outputMode(line); flag || raw != line {
			t.Fatal(line)
		}
	}
	raw := text("value", object{"start_line": 1, "end_line": 2, "truncated": true, "next_offset_bytes": 5})
	plain := publicResult(raw, false)
	if plain.StructuredContent != nil || len(plain.Content) != 2 || !strings.Contains(plain.Content[1].(*mcp.TextContent).Text, "next_offset_bytes") {
		t.Fatal(plain)
	}
	if publicResult(raw, true).StructuredContent.(object)["text"] != "value" || len(raw.Content) != 1 || raw.StructuredContent.(object)["text"] != nil {
		t.Fatal("changed original response")
	}
}
