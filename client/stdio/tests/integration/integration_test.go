// Package integration tests the minsh binary at the process level over raw
// NDJSON stdio: session lifecycle, fast-close drain, malformed input
// handling, error-response normalization, and protocol negotiation.
package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"minsh/client/stdio/tests/wiretest"
)

// TestFastCloseFullSession writes a full session and closes stdin
// immediately. The server must answer every queued request and exit
// cleanly, matching the Python reference server (which drains its queue
// after stdin EOF).
func TestFastCloseFullSession(t *testing.T) {
	bin := wiretest.BuildBinary(t)
	ws := t.TempDir()
	if err := os.WriteFile(ws+"/hello.txt", []byte("hello smoke\nline two\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	lines := wiretest.Handshake()
	lines = append(lines,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		wiretest.ToolCallLine(3, "fs.read", map[string]any{"path": "hello.txt"}),
		`{"jsonrpc":"2.0","id":4,"method":"ping"}`,
	)

	res := wiretest.RunSession(t, bin, ws, lines)
	if res.ExitCode != 0 {
		t.Fatalf("exit code %d; stderr: %q", res.ExitCode, res.Stderr)
	}
	res.AssertStdoutPurity(t, 4)
	res.ParseIDs(t)

	var initResp struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
			ServerInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res.ByID[1], &initResp); err != nil {
		t.Fatalf("initialize response: %v: %s", err, res.ByID[1])
	}
	if initResp.Result.ProtocolVersion != "2025-11-25" {
		t.Fatalf("protocolVersion = %q", initResp.Result.ProtocolVersion)
	}
	if initResp.Result.ServerInfo.Name != "minsh" {
		t.Fatalf("serverInfo.name = %q", initResp.Result.ServerInfo.Name)
	}

	var toolsResp struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res.ByID[2], &toolsResp); err != nil {
		t.Fatalf("tools/list response: %v", err)
	}
	if len(toolsResp.Result.Tools) != 9 {
		t.Fatalf("tools count = %d, want 9", len(toolsResp.Result.Tools))
	}

	var readResp struct {
		Result struct {
			StructuredContent struct {
				Content string `json:"content"`
				Sha256  string `json:"sha256"`
			} `json:"structuredContent"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res.ByID[3], &readResp); err != nil {
		t.Fatalf("fs.read response: %v", err)
	}
	if readResp.Result.IsError {
		t.Fatalf("fs.read returned an error: %s", res.ByID[3])
	}
	if readResp.Result.StructuredContent.Content != "hello smoke\nline two\n" {
		t.Fatalf("fs.read content = %q", readResp.Result.StructuredContent.Content)
	}

	var pingResp struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(res.ByID[4], &pingResp); err != nil {
		t.Fatalf("ping response: %v", err)
	}
	if string(pingResp.Result) != "{}" {
		t.Fatalf("ping result = %s, want {}", pingResp.Result)
	}
}

// TestMalformedLinesKeepSession mirrors the Python reference: malformed
// stdio lines are dropped silently and the session keeps serving requests.
func TestMalformedLinesKeepSession(t *testing.T) {
	bin := wiretest.BuildBinary(t)
	malformed := []string{
		"this is not json at all",
		"123",
		"[1,2]",
		"null",
		`"hello"`,
		`{"foo":"bar"}`,
		`{"jsonrpc":"2.0"}`,
		`{"jsonrpc":"2.0","id":9}`,
		`{"jsonrpc":"2.0","id":9,"method":123}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/list","params":"oops"}`,
		`{}`,
		``,
		"   ",
		`{"jsonrpc":"1.0","id":1,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"ping"}x`,
	}
	for i, bad := range malformed {
		t.Run(fmt.Sprintf("case%02d", i), func(t *testing.T) {
			lines := wiretest.Handshake()
			lines = append(lines, bad)
			lines = append(lines, `{"jsonrpc":"2.0","id":2,"method":"ping"}`)

			res := wiretest.RunSession(t, bin, t.TempDir(), lines)
			if res.ExitCode != 0 {
				t.Fatalf("exit code %d; stderr: %q", res.ExitCode, res.Stderr)
			}
			res.ParseIDs(t)
			if _, ok := res.ByID[2]; !ok {
				t.Fatalf("ping response missing after malformed line %q; stdout: %q", bad, res.Stdout)
			}
			if len(res.StdoutLines) != 2 {
				t.Fatalf("want exactly 2 response lines, got %d: %q", len(res.StdoutLines), res.Stdout)
			}
			if strings.Contains(res.Stdout, `"id":9`) || strings.Contains(res.Stdout, `"id":3`) {
				t.Fatalf("response emitted for the malformed line: %q", res.Stdout)
			}
		})
	}
}

// TestErrorNormalization pins the reference wire format for SDK error
// responses that would otherwise leak internal Go error text.
func TestErrorNormalization(t *testing.T) {
	bin := wiretest.BuildBinary(t)

	t.Run("bad_initialize_params", func(t *testing.T) {
		lines := []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":123,"capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		}
		res := wiretest.RunSession(t, bin, t.TempDir(), lines)
		if res.ExitCode != 0 {
			t.Fatalf("exit code %d", res.ExitCode)
		}
		res.ParseIDs(t)
		want := `{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"Invalid request parameters","data":""}}`
		if string(res.ByID[1]) != want {
			t.Fatalf("got %s, want %s", res.ByID[1], want)
		}
	})

	t.Run("non_object_call_arguments", func(t *testing.T) {
		lines := wiretest.Handshake()
		lines = append(lines, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fs.read","arguments":[1]}}`)
		res := wiretest.RunSession(t, bin, t.TempDir(), lines)
		if res.ExitCode != 0 {
			t.Fatalf("exit code %d", res.ExitCode)
		}
		res.ParseIDs(t)
		want := `{"jsonrpc":"2.0","id":2,"error":{"code":-32602,"message":"Invalid request parameters","data":""}}`
		if string(res.ByID[2]) != want {
			t.Fatalf("got %s, want %s", res.ByID[2], want)
		}
	})

	t.Run("unknown_method", func(t *testing.T) {
		lines := wiretest.Handshake()
		lines = append(lines, `{"jsonrpc":"2.0","id":9,"method":"no/suchmethod","params":{}}`)
		res := wiretest.RunSession(t, bin, t.TempDir(), lines)
		if res.ExitCode != 0 {
			t.Fatalf("exit code %d", res.ExitCode)
		}
		res.ParseIDs(t)
		want := `{"jsonrpc":"2.0","id":9,"error":{"code":-32601,"message":"Method not found","data":"no/suchmethod"}}`
		if string(res.ByID[9]) != want {
			t.Fatalf("got %s, want %s", res.ByID[9], want)
		}
	})

	t.Run("request_before_successful_init", func(t *testing.T) {
		// After a failed initialize the reference drops requests that
		// require an established session (no response line at all).
		lines := []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":123,"capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		}
		res := wiretest.RunSession(t, bin, t.TempDir(), lines)
		if res.ExitCode != 0 {
			t.Fatalf("exit code %d; stderr: %q", res.ExitCode, res.Stderr)
		}
		res.ParseIDs(t)
		if _, ok := res.ByID[3]; ok {
			t.Fatalf("tools/list must not be answered before a successful initialize: %s", res.Stdout)
		}
		if _, ok := res.ByID[2]; !ok {
			t.Fatalf("ping must still be answered: %s", res.Stdout)
		}
	})
}

