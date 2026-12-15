package service

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"minsh/client/internal/fssecure"
)

func TestStatusTracksLiveProcess(t *testing.T) {
	dir := t.TempDir()
	r := NewReporter(dir, "config.toml", "configured", "https://user:secret@example.com:8443/private?token=secret")
	defer r.Close()
	state := State{Installed: true, Running: true, PID: os.Getpid()}
	status := func(err error) string {
		var b strings.Builder
		PrintStatus(&b, dir, state, err)
		return strings.Join(strings.Fields(b.String()), " ")
	}
	if s := status(nil); !strings.Contains(s, "Tunnel: connecting") || !strings.Contains(s, "Server: https://example.com:8443 ") {
		t.Fatal(s)
	}
	r.Ready("demo.host")
	data, err := os.ReadFile(r.path)
	if err != nil || strings.Contains(string(data), "secret") || strings.Contains(string(data), "/private?") {
		t.Fatal("missing or unsafe status", err)
	}
	if info, err := os.Stat(r.path); err != nil || !fssecure.PrivateFile(r.path, info) {
		t.Fatal("status must be private")
	}
	if s := status(nil); !strings.Contains(s, "Service: running") || !strings.Contains(s, "Host: demo.host") || !strings.Contains(s, "Tunnel: connected") {
		t.Fatal(s)
	}
	if live := readSnapshot(dir, state.PID, r.data.Updated.Add(76*time.Second)); live.PID != 0 {
		t.Fatal("accepted stale status")
	}
	state.PID++
	if s := status(nil); !strings.Contains(s, "Tunnel: unknown") {
		t.Fatal(s)
	}
	state.PID--
	r.Disconnected(false)
	if s := status(nil); !strings.Contains(s, "Tunnel: reconnecting Connected for: unknown Last error: tunnel connection lost") {
		t.Fatal(s)
	}
	started := r.data.Started
	r.Ready("demo.host")
	if r.data.Connected.IsZero() || r.data.Started != started {
		t.Fatal("lost start time during reconnect")
	}
	state.Running = false
	state.Detail = "inactive"
	if s := status(nil); !strings.Contains(s, "Tunnel: offline") || strings.Contains(s, "demo.host") {
		t.Fatal(s)
	}
	if s := status(errors.New("secret")); !strings.Contains(s, "Service: unknown") || strings.Contains(s, "secret") {
		t.Fatal(s)
	}
	r.Close()
	if _, err := os.Stat(r.path); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
