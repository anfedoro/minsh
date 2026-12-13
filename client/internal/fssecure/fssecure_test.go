package fssecure

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestWritePrivateFileReplacesExistingWithoutGap(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "private.json")
	if err := WritePrivateFile(path, []byte("old")); err != nil {
		t.Fatal(err)
	}
	if err := WritePrivateFile(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new" {
		t.Fatalf("contents = %q, want new", data)
	}
	if runtime.GOOS != "windows" && os.FileMode(mustStat(t, path).Mode().Perm()) != 0600 {
		t.Fatalf("file mode = %o, want 600", mustStat(t, path).Mode().Perm())
	}
}

func TestWritePrivateFileExclusivePreservesExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := WritePrivateFileExclusive(path, []byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := WritePrivateFileExclusive(path, []byte("second")); !os.IsExist(err) {
		t.Fatalf("second exclusive write error = %v, want already exists", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "first" {
		t.Fatalf("existing file changed to %q", data)
	}
	if runtime.GOOS != "windows" && mustStat(t, path).Mode().Perm() != 0600 {
		t.Fatalf("exclusive file mode = %o, want 600", mustStat(t, path).Mode().Perm())
	}
}

func TestPreparePrivateDirRejectsWorldWritableExistingDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode bits are not portable to Windows")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	if err := PreparePrivateDir(dir); err == nil {
		t.Fatal("world-writable directory was accepted")
	}
}

func TestWritePrivateFileRejectsSymlinkDestinationAndParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := WritePrivateFile(link, []byte("changed")); err == nil {
		t.Fatal("symlink destination was accepted")
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "keep" {
		t.Fatalf("target changed through symlink: %q", data)
	}
	parentLink := filepath.Join(dir, "parent-link")
	if err := os.Symlink(dir, parentLink); err != nil {
		t.Fatal(err)
	}
	if err := WritePrivateFile(filepath.Join(parentLink, "new"), []byte("x")); err == nil {
		t.Fatal("symlink parent was accepted")
	}
}

func TestFinalizePrivateTempPreservesDestinationOnFailure(t *testing.T) {
	dir := t.TempDir()
	destination := filepath.Join(dir, "state")
	if err := WritePrivateFile(destination, []byte("old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "bad"), 0700); err != nil {
		t.Fatal(err)
	}
	f, err := CreatePrivateTemp(dir, ".tmp.")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("new")); err != nil {
		t.Fatal(err)
	}
	if err := FinalizePrivateTemp(f, filepath.Join(dir, "bad")); err == nil {
		t.Fatal("directory destination was accepted")
	}
	data, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "old" {
		t.Fatalf("destination changed after failed replacement: %q", data)
	}
}

func mustStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}
