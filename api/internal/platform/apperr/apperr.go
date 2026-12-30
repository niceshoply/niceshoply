// Package apperr 定义统一应用错误与错误码（contracts/CONVENTIONS.md）。
package apperr

import (
	"errors"
	"fmt"
	"net/http"
)

// 错误码常量（与 contracts/CONVENTIONS.md 一致）。
const (
	CodeUnauthenticated    = "AUTH_UNAUTHENTICATED"
	CodeTokenExpired       = "AUTH_TOKEN_EXPIRED"
	CodeForbidden          = "AUTH_FORBIDDEN"
	CodeInsufficientScope  = "AUTH_INSUFFICIENT_SCOPE"
	CodeValidationFailed   = "VALIDATION_FAILED"
	CodeRequiredField      = "VALIDATION_REQUIRED_FIELD"
	CodeInvalidFormat      = "VALIDATION_INVALID_FORMAT"
	CodeOutOfRange         = "VALIDATION_OUT_OF_RANGE"
	CodeUnsupportedValue   = "VALIDATION_UNSUPPORTED_VALUE"
	CodeConflictVersion    = "CONFLICT_VERSION"
	CodeConflictDuplicate  = "CONFLICT_DUPLICATE"
	CodeConflictIdempotent = "CONFLICT_IDEMPOTENCY"
	CodeConflictState      = "CONFLICT_STATE"
	CodeStockUnavailable   = "STOCK_UNAVAILABLE"
	CodePriceChanged       = "PRICE_CHANGED"
	CodeNotFound           = "NOT_FOUND"
	CodeRateLimited        = "RATE_LIMITED"
	CodeUpstream           = "UPSTREAM_UNAVAILABLE"
	CodeInternal           = "INTERNAL_ERROR"
)

// Detail 错误明细。
type Detail struct {
	Field  string `json:"field,omitempty"`
	Reason string `json:"reason"`
}

// Error 应用错误。
type Error struct {
	Code    string
	Message string
	Details []Detail
	Status  int
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %s", e.Code, e.Message) }

func statusFor(code string) int {
	switch code {
	case CodeUnauthenticated, CodeTokenExpired:
		return http.StatusUnauthorized
	case CodeForbidden, CodeInsufficientScope:
		return http.StatusForbidden
	case CodeValidationFailed, CodeRequiredField, CodeInvalidFormat:
		return http.StatusBadRequest
	case CodeOutOfRange, CodeUnsupportedValue:
		return http.StatusUnprocessableEntity
	case CodeConflictVersion, CodeConflictDuplicate, CodeConflictIdempotent, CodeConflictState, CodeStockUnavailable, CodePriceChanged:
		return http.StatusConflict
	case CodeNotFound:
		return http.StatusNotFound
	case CodeRateLimited:
		return http.StatusTooManyRequests
	case CodeUpstream:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// New 创建错误。message 为空时使用默认消息。
func New(code, message string, details ...Detail) *Error {
	if message == "" {
		message = code
	}
	return &Error{Code: code, Message: message, Details: details, Status: statusFor(code)}
}

func Validation(field, reason string) *Error {
	return New(CodeValidationFailed, "request validation failed", Detail{Field: field, Reason: reason})
}

func Required(field string) *Error {
	return New(CodeRequiredField, "required field missing", Detail{Field: field, Reason: "required"})
}

func InvalidFormat(field, reason string) *Error {
	return New(CodeInvalidFormat, "invalid format", Detail{Field: field, Reason: reason})
}

func NotFound(msg string) *Error {
	if msg == "" {
		msg = "resource not found"
	}
	return New(CodeNotFound, msg)
}

func Conflict(code, msg string) *Error { return New(code, msg) }

// As 提取应用错误；非应用错误返回 nil。
func As(err error) *Error {
	var ae *Error
	if errors.As(err, &ae) {
		return ae
	}
	return nil
}
