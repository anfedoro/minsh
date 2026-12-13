package stdio

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"minsh/client/stdio/internal/config"
	"minsh/client/stdio/internal/filesystem"
)

// configure is an operator-only mode. It never starts the MCP transport.
func configure(input io.Reader, output io.Writer, path, workspace string) error {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 1024), 16*1024)
	ask := func(prompt, fallback string, valid func(string) bool) (string, error) {
		for {
			if _, err := fmt.Fprintf(output, "%s [%s]: ", prompt, fallback); err != nil {
				return "", err
			}
			if !scanner.Scan() {
				if err := scanner.Err(); err != nil {
					return "", err
				}
				return "", fmt.Errorf("configuration cancelled: input ended before confirmation")
			}
			answer := strings.TrimSpace(scanner.Text())
			if answer == "" {
				answer = fallback
			}
			if valid(answer) {
				return answer, nil
			}
			if _, err := fmt.Fprintln(output, "Invalid answer; please try again."); err != nil {
				return "", err
			}
		}
	}
	yesNo := func(s string) bool { return s == "yes" || s == "no" }
	var err error
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("configuration already exists: %s; choose a new file", path)
	} else if !os.IsNotExist(err) {
		return err
	}
	workspace, err = ask("Upper workspace directory containing the projects", workspace, func(s string) bool {
		info, err := os.Stat(s)
		return err == nil && info.IsDir()
	})
	if err != nil {
		return err
	}
	workspace, err = filepath.Abs(workspace)
	if err != nil {
		return err
	}
	workspace, err = filepath.EvalSymlinks(workspace)
	if err != nil {
		return err
	}
	temp, err := ask("Allow access to the entire system temporary directory? yes/no", "yes", yesNo)
	if err != nil {
		return err
	}
	temporary := temp == "yes"
	settings := config.FileConfig{
		Workspace: workspace, TemporaryAccess: &temporary,
		Policy: config.Policy{Default: config.Deny, Tools: map[string]config.Decision{}},
		Limits: filesystem.DefaultReadLimits(),
	}
	for _, tool := range []string{"fs.read", "fs.list", "search.text", "fs.write", "fs.apply_edit", "proc.run", "image.read", "pdf.info", "pdf.read_pages"} {
		fallback := "deny"
		if tool == "pdf.info" || tool == "pdf.read_pages" || tool == "image.read" || tool == "fs.read" || tool == "fs.list" || tool == "search.text" {
			fallback = "allow"
		}
		decision, err := ask(tool+" policy: allow/deny/ask", fallback, func(s string) bool {
			return s == "allow" || s == "deny" || s == "ask"
		})
		if err != nil {
			return err
		}
		settings.Policy.Tools[tool] = config.Decision(decision)
	}
	var data bytes.Buffer
	if err := toml.NewEncoder(&data).Encode(settings); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(output, "\nConfiguration preview:\n%s\nAsk requires a client with form approval support.\n", data.Bytes()); err != nil {
		return err
	}
	confirmation, err := ask("Save configuration? yes/no", "no", yesNo)
	if err != nil {
		return err
	}
	if confirmation != "yes" {
		_, err := fmt.Fprintln(output, "Configuration cancelled; no file was written.")
		return err
	}
	if err := config.CreateFile(path, data.Bytes()); err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "Saved %s\nStart MINSH with --config pointing to this file, or set MINSH_CONFIG for SSH login sessions.\n", path)
	return err
}
