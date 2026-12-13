package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"minsh/client/stdio/internal/config"
	"minsh/client/stdio/internal/filesystem"
	"minsh/client/stdio/internal/models"
)

func TestTemporaryRootOperationsAndPolicy(t *testing.T) {
	temporary, err := os.MkdirTemp(filesystem.SystemTemporaryDirectory(), "minsh-temp-boundary-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(temporary) })
	cfg := config.NewMinshConfig(t.TempDir())
	srv, err := newFixtureServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()
	path := filepath.Join(temporary, "fixture.txt")
	created, err := srv.invoke(ctx, "fs.write", map[string]any{"path": path, "content": "original\n"})
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	written := created.(*models.WriteResult)
	if written.Path != filepath.ToSlash(canonical) {
		t.Fatalf("write path=%s", written.Path)
	}
	read, err := srv.invoke(ctx, "fs.read", map[string]any{"path": written.Path})
	if err != nil || read.(*models.ReadResult).Content != "original\n" {
		t.Fatalf("temp read=%+v %v", read, err)
	}
	listing, err := srv.invoke(ctx, "fs.list", map[string]any{"path": temporary})
	if err != nil || len(listing.(*models.ListResult).Entries) != 1 {
		t.Fatalf("temp list=%+v %v", listing, err)
	}
	search, err := srv.invoke(ctx, "search.text", map[string]any{"root": temporary, "pattern": "original"})
	if err != nil || len(search.(*models.SearchResult).Matches) != 1 || search.(*models.SearchResult).Matches[0].Path != written.Path {
		t.Fatalf("temp search=%+v %v", search, err)
	}
	_, err = srv.invoke(ctx, "fs.apply_edit", map[string]any{"path": path, "expected_sha256": written.AfterSHA256, "old_text": "original", "new_text": "changed"})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{temporary + "/../../outside", temporary + `\..\outside`, filesystem.SystemTemporaryDirectory() + "-lookalike/file"} {
		if _, err := srv.invoke(ctx, "fs.read", map[string]any{"path": bad}); err == nil {
			t.Fatalf("invalid root path accepted: %s", bad)
		}
	}
	var caps struct {
		Temporary struct {
			Enabled bool   `json:"enabled"`
			Root    string `json:"root"`
		} `json:"temporary_directory"`
	}
	if err := json.Unmarshal(srv.capabilities, &caps); err != nil {
		t.Fatal(err)
	}
	if !caps.Temporary.Enabled || caps.Temporary.Root != filepath.ToSlash(srv.temporary.Root()) {
		t.Fatalf("incorrect temp capability: %s", srv.capabilities)
	}
}

func TestTemporaryAccessCanBeDisabledAndCannotOverridePolicy(t *testing.T) {
	path := filepath.Join(filesystem.SystemTemporaryDirectory(), "minsh-test-file-not-opened")
	for _, enabled := range []bool{false, true} {
		cfg := config.NewMinshConfig(t.TempDir())
		cfg.TemporaryAccess = enabled
		cfg.Policy = config.Policy{Tools: map[string]config.Decision{"fs.read": config.Allow}}
		srv, err := newFixtureServer(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		selected, _ := srv.filesystemForPath(srv.fixedProject, path)
		if (selected == srv.temporary) != enabled {
			t.Fatal("temporary_access selection disagrees with configuration")
		}
		if _, err := srv.invoke(context.Background(), "fs.write", map[string]any{"path": path, "content": "forbidden"}); err == nil {
			t.Fatal("temporary access overrode tool policy")
		}
		if !enabled {
			_, err := srv.invoke(context.Background(), "fs.read", map[string]any{"path": path})
			if err == nil || !strings.Contains(err.Error(), "absolute paths") {
				t.Fatalf("disabled temporary root accepted: %v", err)
			}
		}
	}
}
