package store

import "fmt"

// Error is the common error type returned by the store component.
// Exit 2 is reserved for a deferred operation, matching the component contract.
type Error struct {
	Kind string
	Exit int
	Err  error
	Msg  string
}

func (e *Error) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Kind
}

func (e *Error) Unwrap() error {
	return e.Err
}

func newError(kind, message string) *Error {
	return &Error{Kind: kind, Exit: 1, Msg: message}
}

func wrapError(kind, message string, err error) *Error {
	return &Error{Kind: kind, Exit: 1, Err: err, Msg: fmt.Sprintf("%s: %v", message, err)}
}
