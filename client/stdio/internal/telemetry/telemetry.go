// Package telemetry provides opt-in operation accounting and a safe JSONL sink.
package telemetry

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

type contextKey struct{}

// Snapshot is the model-visible and internal-safe operation summary.
type Snapshot struct {
	DurationMs      float64 `json:"duration_ms"`
	EntriesVisited  int64   `json:"entries_visited,omitempty"`
	EntriesReturned int64   `json:"entries_returned,omitempty"`
	FilesVisited    int64   `json:"files_visited,omitempty"`
	FilesScanned    int64   `json:"files_scanned,omitempty"`
	BytesScanned    int64   `json:"bytes_scanned,omitempty"`
	LinesScanned    int64   `json:"lines_scanned,omitempty"`
	MatchesReturned int64   `json:"matches_returned,omitempty"`
	StdoutBytes     int64   `json:"stdout_bytes,omitempty"`
	StderrBytes     int64   `json:"stderr_bytes,omitempty"`
}

// Event is a privacy-safe internal JSONL event. It contains no payload,
// argv, cwd, environment values, or exception text.
type Event struct {
	Timestamp       time.Time `json:"timestamp"`
	Tool            string    `json:"tool"`
	DurationMs      float64   `json:"duration_ms"`
	Outcome         string    `json:"outcome"`
	Truncated       bool      `json:"truncated"`
	ErrorKind       string    `json:"error_kind,omitempty"`
	EntriesVisited  int64     `json:"entries_visited,omitempty"`
	EntriesReturned int64     `json:"entries_returned,omitempty"`
	FilesVisited    int64     `json:"files_visited,omitempty"`
	FilesScanned    int64     `json:"files_scanned,omitempty"`
	BytesScanned    int64     `json:"bytes_scanned,omitempty"`
	LinesScanned    int64     `json:"lines_scanned,omitempty"`
	MatchesReturned int64     `json:"matches_returned,omitempty"`
	StdoutBytes     int64     `json:"stdout_bytes,omitempty"`
	StderrBytes     int64     `json:"stderr_bytes,omitempty"`
}

// Collector accumulates counters during the operation itself.
type Collector struct {
	tool      string
	startedAt time.Time
	requested bool
	Snapshot
	truncated bool
}

func New(tool string, requested bool) *Collector {
	return &Collector{tool: tool, startedAt: time.Now(), requested: requested}
}

func (c *Collector) Requested() bool { return c != nil && c.requested }

func WithCollector(ctx context.Context, c *Collector) context.Context {
	return context.WithValue(ctx, contextKey{}, c)
}

func FromContext(ctx context.Context) *Collector {
	if ctx == nil {
		return nil
	}
	c, _ := ctx.Value(contextKey{}).(*Collector)
	return c
}

func (c *Collector) SetTruncated(value bool) {
	if c != nil {
		c.truncated = value
	}
}
func (c *Collector) AddEntriesVisited(n int64) {
	if c != nil {
		c.EntriesVisited += n
	}
}
func (c *Collector) AddEntriesReturned(n int64) {
	if c != nil {
		c.EntriesReturned += n
	}
}
func (c *Collector) AddFileVisited() {
	if c != nil {
		c.FilesVisited++
	}
}
func (c *Collector) AddFileScanned(bytes, lines int64) {
	if c != nil {
		c.FilesScanned++
		c.BytesScanned += bytes
		c.LinesScanned += lines
	}
}
func (c *Collector) AddMatch() {
	if c != nil {
		c.MatchesReturned++
	}
}
func (c *Collector) SetProcessBytes(stdout, stderr int64, truncated bool) {
	if c != nil {
		c.StdoutBytes, c.StderrBytes, c.truncated = stdout, stderr, truncated
	}
}

func (c *Collector) SnapshotResult() Snapshot {
	if c == nil {
		return Snapshot{}
	}
	c.Snapshot.DurationMs = time.Since(c.startedAt).Seconds() * 1000
	return c.Snapshot
}

func (c *Collector) Event(outcome, errorKind string) Event {
	s := c.SnapshotResult()
	return Event{Timestamp: time.Now().UTC(), Tool: c.tool, DurationMs: s.DurationMs,
		Outcome: outcome, Truncated: c.truncated, ErrorKind: errorKind,
		EntriesVisited: s.EntriesVisited, EntriesReturned: s.EntriesReturned,
		FilesVisited: s.FilesVisited, FilesScanned: s.FilesScanned,
		BytesScanned: s.BytesScanned, LinesScanned: s.LinesScanned,
		MatchesReturned: s.MatchesReturned, StdoutBytes: s.StdoutBytes,
		StderrBytes: s.StderrBytes}
}

// Sink receives privacy-safe operation events. Sink failures are non-fatal.
type Sink interface {
	Emit(Event) error
	Close() error
}

type jsonlSink struct {
	mu sync.Mutex
	w  io.Writer
	c  io.Closer
}

func NewJSONLSink(w io.Writer, c io.Closer) Sink { return &jsonlSink{w: w, c: c} }

// Open opens the configured sink. "off" disables internal telemetry and
// "stderr" writes JSONL diagnostics to stderr; any other value is a file
// path opened append-only with owner-only permissions.
func Open(spec string) (Sink, error) {
	switch strings.TrimSpace(strings.ToLower(spec)) {
	case "", "off":
		return nil, nil
	case "stderr":
		return NewJSONLSink(os.Stderr, nil), nil
	default:
		f, err := os.OpenFile(spec, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, err
		}
		return NewJSONLSink(f, f), nil
	}
}

func (s *jsonlSink) Emit(event Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := json.Marshal(event)
	if err != nil {
		return err
	}
	_, err = s.w.Write(append(b, '\n'))
	return err
}

func (s *jsonlSink) Close() error {
	if s.c != nil {
		return s.c.Close()
	}
	return nil
}
