package config

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"

	"minsh/client/stdio/internal/filesystem"
)

func DefaultPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".config", "minsh")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return filepath.Join(dir, "minsh.toml"), nil
}

func EnsureDefault(path string) error {
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	temporary := true
	settings := FileConfig{
		Workspace:       resolveWorkspace("~/projects"),
		TemporaryAccess: &temporary,
		Policy:          Policy{Default: Deny, Tools: map[string]Decision{"pdf.info": Allow, "pdf.read_pages": Allow, "image.read": Allow, "fs.read": Allow, "fs.list": Allow, "search.text": Allow}},
		Limits:          filesystem.DefaultReadLimits(),
	}
	var data bytes.Buffer
	if err := toml.NewEncoder(&data).Encode(settings); err != nil {
		return err
	}
	if err := CreateFile(path, data.Bytes()); !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

// CreateFile publishes a complete, private file without replacing an existing policy.
func CreateFile(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".minsh-config-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Link(file.Name(), path)
}