// TestVersionNegotiation pins the reference negotiation behavior: a
// supported older version is echoed; an unknown newer version is capped at
// the server's latest.
func TestVersionNegotiation(t *testing.T) {
	bin := wiretest.BuildBinary(t)

	cases := []struct {
		requested string
		want      string
	}{
		{"2024-11-05", "2024-11-05"},
		{"2025-03-26", "2025-03-26"},
		{"2025-06-18", "2025-06-18"},
		{"2025-11-25", "2025-11-25"},
		{"2099-01-01", "2025-11-25"},
	}
	for _, tc := range cases {
		t.Run(tc.requested, func(t *testing.T) {
			lines := []string{
				`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + tc.requested + `","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`,
			}
			res := wiretest.RunSession(t, bin, t.TempDir(), lines)
			if res.ExitCode != 0 {
				t.Fatalf("exit code %d", res.ExitCode)
			}
			res.ParseIDs(t)
			var resp struct {
				Result struct {
					ProtocolVersion string `json:"protocolVersion"`
				} `json:"result"`
			}
			if err := json.Unmarshal(res.ByID[1], &resp); err != nil {
				t.Fatalf("initialize response: %v: %s", err, res.ByID[1])
			}
			if resp.Result.ProtocolVersion != tc.want {
				t.Fatalf("protocolVersion = %q, want %q", resp.Result.ProtocolVersion, tc.want)
			}
		})
	}
}
