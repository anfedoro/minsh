package shell

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"minsh/client/internal/onboarding"
	"minsh/client/internal/paths"
)

func TestClientPlatform(t *testing.T) {
	// macOS can expose the temporary directory through /var -> /private/var.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	share := filepath.Join(dir, "shared files")
	if err := os.MkdirAll(filepath.Join(share, "folder"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"folder/a.txt", "folder/b.txt", ".env"} {
		if err := os.WriteFile(filepath.Join(share, name), []byte("hello"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p := paths.New(filepath.Join(dir, "state"))
	p.ConfigPath = filepath.Join(dir, "profile", "config.toml")
	options := onboarding.InitOptions{Endpoint: "http://localhost:3600", DeviceName: "demo", NonInteractive: true, Share: share}
	if err := onboarding.Initialize(p.ConfigPath, p.StateDir, options, nil, io.Discard); err != nil {
		t.Fatal(err)
	}
	e, err := Open(p, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if other, err := Open(p, "test"); err == nil {
		other.Close()
		t.Fatal("second writer opened job store")
	}
	const base = "/demo.host/workspace/"
	for cmd, want := range map[string]string{
		"ls " + base:                    "folder",
		"cat " + base + "folder/a.txt":  "hello",
		"grep " + base + "folder hello": "a.txt",
	} {
		r := e.Execute(t.Context(), "local", cmd)
		if r.IsError || !strings.Contains(show(r), want) {
			t.Errorf("%s: %s", cmd, show(r))
		}
	}
	if err := os.Link(filepath.Join(share, ".env"), filepath.Join(share, "alias")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".env", "alias"} {
		if !e.Execute(t.Context(), "local", "cat "+base+name).IsError {
			t.Error("expected denial", name)
		}
	}
}
