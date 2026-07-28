package httpx

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
)

var (
	ErrNotFound      = errors.New("not_found")
	ErrUnauthorized  = errors.New("unauthorized")
	ErrForbidden     = errors.New("forbidden")
	ErrConflict      = errors.New("conflict")
	ErrGone          = errors.New("gone")
	ErrQuotaExceeded = errors.New("quota_exceeded")
	ErrValidation    = errors.New("validation_error")
	ErrInternal      = errors.New("internal_error")
	ErrBadRequest    = errors.New("bad_request")
)

// codedError attaches an explicit machine-readable code to err while
// preserving err's status bucket for errors.Is via Unwrap.
type codedError struct {
	code string
	err  error
}

func (e *codedError) Error() string { return e.err.Error() }
func (e *codedError) Unwrap() error { return e.err }

// Coded wraps err with an explicit code string. WriteError prefers this code
// over the bucket sentinel's name, so two domain errors that map to the same
// HTTP status can still report distinct machine-readable codes to clients.
// err must itself wrap one of the httpx.Err* bucket sentinels (via %w) for
// WriteError to pick the right status.
func Coded(code string, err error) error {
	return &codedError{code: code, err: err}
}

func codeOf(err error) (string, bool) {
	var ce *codedError
	if errors.As(err, &ce) {
		return ce.code, true
	}
	return "", false
}

type AppError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

type errorEnvelope struct {
	Error AppError `json:"error"`
}

func WriteError(c *gin.Context, err error) {
	code, hasCode := codeOf(err)
	pick := func(fallback string) string {
		if hasCode {
			return code
		}
		return fallback
	}

	switch {
	case errors.Is(err, ErrNotFound):
		c.JSON(http.StatusNotFound, errorEnvelope{Error: AppError{Code: pick("not_found"), Message: err.Error()}})
	case errors.Is(err, ErrUnauthorized):
		c.JSON(http.StatusUnauthorized, errorEnvelope{Error: AppError{Code: pick("unauthorized"), Message: err.Error()}})
	case errors.Is(err, ErrForbidden):
		c.JSON(http.StatusForbidden, errorEnvelope{Error: AppError{Code: pick("forbidden"), Message: err.Error()}})
	case errors.Is(err, ErrConflict):
		c.JSON(http.StatusConflict, errorEnvelope{Error: AppError{Code: pick("conflict"), Message: err.Error()}})
	case errors.Is(err, ErrGone):
		c.JSON(http.StatusGone, errorEnvelope{Error: AppError{Code: pick("gone"), Message: err.Error()}})
	case errors.Is(err, ErrQuotaExceeded):
		c.JSON(http.StatusTooManyRequests, errorEnvelope{Error: AppError{Code: pick("quota_exceeded"), Message: err.Error()}})
	case errors.Is(err, ErrValidation):
		c.JSON(http.StatusUnprocessableEntity, errorEnvelope{Error: AppError{Code: pick("validation_error"), Message: err.Error()}})
	case errors.Is(err, ErrBadRequest):
		c.JSON(http.StatusBadRequest, errorEnvelope{Error: AppError{Code: pick("bad_request"), Message: err.Error()}})
	default:
		c.JSON(http.StatusInternalServerError, errorEnvelope{Error: AppError{Code: "internal_error", Message: "an unexpected error occurred"}})
	}
}

func NotFound(c *gin.Context, msg string) {
	c.JSON(http.StatusNotFound, errorEnvelope{Error: AppError{Code: "not_found", Message: msg}})
}

func Unauthorized(c *gin.Context, msg string) {
	c.JSON(http.StatusUnauthorized, errorEnvelope{Error: AppError{Code: "unauthorized", Message: msg}})
}

func Forbidden(c *gin.Context, msg string) {
	c.JSON(http.StatusForbidden, errorEnvelope{Error: AppError{Code: "forbidden", Message: msg}})
}

func BadRequest(c *gin.Context, msg string, details any) {
	c.JSON(http.StatusBadRequest, errorEnvelope{Error: AppError{Code: "bad_request", Message: msg, Details: details}})
}

func InternalError(c *gin.Context, err error, log *slog.Logger) {
	if log != nil {
		log.Error("internal error", "error", err)
	}
	c.JSON(http.StatusInternalServerError, errorEnvelope{Error: AppError{Code: "internal_error", Message: "an unexpected error occurred"}})
}

func ValidationError(c *gin.Context, details any) {
	c.JSON(http.StatusUnprocessableEntity, errorEnvelope{Error: AppError{Code: "validation_error", Message: "validation failed", Details: details}})
}

// ServiceUnavailable writes a 503 with code "service_unavailable". Used where
// a dependency (e.g. Postgres) is unreachable and the correct client behavior
// is "retry later", not "re-authenticate" (401) or "give up" (4xx).
func ServiceUnavailable(c *gin.Context, msg string) {
	c.JSON(http.StatusServiceUnavailable, errorEnvelope{Error: AppError{Code: "service_unavailable", Message: msg}})
}

// UnauthorizedCoded writes a 401 with an explicit machine-readable code,
// distinct from the hardcoded "unauthorized" used by Unauthorized(). Used by
// middleware.RequireAuth (A2) to distinguish "account deleted/banned" from a
// plain bad/expired token, before any domain-error sentinel exists to hang a
// code on via WriteError.
func UnauthorizedCoded(c *gin.Context, code, msg string) {
	c.JSON(http.StatusUnauthorized, errorEnvelope{Error: AppError{Code: code, Message: msg}})
}
