// Package filesystem implements the workspace filesystem domain service.
//
// All public operations accept workspace-relative logical paths and enforce
// the workspace boundary, the symlink policy, and bounded results. Results
// use workspace-relative paths or absolute paths under the allowed temporary root.
package filesystem

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	minsherrors "minsh/client/stdio/internal/errors"
	"minsh/client/stdio/internal/models"
	"minsh/client/stdio/internal/telemetry"
)

const chunkSize = 64 * 1024

// Options bounds the filesystem service results.
type Options struct {
	NoLinks          bool
	MaxReadBytes     int64
	MaxListEntries   int
	MaxSearchResults int
	Limits           ReadLimits
	AbsoluteResults  bool
}

// Service implements filesystem tools below one resolved workspace root.
type Service struct {
	noLinks          bool
	root             string
	maxReadBytes     int64
	maxListEntries   int
	maxSearchResults int
	anchor           *os.Root
	limits           ReadLimits
	absoluteResults  bool
}

// New creates a filesystem service for an absolute workspace root.
// The workspace is resolved (symlinks in existing components) so boundary
// checks operate on the canonical path.
func New(workspace string, opts Options) (*Service, error) {
	if !supportsRootedReads() {
		return nil, minsherrors.Workspacef("Traversal-resistant workspace reads are not supported on this platform")
	}
	root, err := resolveExistingPrefix(workspace)
	if err != nil {
		return nil, minsherrors.Workspacef("Cannot resolve workspace '%s': %v", workspace, err)
	}
	root = filepath.Clean(root)
	if opts.Limits == (ReadLimits{}) {
		opts.Limits = DefaultReadLimits()
	}
	if err := opts.Limits.Validate(); err != nil {
		return nil, err
	}
	anchor, err := os.OpenRoot(root)
	if err != nil {
		return nil, minsherrors.Workspacef("Cannot open workspace directory")
	}
	return &Service{
		noLinks:          opts.NoLinks,
		root:             root,
		maxReadBytes:     opts.MaxReadBytes,
		maxListEntries:   opts.MaxListEntries,
		maxSearchResults: opts.MaxSearchResults,
		anchor:           anchor,
		limits:           opts.Limits,
		absoluteResults:  opts.AbsoluteResults,
	}, nil
}

// Root returns the resolved workspace root (internal use).
func (s *Service) Root() string { return s.root }

// Read reads bounded UTF-8 text and hashes the complete file snapshot.
func (s *Service) Read(req *models.ReadRequest) (*models.ReadResult, error) {
	return s.ReadWithContext(context.Background(), req)
}

// ReadWithContext reads only regular files, within a finite input budget.
func (s *Service) ReadWithContext(ctx context.Context, req *models.ReadRequest) (*models.ReadResult, error) {
	if err := s.validateReadRequest(req); err != nil {
		return nil, err
	}
	data, logical, err := s.readRegular(ctx, req.Path, s.limits.MaxFileBytes)
	if err != nil {
		if errors.Is(err, errReadLimit) || errors.Is(err, errNotRegular) {
			return nil, minsherrors.InvalidInputf("Cannot read '%s': %v", req.Path, err)
		}
		return nil, err
	}
	// A range read must not turn a binary or a renamed PDF into readable text.
	if s.noLinks && !plainText(data) {
		return nil, minsherrors.InvalidInputf("Not a text file")
	}
	if req.OffsetBytes < 0 || req.OffsetBytes > len(data) || runeBoundary(data, req.OffsetBytes) != req.OffsetBytes {
		return nil, minsherrors.InvalidInputf("offset_bytes must be a byte boundary inside the file")
	}
	start, line := 0, 1
	for start < len(data) && (line <= req.OffsetLines || start < req.OffsetBytes) {
		if start%chunkSize == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if data[start] == '\n' || (data[start] == '\r' && (start+1 == len(data) || data[start+1] != '\n')) {
			line++
		}
		start++
	}
	end := start + int(min(req.MaxBytes, int64(len(data)-start), pageBudget))
	end = runeBoundary(data, end)
	// Reduce large escaped text pages before sending both MCP renderings.
	for end > start && pageCost(decodeUTF8Replace(data[start:end])) > pageBudget {
		end = runeBoundary(data, start+(end-start)/2)
	}
	if end == start && req.MaxBytes > 0 && start < len(data) {
		return nil, minsherrors.InvalidInputf("max_bytes is too small for the next UTF-8 character")
	}
	startLine, endLine := max(line, req.OffsetLines+1), max(line, req.OffsetLines+1)-1
	for pos := start; pos < end; pos++ {
		if req.LimitLines != nil && line-startLine >= *req.LimitLines {
			end = pos
			break
		}
		endLine = line
		if data[pos] == '\n' || (data[pos] == '\r' && (pos+1 == len(data) || data[pos+1] != '\n')) {
			line++
		}
	}
	next := 0
	if end < len(data) && end > start {
		next = end
	}
	digest := sha256.Sum256(data)

	return &models.ReadResult{
		// The last returned line may have been cut by the byte budget.
		LineLimitReached: req.LimitLines != nil && line-startLine >= *req.LimitLines,
		Path:             s.resultPath(logical),
		Content:          decodeUTF8Replace(data[start:end]),
		StartLine:        startLine,
		EndLine:          endLine,
		SizeBytes:        int64(len(data)),
		SHA256:           hex.EncodeToString(digest[:]),
		ReturnedBytes:    int64(end - start),
		Truncated:        end < len(data),
		NextOffsetBytes:  next,
	}, nil
}

