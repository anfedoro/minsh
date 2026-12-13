package filesystem

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"minsh/client/stdio/internal/models"
)

func TestReadBudgetsAndCancellation(t *testing.T) {
	svc, root := newTestService(t)
	writeFile(t, filepath.Join(root, "large.txt"), strings.Repeat("x", 2048))
	svc.limits.MaxFileBytes = 1024
	if _, err := svc.Read(&models.ReadRequest{Path: "large.txt", MaxBytes: 10}); err == nil {
		t.Fatal("oversize input was read despite the input budget")
	}
	result, err := svc.Search(&models.SearchRequest{Root: ".", Pattern: "x", MaxResults: 1})
	if err != nil || !result.Truncated || len(result.Matches) != 0 {
		t.Fatalf("oversize search result = %+v, %v", result, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.ReadWithContext(ctx, &models.ReadRequest{Path: "large.txt", MaxBytes: 10}); !errors.Is(err, context.Canceled) {
		t.Fatalf("read cancellation = %v", err)
	}
	if _, err := svc.ListWithContext(ctx, &models.ListRequest{Limit: 10}); !errors.Is(err, context.Canceled) {
		t.Fatalf("list cancellation = %v", err)
	}
	if _, err := svc.SearchWithContext(ctx, &models.SearchRequest{Root: ".", Pattern: "x", MaxResults: 1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("search cancellation = %v", err)
	}
}

func TestSearchOutputAndScanBudgets(t *testing.T) {
	svc, root := newTestService(t)
	writeFile(t, filepath.Join(root, "a.txt"), strings.Repeat("x", 2048))
	svc.limits.MaxSearchOutputBytes = 128
	result, err := svc.Search(&models.SearchRequest{Root: ".", Pattern: "x", MaxResults: 10})
	if err != nil || !result.Truncated || len(result.Matches) != 0 {
		t.Fatalf("output cap result = %+v, %v", result, err)
	}
	writeFile(t, filepath.Join(root, "a.txt"), "needle\n")
	writeFile(t, filepath.Join(root, "b.txt"), "needle\n")
	svc.limits.MaxSearchOutputBytes = 1024
	svc.limits.MaxSearchBytes = 7
	result, err = svc.Search(&models.SearchRequest{Root: ".", Pattern: "needle", MaxResults: 10})
	if err != nil || !result.Truncated || len(result.Matches) != 1 || result.Matches[0].Path != "a.txt" {
		t.Fatalf("scan cap result = %+v, %v", result, err)
	}
}

func TestListDoesNotResolveSiblingSymlinks(t *testing.T) {
	svc, root := newTestService(t)
	outside := filepath.Join(t.TempDir(), "secret")
	writeFile(t, outside, "outside")
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	listing, err := svc.List(&models.ListRequest{Limit: 10})
	if err != nil || len(listing.Entries) != 1 || listing.Entries[0].Type != "symlink" {
		t.Fatalf("listing = %+v, %v", listing, err)
	}
	if _, err := svc.Read(&models.ReadRequest{Path: "link", MaxBytes: 10}); err == nil {
		t.Fatal("external sibling symlink was readable")
	}
	svc.limits.MaxDirectoryEntries = 1
	writeFile(t, filepath.Join(root, "second"), "data")
	if _, err := svc.List(&models.ListRequest{Limit: 10}); err == nil {
		t.Fatal("directory enumeration budget was ignored")
	}
}

func TestReadHandlesCRLFAcrossFormerChunkBoundary(t *testing.T) {
	svc, root := newTestService(t)
	writeFile(t, filepath.Join(root, "crlf.txt"), strings.Repeat("x", chunkSize-1)+"\r\nnext\r\n")
	result, err := svc.Read(&models.ReadRequest{Path: "crlf.txt", OffsetLines: 1, LimitLines: ptrInt(1), MaxBytes: 10})
	if err != nil || result.Content != "next\r\n" || result.StartLine != 2 || result.EndLine != 2 {
		t.Fatalf("CRLF read = %+v, %v", result, err)
	}
}

func TestOversizeMutationFailsBeforeChangingFile(t *testing.T) {
	svc, root := newTestService(t)
	svc.limits.MaxFileBytes = 64
	if _, err := svc.Write(&models.WriteRequest{Path: "too-large", Content: strings.Repeat("x", 65)}); err == nil {
		t.Fatal("oversize write accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "too-large")); !os.IsNotExist(err) {
		t.Fatal("oversize write created a target")
	}
	path := filepath.Join(root, "edit")
	writeFile(t, path, strings.Repeat("x", 32))
	expected := sha256File(t, path)
	if _, err := svc.ApplyEdit(&models.ApplyEditRequest{Path: "edit", ExpectedSHA256: expected, OldText: "x", NewText: strings.Repeat("y", 64), ReplaceAll: true}); err == nil {
		t.Fatal("oversize edit accepted")
	}
	if sha256File(t, path) != expected {
		t.Fatal("oversize edit changed the target")
	}
}
