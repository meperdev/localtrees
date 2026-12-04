package daemon

import (
	"errors"
	"fmt"
	"net/http"
)

// Error is a daemon error with a stable machine-readable code. Clients switch
// on Code instead of matching prose: the message is for humans and may change.
type Error struct {
	Code    string
	Message string
	// Cause is the wrapped error passed with %w to errorf, if any.
	Cause error
}

// Error implements error.
func (e *Error) Error() string { return e.Message }

// Unwrap exposes the wrapped cause so errors.Is and errors.As keep working.
func (e *Error) Unwrap() error { return e.Cause }

// errorf builds a coded error. It uses fmt.Errorf so a %w argument is kept as
// the cause instead of being flattened into the message.
func errorf(code, format string, args ...any) *Error {
	wrapped := fmt.Errorf(format, args...)
	return &Error{Code: code, Message: wrapped.Error(), Cause: errors.Unwrap(wrapped)}
}

// The closed set of daemon error codes.
const (
	CodeInvalidArguments  = "invalid_arguments"
	CodeInvalidPath       = "invalid_path"
	CodeConfigInvalid     = "config_invalid"
	CodeNotInProject      = "not_in_project"
	CodeAmbiguousProject  = "ambiguous_project"
	CodeUnknownService    = "unknown_service"
	CodeServiceNotRunning = "service_not_running"
	CodeUnknownTask       = "unknown_task"
	CodeUnknownJob        = "unknown_job"
	CodeStartFailed       = "start_failed"
	CodeInternal          = "internal"
)

// codeOf returns the stable code of err, or CodeInternal for an uncoded error.
func codeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return CodeInternal
}

// statusForCode maps a code to its HTTP status.
func statusForCode(code string) int {
	switch code {
	case CodeInvalidArguments, CodeInvalidPath:
		return http.StatusBadRequest
	case CodeNotInProject, CodeUnknownService, CodeServiceNotRunning,
		CodeUnknownTask, CodeUnknownJob:
		return http.StatusNotFound
	case CodeAmbiguousProject:
		return http.StatusConflict
	case CodeConfigInvalid:
		return http.StatusUnprocessableEntity
	default: // start_failed, internal
		return http.StatusInternalServerError
	}
}

// writeErr answers with {"error": message, "code": code} and the status that
// belongs to the code.
func writeErr(w http.ResponseWriter, err error) {
	code := codeOf(err)
	writeJSON(w, statusForCode(code), map[string]any{
		"error": err.Error(),
		"code":  code,
	})
}
