//go:build linux || darwin

package filesystem

import (
	"os"
	"path/filepath"
	"testing"
)

func TestScanRootRechecksParentsAndFiles(t *testing.T) {
	svc, root := newTestService(t)
	svc.noLinks = true
	live := filepath.Join(root, "dir")
	if err := os.Mkdir(live, 0700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(live, "file"), "first")
	handle, err := svc.anchor.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	check := func(want string) {
		t.Helper()
		data, logical, err := svc.readInto(t.Context(), "dir/file", 64, nil, handle)
		if want == "" {
			if err == nil || len(data) != 0 {
				t.Fatal("returned data from a denied path")
			}
		} else if err != nil || logical != "dir/file" || string(data) != want {
			t.Fatal("unexpected read", logical, err)
		}
	}
	check("first")
	moved := filepath.Join(root, "moved")
	if err := os.Rename(live, moved); err != nil {
		t.Fatal(err)
	}
	check("")
	if err := os.Symlink(moved, live); err != nil {
		t.Fatal(err)
	}
	check("")
	if err := os.Remove(live); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(live, 0700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(live, "file"), "second")
	check("second")
	if err := os.Link(filepath.Join(live, "file"), filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	check("")
}

func TestScanRootRechecksReadPermission(t *testing.T) {
	svc, root := newTestService(t)
	svc.noLinks = true
	writeFile(t, filepath.Join(root, "file"), "text")
	handle, err := svc.anchor.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	if err := os.Chmod(root, 0100); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(root, 0700)
	if f, err := svc.anchor.Open("."); err == nil {
		f.Close()
		t.Skip("process can still read the directory")
	}
	if data, _, err := svc.readInto(t.Context(), "file", 64, nil, handle); err == nil || len(data) != 0 {
		t.Fatal("borrowed root ignored revoked read permission")
	}
}
