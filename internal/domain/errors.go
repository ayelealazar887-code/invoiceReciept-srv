package domain

import "errors"

var (
	ErrNotFound          = errors.New("not found")
	ErrInvalidInput      = errors.New("invalid input")
	ErrInvalidTransition = errors.New("invalid status transition")
	ErrConflict          = errors.New("conflict")
	ErrUnsupportedType   = errors.New("unsupported file type")
	ErrFileTooLarge      = errors.New("file exceeds maximum size")
	ErrMissingOrgID      = errors.New("organization ID is required")
	ErrUnresolvedErrors  = errors.New("document has unresolved validation errors")
	ErrCurrencyMismatch  = errors.New("currency mismatch")
	ErrSchemaInvalid     = errors.New("extraction output failed schema validation")
	ErrBudgetExceeded    = errors.New("monthly LLM spending limit exceeded")
)
