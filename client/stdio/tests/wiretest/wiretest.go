// Package wiretest drives the minsh binary over raw NDJSON stdio and
// returns the exact wire bytes for assertions. It deliberately does not use
// the MCP SDK client, which would re-marshal messages and hide byte-level
// behavior.
package wiretest

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Result is one full binary session over stdio.
type Result struct {
	Stdout      string   // raw stdout bytes
	Stderr      string   // raw stderr bytes
	ExitCode    int      // process exit code
	StdoutLines []string // non-empty stdout lines
	ByID        map[int]json.RawMessage
}

// ParseIDs indexes response lines by their numeric JSON-RPC id.
func (r *Result) ParseIDs(t *testing.T) {
	t.Helper()
	r.ByID = map[int]json.RawMessage{}
	for _, line := range r.StdoutLines {
		var env struct {
			ID *int `json:"id"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			t.Fatalf("stdout line is not valid JSON: %q (%v)", line, err)
		}
		if env.ID != nil {
			r.ByID[*env.ID] = json.RawMessage(line)
		}
	}
}

// AssertStdoutPurity checks that stdout is exactly the expected NDJSON lines
// (each valid JSON) and stderr carries no protocol data.
func (r *Result) AssertStdoutPurity(t *testing.T, wantLines int) {
	t.Helper()
	if len(r.StdoutLines) != wantLines {
		t.Fatalf("stdout has %d lines, want %d: %q", len(r.StdoutLines), wantLines, r.Stdout)
	}
	if strings.Contains(r.Stdout, "\n\n") || strings.HasSuffix(r.Stdout, "\n\n") {
		t.Fatalf("stdout contains blank lines: %q", r.Stdout)
	}
	for _, line := range r.StdoutLines {
		if !json.Valid([]byte(line)) {
			t.Fatalf("stdout line is not valid JSON: %q", line)
		}
	}
	if strings.Contains(r.Stderr, `"jsonrpc"`) {
		t.Fatalf("stderr contains protocol data: %q", r.Stderr)
	}
}

var (
	buildOnce sync.Once
	buildPath string
	buildErr  error
)

// ModuleRoot finds the minsh module root (the directory containing go.mod)
// by walking up from the package working directory.
func ModuleRoot(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("module root not found above ", dir)
		}
		dir = parent
	}
}

// BuildBinary builds cmd/minsh once per test process and returns the path.
func BuildBinary(t testing.TB) string {
	t.Helper()
	buildOnce.Do(func() {
		root := ModuleRoot(t)
		tmp, err := os.MkdirTemp("", "minsh-wiretest-*")
		if err != nil {
			buildErr = err
			return
		}
		buildPath = filepath.Join(tmp, "minsh")
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "go", "build", "-C", root, "-o", buildPath, "./stdio/tests/wiretest/testdata/legacy").CombinedOutput()
		if err != nil {
			buildErr = err
			buildPath = ""
			_ = out
			return
		}
	})
	if buildErr != nil {
		t.Fatalf("building minsh binary: %v", buildErr)
	}
	return buildPath
}

// UnrestrictedPolicy explicitly enables the full contract for test fixtures.
func UnrestrictedPolicy(t testing.TB, project string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "policy.toml")
	if err := os.WriteFile(path, []byte("workspace = "+strconv.Quote(filepath.Dir(project))+"\n"+`[policy]
default = "allow"`), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// RunSession runs one full stdio session: writes all lines, closes stdin
// immediately (fast close), and collects output until the process exits.
func RunSession(t testing.TB, bin, workspace string, lines []string) *Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "stdio", "--workspace", workspace, "--config", UnrestrictedPolicy(t, workspace))
	cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start minsh: %v", err)
	}
	waitErr := make(chan error, 1)
	go func() { waitErr <- cmd.Wait() }()
	select {
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		t.Fatalf("session timed out; stdout: %q stderr: %q", stdout.String(), stderr.String())
	case err := <-waitErr:
		if err != nil {
			// A non-zero exit is part of the contract under test; the caller
			// decides. Record the exit code and continue.
		}
	}
	res := &Result{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: cmd.ProcessState.ExitCode()}
	for _, line := range strings.Split(stdout.String(), "\n") {
		if strings.TrimSpace(line) != "" {
			res.StdoutLines = append(res.StdoutLines, line)
		}
	}
	return res
}

// StdinSession is the standard handshake prefix for tool-call sessions.
func Handshake() []string {
	return []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
	}
}

// ToolCallLine renders one tools/call request line.
func ToolCallLine(id int, tool string, arguments any) string {
	b, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": arguments},
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}
