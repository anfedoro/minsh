package server

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"minsh/client/stdio/internal/config"
)

func TestPolicyBlocksDirectDispatchAndMatchesCapabilities(t *testing.T) {
	cfg := config.NewMinshConfig(t.TempDir())
	cfg.Policy = config.Policy{Tools: map[string]config.Decision{"fs.read": config.Allow, "fs.write": config.Ask}}
	srv, err := newFixtureServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	for _, name := range []string{"fs.write", "fs.apply_edit", "proc.run", "unknown"} {
		if _, err := srv.invoke(context.Background(), name, map[string]any{}); err == nil {
			t.Fatalf("direct dispatch bypassed policy for %s", name)
		}
	}
	var snapshot struct {
		Workspace struct {
			Write bool `json:"write"`
		} `json:"workspace"`
		Process struct {
			Enabled bool `json:"enabled"`
		} `json:"process"`
		Features struct {
			Tools []string `json:"tools"`
		} `json:"features"`
	}
	if err := json.Unmarshal(srv.capabilities, &snapshot); err != nil {
		t.Fatal(err)
	}
	if !snapshot.Workspace.Write || snapshot.Process.Enabled || len(snapshot.Features.Tools) != 2 {
		t.Fatalf("capabilities disagree with policy: %s", srv.capabilities)
	}
}

func TestFilesystemErrorsWithTelemetryDoNotPanic(t *testing.T) {
	for _, sink := range []string{"off", "file"} {
		t.Run(sink, func(t *testing.T) {
			cfg := config.NewMinshConfig(t.TempDir())
			if sink == "file" {
				cfg.TelemetryLog = filepath.Join(t.TempDir(), "telemetry.jsonl")
			}
			srv, err := newFixtureServer(cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = srv.Close()
				if c, ok := srv.telemetrySink.(io.Closer); ok {
					_ = c.Close()
				}
			})
			for name, args := range map[string]map[string]any{
				"fs.read":     {"path": "missing", "telemetry": true},
				"fs.list":     {"path": "missing", "telemetry": true},
				"search.text": {"pattern": "[", "telemetry": true},
			} {
				if _, err := srv.invoke(context.Background(), name, args); err == nil {
					t.Errorf("%s should fail", name)
				}
			}
		})
	}
}

func TestDecodeIntRejectsOverflow(t *testing.T) {
	if _, err := decodeInt(float64(9223372036854775808.0), "context"); err == nil {
		t.Fatal("overflowing integer accepted")
	}
}

func TestApprovalCannotBeForgedReplayedOrChanged(t *testing.T) {
	for _, scenario := range []string{"approve", "forged", "replayed", "arguments", "tool", "session", "expired", "declined"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := config.NewMinshConfig(t.TempDir())
			cfg.Policy = config.Policy{Default: config.Ask}
			srv, err := newFixtureServer(cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = srv.Close() })
			session := &mcp.ServerSession{}
			req := &mcp.CallToolRequest{Session: session, Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{
				mcp.MetaKeyProtocolVersion:    "2026-07-28",
				mcp.MetaKeyClientCapabilities: map[string]any{"elicitation": map[string]any{"form": map[string]any{}}},
			}}}
			args := map[string]any{"path": "safe.txt", "content": "safe"}
			_, input, err := srv.authorize(context.Background(), req, "fs.write", args)
			if err != nil || input == nil {
				t.Fatalf("challenge=%+v error=%v", input, err)
			}
			req.Params.RequestState = input.RequestState
			req.Params.InputResponses = mcp.InputResponseMap{"approval": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approved": true}}}
			tool := "fs.write"
			switch scenario {
			case "forged":
				req.Params.RequestState = "invented"
			case "arguments":
				args["content"] = "changed"
			case "tool":
				tool = "proc.run"
			case "session":
				req.Session = &mcp.ServerSession{}
			case "expired":
				pending := srv.approvals[input.RequestState]
				pending.expires = time.Now().Add(-time.Second)
				srv.approvals[input.RequestState] = pending
			case "declined":
				req.Params.InputResponses["approval"] = &mcp.ElicitResult{Action: "decline"}
			case "replayed":
				if _, _, err := srv.authorize(context.Background(), req, tool, args); err != nil {
					t.Fatal(err)
				}
			}
			_, next, err := srv.authorize(context.Background(), req, tool, args)
			if scenario == "approve" {
				if err != nil || next != nil {
					t.Fatalf("valid approval rejected: %v", err)
				}
			} else if err == nil {
				t.Fatalf("%s bypassed approval", scenario)
			}
		})
	}
}
