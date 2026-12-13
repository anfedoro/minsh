package filesystem

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	minsherrors "minsh/client/stdio/internal/errors"
	"minsh/client/stdio/internal/models"
	"minsh/client/stdio/internal/telemetry"
)

// Search searches workspace text and returns workspace-relative matches.
//
// The walk does not descend through directory symlinks. File links are checked
// against the workspace boundary and opened through the pinned directory root.
func (s *Service) Search(req *models.SearchRequest) (*models.SearchResult, error) {
	return s.SearchWithContext(context.Background(), req)
}

// SearchWithContext scans regular workspace files within finite work and output
// budgets. Cancellation is checked between entries, reads, and matches.
func (s *Service) SearchWithContext(ctx context.Context, req *models.SearchRequest) (*models.SearchResult, error) {
	if req.Offset < 0 {
		return nil, minsherrors.InvalidInputf("offset must not be negative")
	}
	if req.Context < 0 || req.Context > 1000 {
		return nil, minsherrors.InvalidInputf("context must be between 0 and 1000")
	}
	if req.MaxResults < 0 || req.MaxResults > s.maxSearchResults {
		return nil, minsherrors.InvalidInputf("max_results must be between 0 and %d", s.maxSearchResults)
	}
	flags := ""
	if !req.CaseSensitive {
		flags = "(?i)"
	}
	expression, err := regexp.Compile(flags + req.Pattern)
	if err != nil {
		return nil, minsherrors.InvalidInputf("Invalid regular expression: %v", err)
	}
	_, root, err := s.safeReadPath(req.Root)
	if err != nil {
		return nil, err
	}
	info, err := s.anchor.Stat(root)
	if err != nil || !info.IsDir() {
		return nil, minsherrors.InvalidInputf("Search root is not an accessible directory: %s", req.Root)
	}
	state := searchState{skip: req.Offset, pageRoom: pageBudget, remainingBytes: s.limits.MaxSearchBytes, remainingOutput: s.limits.MaxSearchOutputBytes}
	matches := make([]models.SearchMatch, 0)
	truncated := req.MaxResults == 0
	var walk func(string, int) (bool, error)
	walk = func(dir string, depth int) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if depth > 128 {
			truncated = true
			return false, nil
		}
		entries, _, err := s.readDirectory(ctx, dir)
		if err != nil {
			return false, err
		}
		var dirs, files []string
		for _, entry := range entries {
			state.entries++
			if state.entries > s.limits.MaxSearchEntries {
				truncated = true
				return true, nil
			}
			if entry.IsDir() {
				dirs = append(dirs, entry.Name())
			} else {
				files = append(files, entry.Name())
			}
		}
		sortNames(dirs)
		sortNames(files)
		for _, name := range files {
			stop, err := s.processSearchFile(ctx, dir, name, req, expression, &matches, &state)
			if err != nil {
				return false, err
			}
			if stop {
				truncated = true
				return true, nil
			}
		}
		for _, name := range dirs {
			child := filepath.Join(dir, name)
			// A replacement symlink must not turn traversal into a directory
			// symlink walk. Root still confines the subsequent open if raced.
			info, err := s.anchor.Lstat(child)
			if err != nil || !info.IsDir() {
				continue
			}
			stop, err := walk(child, depth+1)
			if stop || err != nil {
				return stop, err
			}
		}
		return false, nil
	}
	if req.MaxResults > 0 {
		if _, err := walk(root, 0); err != nil {
			return nil, err
		}
	}
	truncated = truncated || state.skippedOversize
	if collector := telemetry.FromContext(ctx); collector != nil {
		collector.SetTruncated(truncated)
	}
	next := 0
	if state.more && len(matches) > 0 {
		next = req.Offset + len(matches)
	}
	return &models.SearchResult{Matches: matches, Truncated: truncated, NextOffset: next}, nil
}

type searchState struct {
	skip, pageRoom  int
	more            bool
	remainingBytes  int64
	remainingOutput int64
	entries         int
	skippedOversize bool
}

