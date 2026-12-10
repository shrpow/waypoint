package main

import (
	"errors"
	"fmt"
)

// Code is a stable machine readable error identifier. External agents match on
// it; the human readable message may change freely. A code that refuses a state change
// typed inside a node sandbox is `inside_sandbox`: nothing was written, and the rule with its
// two triggers lives in sandbox.go.
type Code string

const (
	CodeBadArgs        Code = "bad_args"
	CodeUnknownCmd     Code = "unknown_command"
	CodeNoRepo         Code = "not_a_git_repo"
	CodeOldGit         Code = "git_too_old"
	CodeNoBranch       Code = "no_branch"
	CodeStreamExists   Code = "stream_exists"
	CodeNoStream       Code = "stream_not_found"
	CodeJournal        Code = "journal_corrupt"
	CodeUnknownNode    Code = "unknown_node"
	CodeCycle          Code = "cycle"
	CodeInvariant      Code = "invariant_required"
	CodeState          Code = "invalid_state"
	CodeMerged         Code = "already_merged"
	CodeMergeTooLarge  Code = "merge_too_large"
	CodeMergeWouldDrop Code = "merge_would_drop"
	CodeSandbox        Code = "inside_sandbox"
	// CodeReported is not a failure of the tool: it is a diagnostic that printed its findings and is
	// handing the caller exit 1 for them. Nothing more is written, because the report is the output.
	CodeReported    Code = "reported"
	CodeIO          Code = "io_error"
	CodeGit         Code = "git_error"
	CodeCheckFailed Code = "check_failed"
	CodeSetup       Code = "setup_failed"
	CodeConflict    Code = "merge_conflict"
	CodeInternal    Code = "internal_error"
)

// wpError is a user facing failure carrying a code, a message and an optional
// hint. It renders either as a single line for humans or as a JSON object when
// --json was requested.
type wpError struct {
	code    Code
	message string
	hint    string
	cause   error
	// notes state what the command left behind. They are printed after the failure, because the
	// reason comes before the consequences: a reader scanning a stream of messages looks for "wp:"
	// first and for the state it produced second.
	notes []string
}

func errf(code Code, format string, args ...any) *wpError {
	return &wpError{code: code, message: fmt.Sprintf(format, args...)}
}

func (e *wpError) withHint(format string, args ...any) *wpError {
	e.hint = fmt.Sprintf(format, args...)
	return e
}

func (e *wpError) withCause(err error) *wpError {
	e.cause = err
	return e
}

func (e *wpError) withNote(format string, args ...any) *wpError {
	e.notes = append(e.notes, fmt.Sprintf(format, args...))
	return e
}

func (e *wpError) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("%s: %v", e.message, e.cause)
	}
	return e.message
}

func (e *wpError) Unwrap() error { return e.cause }

// exitCode maps an error to the process exit status (PLAN.md section 5).
func exitCode(err error) int {
	var we *wpError
	if !errors.As(err, &we) {
		return exitInternal
	}
	switch we.code {
	case CodeCheckFailed:
		return exitCheck
	case CodeInternal, CodeIO, CodeGit, CodeJournal:
		return exitInternal
	default:
		return exitUser
	}
}
