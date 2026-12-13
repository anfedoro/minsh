//go:build linux

package filesystem

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"minsh/client/stdio/internal/models"
)

func TestRootedReadsRejectConcurrentSymlinkReplacement(t *testing.T) {
	for _, parent := range []bool{false, true} {
		name := "file"
		if parent {
			name = "parent"
		}
		t.Run(name, func(t *testing.T) {
			svc, root := newTestService(t)
			outside := t.TempDir()
			writeFile(t, filepath.Join(outside, "secret"), "OUTSIDE_FIXTURE")
			live, swap := filepath.Join(root, "live"), filepath.Join(root, "swap")
			requestPath := "live"
			target := filepath.Join(outside, "secret")
			if parent {
				if err := os.Mkdir(live, 0o755); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(live, "secret"), "INSIDE_FIXTURE")
				requestPath, target = "live/secret", outside
			} else {
				writeFile(t, live, "INSIDE_FIXTURE")
			}
			if err := os.Symlink(target, swap); err != nil {
				t.Fatal(err)
			}
			if err := unix.Renameat2(unix.AT_FDCWD, live, unix.AT_FDCWD, swap, unix.RENAME_EXCHANGE); err != nil {
				t.Skipf("atomic exchange unavailable: %v", err)
			}
			var stop atomic.Bool
			var swaps atomic.Int64
			done := make(chan struct{})
			go func() {
				defer close(done)
				for !stop.Load() {
					if err := unix.Renameat2(unix.AT_FDCWD, live, unix.AT_FDCWD, swap, unix.RENAME_EXCHANGE); err != nil {
						return
					}
					swaps.Add(1)
				}
			}()
			defer func() { stop.Store(true); <-done }()
			direct, err := New(root, Options{NoLinks: true})
			if err != nil {
				t.Fatal(err)
			}
			defer direct.Close()
			workers := make(chan struct{}, SearchWidth-1)
			var scanner TextScanner
			for i := 0; i < 300; i++ {
				names := []string{requestPath, requestPath, requestPath}
				for _, item := range scanner.Scan(t.Context(), direct, names, []byte("FIXTURE"), workers) {
					if item.Err == nil && string(item.Data) != "INSIDE_FIXTURE" {
						t.Fatal("batch read escaped workspace")
					}
				}
				result, err := svc.Read(&models.ReadRequest{Path: requestPath, MaxBytes: 100})
				if err == nil && result.Content != "INSIDE_FIXTURE" {
					t.Fatalf("read escaped workspace: %+v", result)
				}
				search, err := svc.Search(&models.SearchRequest{Root: ".", Pattern: "OUTSIDE", MaxResults: 10})
				if err == nil && len(search.Matches) > 0 {
					t.Fatalf("search escaped workspace: %+v", search)
				}
			}
			if swaps.Load() == 0 {
				t.Fatal("replacement worker never ran")
			}
		})
	}
}

func TestSpecialFilesCannotBlockReadOrSearch(t *testing.T) {
	svc, root := newTestService(t)
	if err := unix.Mkfifo(filepath.Join(root, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		if _, err := svc.ReadWithContext(ctx, &models.ReadRequest{Path: "pipe", MaxBytes: 10}); err == nil {
			done <- os.ErrInvalid
			return
		}
		_, err := svc.SearchWithContext(ctx, &models.SearchRequest{Root: ".", Pattern: "x", MaxResults: 1})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("special file blocked a filesystem operation")
	}
}

func TestRootedMutationsRejectConcurrentParentReplacement(t *testing.T) {
	svc, root := newTestService(t)
	live, swap := filepath.Join(root, "live"), filepath.Join(root, "swap")
	if err := os.Mkdir(live, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	writeFile(t, filepath.Join(live, "existing"), "original")
	writeFile(t, filepath.Join(outside, "existing"), "original")
	expected := sha256File(t, filepath.Join(live, "existing"))
	if err := os.Symlink(outside, swap); err != nil {
		t.Fatal(err)
	}
	if err := unix.Renameat2(unix.AT_FDCWD, live, unix.AT_FDCWD, swap, unix.RENAME_EXCHANGE); err != nil {
		t.Skipf("atomic exchange unavailable: %v", err)
	}
	var stop atomic.Bool
	var swaps atomic.Int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stop.Load() {
			if err := unix.Renameat2(unix.AT_FDCWD, live, unix.AT_FDCWD, swap, unix.RENAME_EXCHANGE); err != nil {
				return
			}
			swaps.Add(1)
		}
	}()
	defer func() { stop.Store(true); <-done }()
	for i := 0; i < 150; i++ {
		_, _ = svc.Write(&models.WriteRequest{Path: "live/created-" + strconv.Itoa(i), Content: "created", CreateParents: true})
		_, _ = svc.ApplyEdit(&models.ApplyEditRequest{Path: "live/existing", ExpectedSHA256: expected, OldText: "original", NewText: "modified"})
	}
	stop.Store(true)
	<-done
	if swaps.Load() == 0 {
		t.Fatal("replacement worker never ran")
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 1 || entries[0].Name() != "existing" {
		t.Fatalf("write escaped workspace: %v %v", entries, err)
	}
	if data, err := os.ReadFile(filepath.Join(outside, "existing")); err != nil || string(data) != "original" {
		t.Fatalf("edit escaped workspace: %q %v", data, err)
	}
}
