package server

import (
	"context"

	minsherrors "minsh/client/stdio/internal/errors"
	"minsh/client/stdio/internal/filesystem"
)

func (s *Server) handlePDFInfo(ctx context.Context, project *filesystem.Service, args map[string]any) (any, error) {
	path, err := argString(args, "path")
	if err != nil {
		return nil, err
	}
	start, err := argInt(args, "start_page", 1)
	if err != nil {
		return nil, err
	}
	limit, err := argInt(args, "limit", 32)
	if err != nil {
		return nil, err
	}
	fs, path := s.filesystemForPath(project, path)
	return fs.PDFInfo(ctx, path, start, limit)
}

func (s *Server) handlePDFPages(ctx context.Context, project *filesystem.Service, args map[string]any) (any, error) {
	path, err := argString(args, "path")
	if err != nil {
		return nil, err
	}
	format, err := argStringDefault(args, "format", "text")
	if err != nil {
		return nil, err
	}
	raw, ok := args["pages"].([]any)
	if !ok || len(raw) < 1 || len(raw) > 8 {
		return nil, minsherrors.InvalidInputf("expected an array of 1..8 page numbers")
	}
	pages := make([]int, len(raw))
	for i, value := range raw {
		pages[i], err = decodeInt(value, "pages")
		if err != nil {
			return nil, err
		}
	}
	if _, ok := args["max_side"]; ok && format != "image" {
		return nil, minsherrors.InvalidInputf("max_side requires image format")
	}
	if _, ok := args["offset_chars"]; ok && (format != "text" || len(pages) != 1) {
		return nil, minsherrors.InvalidInputf("offset_chars requires a single text page")
	}
	side, err := argInt(args, "max_side", 1024)
	if err != nil {
		return nil, err
	}
	offset, err := argInt(args, "offset_chars", 0)
	if err != nil {
		return nil, err
	}
	fs, path := s.filesystemForPath(project, path)
	return fs.PDFReadPages(ctx, path, format, pages, side, offset)
}
