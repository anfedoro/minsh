// Package models defines typed domain and MCP tool models.
package models

import "time"

// Process outcomes (platform-neutral terminal outcome names).
const (
	OutcomeExit    = "exit"
	OutcomeTimeout = "timeout"
)

// Telemetry is present only when requested by the caller.
type Telemetry struct {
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

// RunRequest describes one direct-argv process execution.
type RunRequest struct {
	Argv        []string          `json:"argv"`
	Cwd         string            `json:"cwd"`
	Env         map[string]string `json:"env"`
	Stdin       *string           `json:"stdin"`
	Timeout     float64           `json:"timeout"`
	StdoutLimit int64             `json:"stdout_limit"`
	StderrLimit int64             `json:"stderr_limit"`
}

// ProcessResult returns one bounded process result with platform-neutral outcome names.
type ProcessResult struct {
	Stdout          string     `json:"stdout"`
	Stderr          string     `json:"stderr"`
	ExitCode        *int       `json:"exit_code"`
	Outcome         string     `json:"outcome"`
	DurationMs      float64    `json:"-"`
	StdoutBytes     int64      `json:"-"`
	StderrBytes     int64      `json:"-"`
	StdoutTruncated bool       `json:"stdout_truncated"`
	StderrTruncated bool       `json:"stderr_truncated"`
	Telemetry       *Telemetry `json:"telemetry,omitempty"`
}

// ReadRequest describes a bounded line-oriented file read.
type ReadRequest struct {
	OffsetBytes int    `json:"offset_bytes,omitempty"`
	Path        string `json:"path"`
	OffsetLines int    `json:"offset_lines"`
	LimitLines  *int   `json:"limit_lines"`
	MaxBytes    int64  `json:"max_bytes"`
}

// ReadResult returns a file snapshot and the selected line range.
type ReadResult struct {
	LineLimitReached bool       `json:"-"`
	NextOffsetBytes  int        `json:"next_offset_bytes,omitempty"`
	Path             string     `json:"path"`
	Content          string     `json:"content"`
	StartLine        int        `json:"start_line"`
	EndLine          int        `json:"end_line"`
	SizeBytes        int64      `json:"size_bytes"`
	SHA256           string     `json:"sha256"`
	ReturnedBytes    int64      `json:"returned_bytes"`
	Truncated        bool       `json:"truncated"`
	Telemetry        *Telemetry `json:"telemetry,omitempty"`
}

// ListRequest describes a bounded workspace directory listing.
type ListRequest struct {
	Offset     int    `json:"offset,omitempty"`
	Path       string `json:"path"`
	ShowHidden bool   `json:"show_hidden"`
	Limit      int    `json:"limit"`
}

// ListEntry describes the minimum metadata needed for one directory entry.
type ListEntry struct {
	Name      string `json:"name"`
	Type      string `json:"type"` // "file" | "directory" | "symlink"
	SizeBytes *int64 `json:"size_bytes"`
}

// ListResult returns a deterministic bounded directory listing.
type ListResult struct {
	NextOffset int         `json:"next_offset,omitempty"`
	Path       string      `json:"path"`
	Entries    []ListEntry `json:"entries"`
	Truncated  bool        `json:"truncated"`
	Telemetry  *Telemetry  `json:"telemetry,omitempty"`
}

// SearchRequest describes a cross-platform regular-expression text search.
type SearchRequest struct {
	Offset        int      `json:"offset,omitempty"`
	Pattern       string   `json:"pattern"`
	Root          string   `json:"root"`
	Include       []string `json:"include"`
	Exclude       []string `json:"exclude"`
	CaseSensitive bool     `json:"case_sensitive"`
	Context       int      `json:"context"`
	MaxResults    int      `json:"max_results"`
}

// SearchMatch returns one allowed-root text match and requested context.
type SearchMatch struct {
	Preview       bool     `json:"preview,omitempty"`
	Path          string   `json:"path"`
	Line          int      `json:"line"`
	Text          string   `json:"text"`
	ContextBefore []string `json:"context_before"`
	ContextAfter  []string `json:"context_after"`
}

// SearchResult returns bounded search matches with explicit truncation state.
type SearchResult struct {
	NextOffset int           `json:"next_offset,omitempty"`
	Matches    []SearchMatch `json:"matches"`
	Truncated  bool          `json:"truncated"`
	Telemetry  *Telemetry    `json:"telemetry,omitempty"`
}

// WriteRequest describes a create-only or hash-guarded replacement.
type WriteRequest struct {
	Path           string  `json:"path"`
	Content        string  `json:"content"`
	ExpectedSHA256 *string `json:"expected_sha256"`
	CreateParents  bool    `json:"create_parents"`
}

// WriteResult returns hashes and byte count for one atomic file mutation.
type WriteResult struct {
	Path         string     `json:"path"`
	BeforeSHA256 *string    `json:"before_sha256"`
	AfterSHA256  string     `json:"after_sha256"`
	BytesWritten int64      `json:"bytes_written"`
	Status       string     `json:"status"` // "created" | "replaced"
	Telemetry    *Telemetry `json:"telemetry,omitempty"`
}

// ApplyEditRequest describes one hash-guarded textual replacement.
type ApplyEditRequest struct {
	Path           string `json:"path"`
	ExpectedSHA256 string `json:"expected_sha256"`
	OldText        string `json:"old_text"`
	NewText        string `json:"new_text"`
	ReplaceAll     bool   `json:"replace_all"`
}

// ApplyEditResult returns hashes, replacement count, and changed line range.
type ApplyEditResult struct {
	Path         string     `json:"path"`
	BeforeSHA256 string     `json:"before_sha256"`
	AfterSHA256  string     `json:"after_sha256"`
	Replacements int        `json:"replacements"`
	StartLine    int        `json:"start_line"`
	EndLine      int        `json:"end_line"`
	Telemetry    *Telemetry `json:"telemetry,omitempty"`
}

// AuditRecord is retained for the executor's internal compatibility seam.
// It intentionally excludes argv, cwd, stdin, environment, and output data.
type AuditRecord struct {
	Timestamp  time.Time `json:"timestamp"`
	Outcome    string    `json:"outcome"`
	ExitCode   *int      `json:"exit_code"`
	DurationMs float64   `json:"duration_ms"`
	TimedOut   bool      `json:"timed_out"`
}

// ImageResult exposes metadata separately from the native MCP image content.
type ImageResult struct {
	Data      []byte     `json:"-"`
	MIMEType  string     `json:"mime_type"`
	Width     int        `json:"width"`
	Height    int        `json:"height"`
	Telemetry *Telemetry `json:"telemetry,omitempty"`
}

// PDFInfo returns one-based page geometry in PDF points.
type PDFInfo struct {
	PageCount int           `json:"page_count"`
	Pages     []PDFPageSize `json:"pages"`
	NextPage  int           `json:"next_page,omitempty"`
	Telemetry *Telemetry    `json:"telemetry,omitempty"`
}

type PDFPageSize struct {
	Page   int     `json:"page"`
	Width  float64 `json:"width_pt"`
	Height float64 `json:"height_pt"`
}

type PDFPages struct {
	// The virtual shell includes the document count in its own response.
	// Keep the separate legacy pdf.read_pages schema unchanged.
	PageCount      int        `json:"-"`
	Format         string     `json:"format"`
	Pages          []PDFPage  `json:"pages"`
	RemainingPages []int      `json:"remaining_pages,omitempty"`
	Telemetry      *Telemetry `json:"telemetry,omitempty"`
}

type PDFPage struct {
	Page       int     `json:"page"`
	Text       *string `json:"text,omitempty"`
	NextOffset int     `json:"next_offset_chars,omitempty"`
	Width      int     `json:"width,omitempty"`
	Height     int     `json:"height,omitempty"`
	PNG        []byte  `json:"-"`
}
