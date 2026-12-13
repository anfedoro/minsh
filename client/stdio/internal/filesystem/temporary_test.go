package filesystem

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestRelativeToRootRejectsTraversalAndPrefixLookalikes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "allowed")
	for _, relative := range []string{"file.txt", "nested/file.txt", "."} {
		path := filepath.Join(root, filepath.FromSlash(relative))
		if _, ok := RelativeToRoot(root, path); !ok {
			t.Errorf("allowed path rejected: %q", path)
		}
	}
	for _, path := range []string{
		root + "-other/file.txt", root + "/../outside", root + `\..\outside`, root + "/nested/../../outside",
		"relative/file.txt", root + "/null\x00file",
	} {
		if _, ok := RelativeToRoot(root, path); ok {
			t.Errorf("unsafe path accepted: %q", path)
		}
	}
	if err := ValidateTemporaryDirectory(filepath.VolumeName(root) + string(filepath.Separator)); err == nil {
		t.Fatal("whole-volume temporary access was accepted")
	}
}

func TestUnixTemporaryExceptionIgnoresTMPDIR(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix temporary-directory rule")
	}
	t.Setenv("TMPDIR", t.TempDir())
	if got := SystemTemporaryDirectory(); got != "/tmp" {
		t.Fatalf("TMPDIR broadened temporary access: %q", got)
	}
}
