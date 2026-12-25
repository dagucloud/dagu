// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// errors on building a DAG.
var (
	ErrNameTooLong                         = errors.New("name must be less than 40 characters")
	ErrNameInvalidChars                    = errors.New("name must only contain alphanumeric characters, dashes, dots, and underscores")
	ErrQueueNameInvalidChars               = errors.New("queue name must not be '.' or '..', or contain path separators or control characters")
	ErrQueueNameUnresolved                 = errors.New("queue name must not contain an unresolved ${...} reference")
	ErrQueueNameUndeclaredParam            = errors.New("queue name reads a param the DAG does not declare")
	ErrInvalidSchedule                     = errors.New("invalid schedule")
	ErrScheduleMustBeStringOrArray         = errors.New("schedule must be a string or an array of strings")
	ErrInvalidScheduleType                 = errors.New("invalid schedule type")
	ErrInvalidKeyType                      = errors.New("invalid key type")
	ErrExecutorConfigMustBeString          = errors.New("with/config key must be string")
	ErrDuplicateFunction                   = errors.New("duplicate function")
	ErrFuncParamsMismatch                  = errors.New("func params and args given to func command do not match")
	ErrInvalidStepData                     = errors.New("invalid step data")
	ErrStepNameRequired                    = errors.New("step name must be specified")
	ErrStepNameDuplicate                   = errors.New("step name must be unique")
	ErrStepNameTooLong                     = errors.New("step name must be at most 255 characters")
	ErrStepIDTooLong                       = errors.New("step ID must be at most 40 characters")
	ErrStepCommandIsRequired               = errors.New("step command is required")
	ErrStepCommandIsEmpty                  = errors.New("step command is empty")
	ErrStepCommandMustBeArrayOrString      = errors.New("step command must be an array of strings or a string")
	ErrInvalidParamValue                   = errors.New("invalid parameter value")
	ErrCallFunctionNotFound                = errors.New("call must specify a functions that exists")
	ErrNumberOfParamsMismatch              = errors.New("the number of parameters defined in the function does not match the number of parameters given")
	ErrRequiredParameterNotFound           = errors.New("required parameter not found")
	ErrScheduleKeyMustBeString             = errors.New("schedule key must be a string")
	ErrInvalidSignal                       = errors.New("invalid signal")
	ErrInvalidEnvValue                     = errors.New("env config should be map of strings or array of key=value formatted string")
	ErrArgsMustBeConvertibleToIntOrString  = errors.New("args must be convertible to either int or string")
	ErrExecutorTypeMustBeString            = errors.New("type value must be string")
	ErrExecutorConfigValueMustBeMap        = errors.New("with/config value must be a map")
	ErrExecutorHasInvalidKey               = errors.New("action config has invalid key")
	ErrExecutorConfigMustBeStringOrMap     = errors.New("action config must be string or map")
	ErrDotEnvMustBeStringOrArray           = errors.New("dotenv must be a string or an array of strings")
	ErrPreconditionMustBeArrayOrString     = errors.New("precondition must be a string or an array of strings")
	ErrPreconditionValueMustBeString       = errors.New("precondition value must be a string")
	ErrPreconditionHasInvalidKey           = errors.New("precondition has invalid key")
	ErrContinueOnOutputMustBeStringOrArray = errors.New("continueOn.Output must be a string or an array of strings")
	ErrContinueOnExitCodeMustBeIntOrArray  = errors.New("continueOn.ExitCode must be an int or an array of ints")
	ErrDependsMustBeStringOrArray          = errors.New("depends must be a string or an array of strings")
	ErrDependsNotAllowedInChainType        = errors.New("depends field is not allowed for DAGs with type 'chain'; use type 'graph' for explicit dependencies")
	ErrStepsMustBeArrayOrMap               = errors.New("steps must be an array or a map")
)

// ErrorList is just a list of errors.
// It is used to collect multiple errors in building a DAG.
type ErrorList []error

// ToStringList returns the list of errors as a slice of strings.
func (e *ErrorList) ToStringList() []string {
	errStrings := make([]string, len(*e))
	for i, err := range *e {
		errStrings[i] = err.Error()
	}
	return errStrings
}

// Error implements the error interface.
// It returns a string with all the errors separated by a semicolon.
func (e ErrorList) Error() string {
	errStrings := make([]string, len(e))
	for i, err := range e {
		errStrings[i] = err.Error()
	}
	return strings.Join(errStrings, "; ")
}

// Dedupe returns the list with repeated occurrences of the same error
// value removed, keeping first positions. Distinct errors with equal
// messages are preserved; only identical instances collapse. Values of
// non-comparable dynamic types are kept as-is.
func (e ErrorList) Dedupe() ErrorList {
	if len(e) < 2 {
		return e
	}
	result := make(ErrorList, 0, len(e))
	seen := make(map[error]struct{}, len(e))
	for _, err := range e {
		if t := reflect.TypeOf(err); t != nil && t.Comparable() {
			if _, dup := seen[err]; dup {
				continue
			}
			seen[err] = struct{}{}
		}
		result = append(result, err)
	}
	return result
}

// Unwrap implements the errors.Unwrap interface.
func (e ErrorList) Unwrap() []error {
	// If the list is empty, return nil
	if len(e) == 0 {
		return nil
	}

	// Return a copy of the underlying error slice
	// This allows errors.Is to check against each error in the list
	return e
}

// ValidationError represents an error in a specific field of the configuration
type ValidationError struct {
	Field string
	// Value is the value at fault. The message leaves out a value that holds
	// a map, since its entries can be secrets.
	Value any
	Err   error
	// Located marks an Err whose message names the place it is about, so
	// the error, and a ValidationError that wraps it directly, reads as that
	// message alone.
	Located bool
}

func (e *ValidationError) Error() string {
	if e.located() {
		return e.Err.Error()
	}
	if e.Value == nil || holdsMap(reflect.Indirect(reflect.ValueOf(e.Value))) {
		return fmt.Sprintf("field '%s': %v", e.Field, e.Err)
	}
	return fmt.Sprintf("field '%s': %v (value: %+v)", e.Field, e.Err, e.Value)
}

// holdsMap reports whether v is or contains a map, such as the with of a
// step, whose entries can hold secrets.
func holdsMap(v reflect.Value) bool {
	switch v.Kind() { //nolint:exhaustive // The other kinds print no element.
	case reflect.Map:
		return true
	case reflect.Interface:
		return holdsMap(v.Elem())
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if holdsMap(v.Index(i)) {
				return true
			}
		}
	case reflect.Struct:
		for _, field := range v.Fields() {
			if holdsMap(field) {
				return true
			}
		}
	}
	return false
}

func (e *ValidationError) Unwrap() error {
	return e.Err
}

// located reports whether Located is set on e or on the validation error
// that e wraps directly.
func (e *ValidationError) located() bool {
	if e.Located {
		return true
	}
	inner, ok := e.Err.(*ValidationError)
	return ok && inner.located()
}

// NewValidationError wraps an error with field context so other packages can build LoadError instances.
func NewValidationError(field string, value any, err error) error {
	return &ValidationError{
		Field: field,
		Value: value,
		Err:   err,
	}
}
