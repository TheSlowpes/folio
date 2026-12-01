// Copyright 2026 Carlos Munoz and the Folio Authors
// SPDX-License-Identifier: Apache-2.0

package forms

import (
	"errors"
	"fmt"
)

var (
	ErrInvalidFlattenableOptions = errors.New("forms: invalid flattenable options")
	ErrTooManyFields             = errors.New("forms: field count exceeds the limit")
	ErrUnknownField              = errors.New("forms: unknown field ID")
	ErrInvalidCheckboxValue      = errors.New("forms: checkbox value must be yes or no")
	ErrFieldValueTooLong         = errors.New("forms: field value is too long")
	ErrUnprintableFieldValue     = errors.New("forms: field value contains unprintable characters")
	ErrFieldValueDoesNotFit      = errors.New("forms: field value does not fit")
	ErrFlattenedPDFTooLarge      = errors.New("forms: flattened PDF exceeds the size limit")
)

// FieldValueError identifies a value that cannot be painted in its widget.
type FieldValueError struct {
	ID  string
	Err error
}

func (e *FieldValueError) Error() string { return fmt.Sprintf("%s: %q", e.Err, e.ID) }

func (e *FieldValueError) Unwrap() error { return e.Err }
