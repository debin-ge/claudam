// Package resources holds the resource and object types shared by claudam-control
// and claudam-agent: strict parsing, canonical serialization, digests, mutability,
// step inputs, conditions and phase derivation. docs/02-resources.md is the
// authority; every table there has a data counterpart here.
package resources

import (
	"errors"
	"fmt"
)

// Error codes returned when a resource, object or action is rejected
// (02 §7.4). Spelling must match the document exactly.
const (
	CodeStaleGeneration       = "StaleGeneration"
	CodeGenerationConflict    = "GenerationConflict"
	CodeTombstoned            = "Tombstoned"
	CodeSchemaUnknownField    = "SchemaUnknownField"
	CodeSchemaMissingField    = "SchemaMissingField"
	CodeSchemaInvalidValue    = "SchemaInvalidValue"
	CodeImmutableFieldChanged = "ImmutableFieldChanged"
	CodeInvariantViolation    = "InvariantViolation"
	CodeUniquenessConflict    = "UniquenessConflict"
	CodeWrongHost             = "WrongHost"
	CodeStaleController       = "StaleController"
	CodeUnknownController     = "UnknownController"
	CodeSecretVersionConflict = "SecretVersionConflict"
	CodeSecretInUse           = "SecretInUse"
	CodeActionInProgress      = "ActionInProgress"
	CodeActionNotAllowed      = "ActionNotAllowed"
	CodeStoreChanged          = "StoreChanged"
	CodeTemplateInUse         = "TemplateInUse"
	CodeReleaseRejected       = "ReleaseRejected"

	// claudam-control public API only.
	CodeReadOnly             = "ReadOnly"
	CodeHostWriteBlocked     = "HostWriteBlocked"
	CodeIdempotencyKeyReused = "IdempotencyKeyReused"
	// Web admin (M9, 02 §7.4).
	CodeRateLimited        = "RateLimited"
	CodePreconditionFailed = "PreconditionFailed"

	// Generic codes shared by both APIs (02 §7.4).
	CodeNotFound     = "NotFound"
	CodeUnavailable  = "Unavailable"
	CodeInternal     = "Internal"
	CodeNotDeletable = "NotDeletable"
	CodeNotInTrial   = "NotInTrial"

	// claudam-control public API generic codes (02 §7.4).
	CodeUnauthorized         = "Unauthorized"
	CodeForbidden            = "Forbidden"
	CodeConfirmationRequired = "ConfirmationRequired"
	CodeConflict             = "Conflict"
)

// Error is a typed rejection. Message must never contain secret material.
type Error struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Errf builds an *Error with a formatted message.
func Errf(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// WithDetail returns e with one more detail entry.
func (e *Error) WithDetail(k string, v any) *Error {
	if e.Details == nil {
		e.Details = map[string]any{}
	}
	e.Details[k] = v
	return e
}

// CodeOf extracts the code of a rejection, or "" if err is not one.
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// AsError returns err as *Error if it is one.
func AsError(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}
