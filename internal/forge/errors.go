// Package forge is the Go port of packages/forge/src (TypeScript). It adds
// Change / Issue / Bug / review / submit to a git repository, keeping all
// state inside the target repository under refs/constellation/*.
package forge

// ForgeError is forge's single error type. Exit is the process exit code the
// CLI should use when this error escapes to the top level: 1 for ordinary
// errors, 2 for "hold" (a submit precondition was not met — a rejection,
// not a bug).
type ForgeError struct {
	Kind string
	Msg  string
	Exit int
	Err  error // optional wrapped cause
}

func (e *ForgeError) Error() string { return e.Msg }

func (e *ForgeError) Unwrap() error { return e.Err }

// newError builds a ForgeError with the default exit code (1).
func newError(kind, msg string) *ForgeError {
	return &ForgeError{Kind: kind, Msg: msg, Exit: 1}
}

// newErrorExit builds a ForgeError with an explicit exit code.
func newErrorExit(kind, msg string, exit int) *ForgeError {
	return &ForgeError{Kind: kind, Msg: msg, Exit: exit}
}