func plainText(data []byte) bool {
	return bytes.IndexByte(data, 0) < 0 && !bytes.HasPrefix(data, []byte("%PDF-")) && utf8.Valid(data)
}

// ResolveDirectory resolves a workspace-relative process cwd and requires a directory.
func (s *Service) ResolveDirectory(raw string) (string, string, error) {
	path, logical, err := s.safeReadPath(raw)
	if err != nil {
		return "", "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", "", minsherrors.NotFoundf("Working directory not found: %s", raw)
	}
	if !info.IsDir() {
		return "", "", minsherrors.InvalidInputf("Working directory is not a directory: %s", raw)
	}
	return path, logical, nil
}

// List lists one workspace directory with deterministic bounded metadata.
func (s *Service) List(req *models.ListRequest) (*models.ListResult, error) {
	return s.ListWithContext(context.Background(), req)
}

// ListWithContext performs the listing and accounts for entries observed by
// the implementation when a telemetry collector is present in ctx.
func (s *Service) ListWithContext(ctx context.Context, req *models.ListRequest) (*models.ListResult, error) {
	if req.Offset < 0 {
		return nil, minsherrors.InvalidInputf("offset must not be negative")
	}
	if req.Limit < 0 || req.Limit > s.maxListEntries {
		return nil, minsherrors.InvalidInputf("limit must be between 0 and %d", s.maxListEntries)
	}
	rawEntries, logical, err := s.readDirectory(ctx, req.Path)
	if err != nil {
		return nil, err
	}
	sort.Slice(rawEntries, func(i, j int) bool {
		ni, nj := rawEntries[i].Name(), rawEntries[j].Name()
		li, lj := strings.ToLower(ni), strings.ToLower(nj)
		if li != lj {
			return li < lj
		}
		return ni < nj
	})

	entries := make([]models.ListEntry, 0)
	visible := make([]os.DirEntry, 0, len(rawEntries))
	for _, entry := range rawEntries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if collector := telemetry.FromContext(ctx); collector != nil {
			collector.AddEntriesVisited(1)
		}
		if req.ShowHidden || !strings.HasPrefix(entry.Name(), ".") {
			visible = append(visible, entry)
		}
	}
	visible = visible[min(req.Offset, len(visible)):]
	limit := min(req.Limit, len(visible))
	for _, entry := range visible[:limit] {
		if entry.Type()&os.ModeSymlink != 0 {
			entries = append(entries, models.ListEntry{Name: entry.Name(), Type: "symlink"})
			continue
		}
		if entry.IsDir() {
			entries = append(entries, models.ListEntry{Name: entry.Name(), Type: "directory"})
			continue
		}
		if entry.Type().IsRegular() {
			fileInfo, err := s.anchor.Lstat(filepath.Join(logical, entry.Name()))
			if err != nil {
				return nil, minsherrors.Workspacef("Cannot stat entry '%s': %v", entry.Name(), err)
			}
			size := fileInfo.Size()
			entries = append(entries, models.ListEntry{Name: entry.Name(), Type: "file", SizeBytes: &size})
			continue
		}
		entries = append(entries, models.ListEntry{Name: entry.Name(), Type: "file"})
	}
	remaining := pageBudget
	for i, entry := range entries {
		remaining -= pageCost(entry)
		if remaining < 0 {
			entries = entries[:i]
			break
		}
	}
	truncated := len(entries) < len(visible)
	next := 0
	if truncated && len(entries) > 0 {
		next = req.Offset + len(entries)
	}
	if collector := telemetry.FromContext(ctx); collector != nil {
		collector.AddEntriesReturned(int64(len(entries)))
		collector.SetTruncated(truncated)
	}
	return &models.ListResult{Path: s.resultPath(logical), Entries: entries, Truncated: truncated, NextOffset: next}, nil
}

func (s *Service) validateReadRequest(req *models.ReadRequest) error {
	if req.OffsetLines < 0 {
		return minsherrors.InvalidInputf("offset_lines must not be negative")
	}
	if req.LimitLines != nil && *req.LimitLines < 0 {
		return minsherrors.InvalidInputf("limit_lines must not be negative")
	}
	if req.MaxBytes < 0 {
		return minsherrors.InvalidInputf("max_bytes must not be negative")
	}
	return nil
}

// relativeOf returns the workspace-relative POSIX path of an absolute path
// under the workspace root, or "." for the root itself.
func (s *Service) relativeOf(path string) string {
	if path == s.root {
		return "."
	}
	relative := strings.TrimPrefix(path, s.root+string(filepath.Separator))
	return relative
}
