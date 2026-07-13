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
	ErrQuotaExceeded = errors.New("quota_exceeded")
	ErrValidation    = errors.New("validation_error")
	ErrInternal      = errors.New("internal_error")
	ErrBadRequest    = errors.New("bad_request")
)

type AppError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

type errorEnvelope struct {
	Error AppError `json:"error"`
}

func WriteError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		c.JSON(http.StatusNotFound, errorEnvelope{Error: AppError{Code: "not_found", Message: err.Error()}})
	case errors.Is(err, ErrUnauthorized):
		c.JSON(http.StatusUnauthorized, errorEnvelope{Error: AppError{Code: "unauthorized", Message: err.Error()}})
	case errors.Is(err, ErrForbidden):
		c.JSON(http.StatusForbidden, errorEnvelope{Error: AppError{Code: "forbidden", Message: err.Error()}})
	case errors.Is(err, ErrConflict):
		c.JSON(http.StatusConflict, errorEnvelope{Error: AppError{Code: "conflict", Message: err.Error()}})
	case errors.Is(err, ErrQuotaExceeded):
		c.JSON(http.StatusTooManyRequests, errorEnvelope{Error: AppError{Code: "quota_exceeded", Message: err.Error()}})
	case errors.Is(err, ErrValidation):
		c.JSON(http.StatusUnprocessableEntity, errorEnvelope{Error: AppError{Code: "validation_error", Message: err.Error()}})
	case errors.Is(err, ErrBadRequest):
		c.JSON(http.StatusBadRequest, errorEnvelope{Error: AppError{Code: "bad_request", Message: err.Error()}})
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