func (s *Service) processSearchFile(ctx context.Context, dir, name string, req *models.SearchRequest, expression *regexp.Regexp, matches *[]models.SearchMatch, state *searchState) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	collector := telemetry.FromContext(ctx)
	if collector != nil {
		collector.AddFileVisited()
	}
	relative := filepath.ToSlash(filepath.Join(dir, name))
	if !matchesFilters(relative, name, req.Include, req.Exclude) {
		return false, nil
	}
	info, err := s.anchor.Lstat(relative)
	if err != nil {
		return false, nil
	}
	if info.Mode()&os.ModeSymlink != 0 {
		_, target, err := s.safeReadPath(relative)
		if err != nil {
			return false, err
		}
		info, err = s.anchor.Stat(target)
		if err != nil || info.IsDir() {
			return false, nil
		}
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	if state.remainingBytes <= 0 {
		return true, nil
	}
	data, _, err := s.readRegular(ctx, relative, min(s.limits.MaxFileBytes, state.remainingBytes))
	state.remainingBytes -= int64(len(data))
	if err != nil {
		if errors.Is(err, errReadLimit) {
			state.skippedOversize = true
			return false, nil
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		// Files may disappear or become inaccessible during a scan. Root
		// rejects raced-in escapes before reading any content.
		return false, nil
	}
	lines := strSplitLines(decodeUTF8Replace(data))
	if collector != nil {
		collector.AddFileScanned(int64(len(data)), int64(len(lines)))
	}
	for index, line := range lines {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if !expression.MatchString(line) {
			continue
		}
		if state.skip > 0 {
			state.skip--
			continue
		}
		if len(*matches) >= req.MaxResults {
			state.more = true
			return true, nil
		}
		beforeStart := max(0, index-req.Context)
		afterEnd := min(len(lines), index+1+req.Context)
		match := models.SearchMatch{
			Path: s.resultPath(relative), Line: index + 1, Text: line,
			ContextBefore: lines[beforeStart:index], ContextAfter: lines[index+1 : afterEnd],
		}
		// Avoid formatting a multi-megabyte line or context just to measure it.
		rawBytes := len(line)
		for _, text := range match.ContextBefore {
			rawBytes += len(text)
		}
		for _, text := range match.ContextAfter {
			rawBytes += len(text)
		}
		cost := pageBudget + 1
		if rawBytes <= pageBudget {
			cost = pageCost(match)
		}
		if cost > pageBudget {
			match.Preview = true
			match.ContextBefore, match.ContextAfter = []string{}, []string{}
			match.Text = line[:runeBoundary([]byte(line), min(len(line), 4096))]
			cost = pageCost(match)
		}
		if cost > state.pageRoom {
			state.more = true
			return true, nil
		}
		state.pageRoom -= cost
		encoded, err := json.Marshal(match)
		if err != nil || int64(len(encoded)) > state.remainingOutput {
			state.more = len(*matches) > 0
			return true, nil
		}
		state.remainingOutput -= int64(len(encoded))
		*matches = append(*matches, match)
		if collector != nil {
			collector.AddMatch()
		}

	}
	return false, nil
}

// sortNames mirrors Python sorted(key=lambda v: (v.casefold(), v)):
// case-insensitive primary key, byte-wise tie break.
func sortNames(names []string) {
	sort.Slice(names, func(i, j int) bool {
		li, lj := strings.ToLower(names[i]), strings.ToLower(names[j])
		if li != lj {
			return li < lj
		}
		return names[i] < names[j]
	})
}

// matchesFilters mirrors FilesystemService._matches_filters: include patterns
// are OR-matched against the relative path or the bare filename, then exclude
// patterns are applied.
func matchesFilters(path, name string, include, exclude []string) bool {
	if len(include) > 0 {
		matched := false
		for _, pattern := range include {
			if fnmatch(path, pattern) || fnmatch(name, pattern) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	for _, pattern := range exclude {
		if fnmatch(path, pattern) || fnmatch(name, pattern) {
			return false
		}
	}
	return true
}
