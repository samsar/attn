package wire

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

const problemPrefix = "urn:attn:node:"

// maxDetailRunes caps a problem's detail.
const maxDetailRunes = 200

// Problem names that map to no contract error.
const (
	problemBadRequest = "bad-request"
	problemNotFound   = "not-found"
	problemFailed     = "error"
)

// contractErrors maps each contract error to its problem name and status.
// Order matters: the first match wins, so an error wrapping several (a
// reply failure wraps ErrMaybeTyped among others; ErrCantStart can wrap
// ErrNoHarness) crosses as the more telling one.
var contractErrors = []struct {
	name   string
	err    error
	status int
}{
	{"maybe-typed", node.ErrMaybeTyped, http.StatusBadGateway},
	{"no-enter", node.ErrNoEnter, http.StatusConflict},
	{"not-answering", node.ErrNotAnswering, http.StatusServiceUnavailable},
	{"no-process", node.ErrNoProcess, http.StatusNotFound},
	{"no-run", node.ErrNoRun, http.StatusNotFound},
	{"no-folder", node.ErrNoFolder, http.StatusNotFound},
	{"no-harness", node.ErrNoHarness, http.StatusConflict},
	{"in-use", node.ErrInUse, http.StatusConflict},
	{"maybe-in-use", node.ErrMayBeInUse, http.StatusConflict},
	{"no-conversation", node.ErrNoConversation, http.StatusConflict},
	{"not-installed", node.ErrNotInstalled, http.StatusConflict},
	{"no-hooks", node.ErrNoHooks, http.StatusConflict},
	{"cant-start", node.ErrCantStart, http.StatusConflict},
	{"cant-begin", node.ErrCantBegin, http.StatusConflict},
	{"exited", node.ErrExited, http.StatusConflict},
	{"not-exited", node.ErrNotExited, http.StatusConflict},
	{"maybe-hung-up", node.ErrMaybeHungUp, http.StatusBadGateway},
	{"attached", node.ErrAttached, http.StatusConflict},
	{"not-ready", node.ErrNotReady, http.StatusConflict},
	{"left", node.ErrLeft, http.StatusConflict},
	{"not-begun", node.ErrNotBegun, http.StatusConflict},
	{"held", node.ErrHeld, http.StatusConflict},
	{"signed-out", node.ErrSignedOut, http.StatusConflict},
	{"no-env", node.ErrNoEnv, http.StatusConflict},
	{"busy", node.ErrBusy, http.StatusServiceUnavailable},
	{"locked", node.ErrLocked, http.StatusServiceUnavailable},
	{"bad-cursor", node.ErrBadCursor, http.StatusBadRequest},
	{"followed", node.ErrFollowed, http.StatusConflict},
	{"bad-position", node.ErrBadPosition, http.StatusBadRequest},
	{"not-searched", node.ErrNotSearched, http.StatusConflict},
	{"too-long", node.ErrTooLong, http.StatusConflict},
	{"place-not-of-file", node.ErrPlaceNotOfFile, http.StatusConflict},
	{"taken-back", node.ErrTakenBack, http.StatusConflict},
	// What a node answers a call it doesn't have.
	{problemNotFound, node.ErrOlder, http.StatusNotFound},
}

// problem is an RFC 7807 problem detail, the body of a failed call.
type problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// Error is a node's error read back from the wire. Its detail is cleaned
// and cut; it unwraps to the matching contract error, if any, so
// errors.Is works across the wire.
type Error struct {
	Detail string
	err    error
}

func (e *Error) Error() string { return e.Detail }
func (e *Error) Unwrap() error { return e.err }

func problemOf(err error) problem {
	detail := textutil.Clean(err.Error(), maxDetailRunes)
	for _, c := range contractErrors {
		if errors.Is(err, c.err) {
			return problem{Type: problemPrefix + c.name, Title: c.err.Error(), Status: c.status, Detail: detail}
		}
	}
	return problem{Type: problemPrefix + problemFailed, Title: "the node failed", Status: http.StatusInternalServerError, Detail: detail}
}

func writeProblem(w http.ResponseWriter, p problem) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.Status)
	// The status is already written; a body the client can't read is the
	// client's to report.
	_ = json.NewEncoder(w).Encode(p) //nolint:errchkjson // problem is plain strings and an int
}

// errorOf reads a problem body back into the error it was.
func errorOf(status int, body io.Reader) error {
	var p problem
	if err := json.NewDecoder(io.LimitReader(body, maxProblem)).Decode(&p); err != nil || !strings.HasPrefix(p.Type, problemPrefix) {
		return &Error{Detail: fmt.Sprintf("the node answered %d, not a problem attn reads", status)}
	}
	return p.asError(status)
}

// asError is the error p was, answered with status.
func (p problem) asError(status int) error {
	name := strings.TrimPrefix(p.Type, problemPrefix)
	detail := textutil.Clean(p.Detail, maxDetailRunes)
	for _, c := range contractErrors {
		if c.name == name {
			if detail == "" {
				detail = c.err.Error()
			}
			return &Error{Detail: detail, err: c.err}
		}
	}
	if detail == "" {
		detail = fmt.Sprintf("the node answered %d (%s)", status, textutil.Clean(name, maxDetailRunes))
	}
	return &Error{Detail: detail}
}
