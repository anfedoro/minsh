package integration

import (
	"bytes"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestNativeImageOverStdio(t *testing.T) {
	dir := t.TempDir()
	src := image.NewNRGBA(image.Rect(0, 0, 640, 480))
	_, _ = rand.New(rand.NewSource(1)).Read(src.Pix)
	var large, small, photo bytes.Buffer
	if err := png.Encode(&large, src); err != nil {
		t.Fatal(err)
	}
	crop := src.SubImage(image.Rect(0, 0, 80, 60))
	if err := png.Encode(&small, crop); err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(&photo, crop, nil); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"small.png": small.Bytes(), "photo.jpg": photo.Bytes(), "photo.jpeg": photo.Bytes(), "large.png": large.Bytes(), "fake.jpg": []byte("%PDF-1.4")} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	session, ctx := policySession(t, dir, "temporary_access=false\n[policy.tools]\n\"image.read\"=\"allow\"", nil)
	for _, tc := range []struct {
		name     string
		args     map[string]any
		mime     string
		w, h     int
		original []byte
	}{
		{"native PNG", map[string]any{"path": "small.png"}, "image/png", 80, 60, small.Bytes()},
		{"native JPEG", map[string]any{"path": "photo.jpeg", "max_side": 100}, "image/jpeg", 80, 60, photo.Bytes()},
		{"converted full size", map[string]any{"path": "photo.jpg", "format": "png"}, "image/png", 80, 60, nil},
		{"JPEG preview", map[string]any{"path": "photo.jpg", "max_side": 40}, "image/jpeg", 40, 30, nil},
		{"large PNG preview", map[string]any{"path": "large.png", "max_side": 128}, "image/png", 128, 96, nil},
		{"too large", map[string]any{"path": "large.png"}, "", 0, 0, nil},
		{"unsupported", map[string]any{"path": "fake.jpg"}, "", 0, 0, nil},
		{"invalid resolution", map[string]any{"path": "small.png", "max_side": 0}, "", 0, 0, nil},
		{"outside", map[string]any{"path": "../small.png"}, "", 0, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "image.read", Arguments: tc.args})
			if err != nil || r.IsError != (tc.mime == "") {
				t.Fatalf("image call: %v %+v", err, r)
			}
			if r.IsError {
				return
			}
			if len(r.Content) != 1 {
				t.Fatal("expected one native content block")
			}
			img, ok := r.Content[0].(*mcp.ImageContent)
			if !ok || img.MIMEType != tc.mime {
				t.Fatal("wrong image type")
			}
			c, _, err := image.DecodeConfig(bytes.NewReader(img.Data))
			if err != nil || c.Width != tc.w || c.Height != tc.h {
				t.Fatalf("encoded dimensions: %+v %v", c, err)
			}
			if tc.original != nil && !bytes.Equal(tc.original, img.Data) {
				t.Fatal("original bytes changed")
			}
			meta, err := json.Marshal(r.StructuredContent)
			want, _ := json.Marshal(map[string]any{"width": tc.w, "height": tc.h, "mime_type": tc.mime})
			if err != nil || !bytes.Equal(meta, want) {
				t.Fatalf("metadata %s, want %s", meta, want)
			}
		})
	}
}
