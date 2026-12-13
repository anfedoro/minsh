package stdio

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"minsh/client/stdio/internal/config"
)

func TestConfigureCreatesLoadableReadOnlyDefaults(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(t.TempDir(), "policy.toml")
	var output bytes.Buffer
	if err := configure(strings.NewReader(strings.Repeat("\n", 11)+"yes\n"), &output, path, workspace); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workspace != workspace || !cfg.TemporaryAccess || cfg.Policy.DecisionFor("fs.read") != config.Allow || cfg.Policy.DecisionFor("proc.run") != config.Deny || cfg.Policy.DecisionFor("fs.write") != config.Deny {
		t.Fatalf("unexpected configuration: %+v", cfg)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("configuration permissions: %v", info.Mode())
	}
	if !strings.Contains(output.String(), "Configuration preview:") {
		t.Fatal("configuration was not shown before saving")
	}
}

func TestConfigureRetriesInvalidAnswersAndPreservesChoices(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(t.TempDir(), "policy.toml")
	answers := []string{"missing-workspace", workspace, "invalid", "no", "invalid", "ask", "allow", "deny", "ask", "deny", "deny", "allow", "ask", "allow", "yes", ""}
	var output bytes.Buffer
	if err := configure(strings.NewReader(strings.Join(answers, "\n")), &output, path, workspace); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TemporaryAccess || cfg.Policy.DecisionFor("fs.read") != config.Ask || cfg.Policy.DecisionFor("search.text") != config.Deny || cfg.Policy.DecisionFor("fs.write") != config.Ask {
		t.Fatalf("choices were lost: %+v", cfg)
	}
	if strings.Count(output.String(), "Invalid answer") != 3 {
		t.Fatalf("missing validation: %s", output.String())
	}
}

func TestConfigureDoesNotWriteOnCancellationOrIncompleteInput(t *testing.T) {
	for _, input := range []string{"", "\n", strings.Repeat("\n", 11), strings.Repeat("\n", 11) + "no\n", strings.Repeat("x", 20*1024)} {
		path := filepath.Join(t.TempDir(), "policy.toml")
		_ = configure(strings.NewReader(input), &bytes.Buffer{}, path, t.TempDir())
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("cancelled configuration created a file: %v", err)
		}
	}
}

func TestConfigureNeverOverwritesExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.toml")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := configure(strings.NewReader("yes\n"), &bytes.Buffer{}, path, t.TempDir()); err == nil {
		t.Fatal("existing file was accepted")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "original" {
		t.Fatalf("existing file changed: %q, %v", data, err)
	}
}
