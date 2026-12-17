package domain

import "errors"

var (
	// ErrNotFound indicates that the requested domain resource does not exist.
	ErrNotFound = errors.New("not found")

	// ErrValidation indicates that input failed domain invariant or format validation.
	ErrValidation = errors.New("validation failed")

	// ErrConflict indicates that the requested operation conflicts with an existing resource.
	ErrConflict = errors.New("conflict")
)
