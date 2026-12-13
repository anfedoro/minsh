package integration

import (
	"bytes"
	"encoding/json"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"minsh/client/stdio/internal/models"
)

func TestPDFOverStdio(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "project")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join("testdata", "text-and-scan.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string][]byte{"doc.pdf": data, "invalid.pdf": []byte("invalid")} {
		if err := os.WriteFile(filepath.Join(dir, name), contents, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "outside.pdf"), data, 0600); err != nil {
		t.Fatal(err)
	}
	session, ctx := policySession(t, dir, "temporary_access=false\n[policy.tools]\n'pdf.info'='allow'\n'pdf.read_pages'='allow'", nil)
	call := func(name string, args map[string]any, out any) *mcp.CallToolResult {
		t.Helper()
		if _, ok := args["path"]; !ok {
			args["path"] = "doc.pdf"
		}
		r, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		if out == nil {
			if !r.IsError {
				t.Fatalf("%s accepted %v", name, args)
			}
			return r
		}
		if r.IsError {
			t.Fatalf("%s: %s", name, r.Content[0].(*mcp.TextContent).Text)
		}
		b, err := json.Marshal(r.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(b, out); err != nil {
			t.Fatal(err)
		}
		return r
	}
	var first, second models.PDFInfo
	call("pdf.info", map[string]any{"limit": 1}, &first)
	if first.PageCount != 2 || first.NextPage != 2 || len(first.Pages) != 1 || first.Pages[0] != (models.PDFPageSize{Page: 1, Width: 300, Height: 150}) {
		t.Fatalf("first info: %+v", first)
	}
	call("pdf.info", map[string]any{"start_page": first.NextPage}, &second)
	if second.NextPage != 0 || len(second.Pages) != 1 || second.Pages[0] != (models.PDFPageSize{Page: 2, Width: 150, Height: 300}) {
		t.Fatalf("second info: %+v", second)
	}

	var text, tail models.PDFPages
	call("pdf.read_pages", map[string]any{"pages": []int{2, 1}}, &text)
	if text.Format != "text" || len(text.Pages) != 2 || text.Pages[0].Page != 2 || text.Pages[0].Text == nil || *text.Pages[0].Text != "" || text.Pages[1].Text == nil || text.Pages[1].NextOffset != 2048 {
		t.Fatalf("text pages: %+v", text)
	}
	call("pdf.read_pages", map[string]any{"pages": []int{1}, "offset_chars": text.Pages[1].NextOffset}, &tail)
	if len(tail.Pages) != 1 || tail.Pages[0].NextOffset != 0 || tail.Pages[0].Text == nil || *text.Pages[1].Text+*tail.Pages[0].Text != "Hello PDF "+strings.Repeat("1234567890", 210)+" END" {
		t.Fatalf("text continuation differs: %+v", tail)
	}

	var preview models.PDFPages
	result := call("pdf.read_pages", map[string]any{"pages": []int{2, 1}, "format": "image", "max_side": 128}, &preview)
	if len(result.Content) != 2 || len(preview.Pages) != 2 || preview.Pages[0].Page != 2 || preview.Pages[0].Width != 64 || preview.Pages[0].Height != 128 {
		t.Fatalf("image metadata: %+v", preview)
	}
	block, ok := result.Content[0].(*mcp.ImageContent)
	if !ok || block.MIMEType != "image/png" {
		t.Fatal("missing PNG")
	}
	scan, err := png.Decode(bytes.NewReader(block.Data))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ := scan.At(32, 64).RGBA()
	if scan.Bounds().Dx() != 64 || scan.Bounds().Dy() != 128 || r != 65535 || g != 0 || b != 0 {
		t.Fatal("wrong scan dimensions or pixels")
	}
	call("pdf.info", map[string]any{"path": "invalid.pdf"}, nil)
	call("pdf.info", map[string]any{"path": "../outside.pdf"}, nil)
	call("pdf.info", map[string]any{"start_page": 3}, nil)
	call("pdf.read_pages", map[string]any{"pages": []int{1, 3}}, nil)
	call("pdf.read_pages", map[string]any{"pages": []int{1, 2}, "offset_chars": 100}, nil)
	call("pdf.read_pages", map[string]any{"pages": []int{1}, "format": "image", "max_side": 2049}, nil)
}
