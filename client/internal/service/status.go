package service

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"minsh/client/internal/fssecure"
	"minsh/client/internal/version"
)

// The process publishes a small private snapshot. A service manager's PID,
// not the presence of this file, determines whether the service is running.
type snapshot struct {
	PID                                       int
	Version, Executable, Config, Host, Origin string
	Started, Updated, Connected               time.Time
	Tunnel, LastError                         string
}

type Reporter struct {
	path string
	data snapshot
}

func origin(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func NewReporter(dir, config, host, endpoint string) *Reporter {
	exe, _ := os.Executable()
	abs, _ := filepath.Abs(config)
	pid := os.Getpid()
	r := &Reporter{path: statusFile(dir, pid), data: snapshot{
		PID: pid, Version: version.Identity(), Executable: exe, Config: abs, Host: host, Origin: origin(endpoint), Started: time.Now(), Tunnel: "connecting",
	}}
	r.Refresh()
	return r
}

func statusFile(dir string, pid int) string {
	return filepath.Join(dir, fmt.Sprintf("client-%d.status.json", pid))
}

// Refresh is best effort. Diagnostic I/O must never terminate a tunnel.
func (r *Reporter) Refresh() {
	r.data.Updated = time.Now()
	b, err := json.Marshal(r.data)
	if err == nil {
		_ = fssecure.WritePrivateFile(r.path, b)
	}
}

func (r *Reporter) Ready(host string) {
	r.data.Host = host
	r.data.Tunnel = "connected"
	r.data.Connected = time.Now()
	r.Refresh()
}

// Use fixed categories only. Transport errors may contain private URLs.
func (r *Reporter) Disconnected(policy bool) {
	wasConnected := !r.data.Connected.IsZero()
	r.data.Connected = time.Time{}
	r.data.Tunnel = "reconnecting"
	r.data.LastError = "tunnel connection lost"
	if policy {
		r.data.LastError = "configuration unavailable"
	} else if !wasConnected {
		r.data.LastError = "connection failed"
	}
	r.Refresh()
}

func (r *Reporter) Close() {
	if fssecure.RejectSymlinkPath(r.path) == nil {
		_ = os.Remove(r.path)
	}
}

func readSnapshot(dir string, pid int, now time.Time) snapshot {
	path := statusFile(dir, pid)
	if pid < 1 || fssecure.RejectSymlinkPath(path) != nil {
		return snapshot{}
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 16384 || !fssecure.PrivateFile(path, info) {
		return snapshot{}
	}
	var data snapshot
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &data) != nil || data.PID != pid ||
		data.Updated.After(now) || now.Sub(data.Updated) > 75*time.Second ||
		data.Started.IsZero() || data.Started.After(data.Updated) {
		return snapshot{}
	}
	if data.Tunnel != "connected" || data.Connected.Before(data.Started) || data.Connected.After(data.Updated) {
		data.Connected = time.Time{}
		if data.Tunnel != "reconnecting" && data.Tunnel != "connecting" {
			data.Tunnel = ""
		}
	}
	data.Origin = origin(data.Origin)
	return data
}

func duration(now, then time.Time) string {
	if then.IsZero() || then.After(now) {
		return ""
	}
	return now.Sub(then).Truncate(time.Second).String()
}

// PrintStatus never substitutes the CLI's build or profile for a live process.
func PrintStatus(w io.Writer, dir string, state State, inspectErr error) {
	now := time.Now()
	var data snapshot
	var pid, detail, log string
	switch {
	case inspectErr != nil:
		detail = "unknown"
	case !state.Installed:
		detail = "not installed"
	case state.Running:
		detail = "running"
		if state.PID > 0 {
			pid = strconv.Itoa(state.PID)
			data = readSnapshot(dir, state.PID, now)
		}
	case state.Detail == "unknown" || state.Detail == "activating" || state.Detail == "deactivating" || strings.HasSuffix(state.Detail, "_pending"):
		detail = state.Detail
	default:
		detail = "stopped (" + state.Detail + ")"
		data.Tunnel = "offline"
		if strings.Contains(state.Detail, "credentials rejected") {
			data.LastError = "tunnel credentials rejected"
		}
	}
	switch runtime.GOOS {
	case "linux":
		log = "journalctl --user -u " + UnitName
	case "darwin":
		log = filepath.Join(dir, "client.stderr.log")
	}
	field := func(label, value string) {
		if value == "" {
			value = "unknown"
		}
		fmt.Fprintf(w, "%-16s %s\n", label+":", strings.Map(func(c rune) rune {
			if c < 32 || c == 127 {
				return '?'
			}
			return c
		}, value))
	}
	field("Service", detail)
	field("PID", pid)
	field("Version", data.Version)
	field("Executable", data.Executable)
	field("Config", data.Config)
	field("Host", data.Host)
	field("Server", data.Origin)
	field("Process uptime", duration(now, data.Started))
	field("Tunnel", data.Tunnel)
	field("Connected for", duration(now, data.Connected))
	if data.PID > 0 && data.LastError == "" {
		data.LastError = "none"
	}
	field("Last error", data.LastError)
	field("Log", log)
}
