// Package errors defines MINSH domain and boundary errors.
//
// These errors carry actionable messages for tool callers. They are
// translated into MCP tool execution errors at the protocol boundary in the
// server package; they never carry stack traces or internal state.
package errors

import "fmt"

// MinshError is the base type for actionable MINSH domain and boundary errors.
type MinshError struct {
	msg string
}

func (e *MinshError) Error() string { return e.msg }

func newMinshError(format string, args ...any) *MinshError {
	return &MinshError{msg: fmt.Sprintf(format, args...)}
}

// InvalidInputError indicates an invalid tool argument.
type InvalidInputError struct{ MinshError }

// InvalidInputf creates an InvalidInputError from a format string.
func InvalidInputf(format string, args ...any) *InvalidInputError {
	return &InvalidInputError{MinshError: *newMinshError(format, args...)}
}

// WorkspaceError indicates a path or workspace boundary violation.
type WorkspaceError struct{ MinshError }

// Workspacef creates a WorkspaceError from a format string.
func Workspacef(format string, args ...any) *WorkspaceError {
	return &WorkspaceError{MinshError: *newMinshError(format, args...)}
}

// NotFoundError indicates that the requested filesystem object does not exist.
type NotFoundError struct{ MinshError }

// NotFoundf creates a NotFoundError from a format string.
func NotFoundf(format string, args ...any) *NotFoundError {
	return &NotFoundError{MinshError: *newMinshError(format, args...)}
}

// ConflictError indicates an optimistic-concurrency conflict.
type ConflictError struct{ MinshError }

// Conflictf creates a ConflictError from a format string.
func Conflictf(format string, args ...any) *ConflictError {
	return &ConflictError{MinshError: *newMinshError(format, args...)}
}

// ProcessExecutionError indicates that a process could not be launched or its cwd was invalid.
type ProcessExecutionError struct{ MinshError }

// ProcessExecutionf creates a ProcessExecutionError from a format string.
func ProcessExecutionf(format string, args ...any) *ProcessExecutionError {
	return &ProcessExecutionError{MinshError: *newMinshError(format, args...)}
}

// Unwrap methods expose the embedded base error so errors.As can match the
// MinshError type for any concrete domain error.

// Unwrap exposes the embedded base error.
func (e *InvalidInputError) Unwrap() error { return &e.MinshError }

// Unwrap exposes the embedded base error.
func (e *WorkspaceError) Unwrap() error { return &e.MinshError }

// Unwrap exposes the embedded base error.
func (e *NotFoundError) Unwrap() error { return &e.MinshError }

// Unwrap exposes the embedded base error.
func (e *ConflictError) Unwrap() error { return &e.MinshError }

// Unwrap exposes the embedded base error.
func (e *ProcessExecutionError) Unwrap() error { return &e.MinshError }
