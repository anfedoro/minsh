package server

import (
	"context"
	"errors"

	minsherrors "minsh/client/stdio/internal/errors"
	"minsh/client/stdio/internal/models"
	"minsh/client/stdio/internal/telemetry"
)

func classifyError(err error) string {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "cancelled"
	}
	var invalid *minsherrors.InvalidInputError
	if errors.As(err, &invalid) {
		return "invalid_input"
	}
	var notFound *minsherrors.NotFoundError
	if errors.As(err, &notFound) {
		return "not_found"
	}
	var conflict *minsherrors.ConflictError
	if errors.As(err, &conflict) {
		return "conflict"
	}
	var process *minsherrors.ProcessExecutionError
	if errors.As(err, &process) {
		return "process_execution"
	}
	return "internal"
}

func attachTelemetry(result any, snapshot telemetry.Snapshot) {
	t := &models.Telemetry{
		DurationMs: snapshot.DurationMs, EntriesVisited: snapshot.EntriesVisited,
		EntriesReturned: snapshot.EntriesReturned, FilesVisited: snapshot.FilesVisited,
		FilesScanned: snapshot.FilesScanned, BytesScanned: snapshot.BytesScanned,
		LinesScanned: snapshot.LinesScanned, MatchesReturned: snapshot.MatchesReturned,
		StdoutBytes: snapshot.StdoutBytes, StderrBytes: snapshot.StderrBytes,
	}
	switch value := result.(type) {
	case *models.PDFInfo:
		value.Telemetry = t
	case *models.PDFPages:
		value.Telemetry = t
	case *models.ImageResult:
		value.Telemetry = t
	case *models.ReadResult:
		value.Telemetry = t
	case *models.ListResult:
		value.Telemetry = t
	case *models.SearchResult:
		value.Telemetry = t
	case *models.WriteResult:
		value.Telemetry = t
	case *models.ApplyEditResult:
		value.Telemetry = t
	case *models.ProcessResult:
		value.Telemetry = t
	}
}
