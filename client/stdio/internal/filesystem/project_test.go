package filesystem

import (
	"os"
	"path/filepath"
	"testing"

	"minsh/client/stdio/internal/models"
)

func TestOpenProjectPinsOneDirectory(t *testing.T) {
	root := t.TempDir()
	area, err := New(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer area.Close()
	projectPath := filepath.Join(root, "group", "project")
	if err := os.MkdirAll(projectPath, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectPath, "sample"), []byte("inside"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"group/project", projectPath} {
		project, err := area.OpenProject(path)
		if err != nil {
			t.Fatal(err)
		}
		res, err := project.Read(&models.ReadRequest{Path: "sample", MaxBytes: 128})
		project.Close()
		if err != nil || res.Content != "inside" {
			t.Fatalf("project read: %+v %v", res, err)
		}
	}
	invalid := []string{"", ".", root, "../other", "group/../group/project", projectPath + "-missing", t.TempDir(), "group/project/sample"}
	if err := os.Symlink(root, filepath.Join(root, "alias")); err == nil {
		invalid = append(invalid, "alias", "alias/group/project")
	}
	for _, path := range invalid {
		if project, err := area.OpenProject(path); err == nil {
			project.Close()
			t.Fatalf("accepted project %q", path)
		}
	}
}
