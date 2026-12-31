package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/samsar/attn/internal/library"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
)

// Your library: the rules, workflows and notes in attn's home, read from their
// files at each request. An item's version, a hash of its text, is its ETag,
// which a write names in If-Match.

const libraryRoute = "/v1/library/{kind}/{name}"

// maxLibraryBody caps a write: a file's text, each byte of which JSON can write
// as six.
const maxLibraryBody = 6*library.MaxBytes + 1<<10

func (s *Server) library(w http.ResponseWriter, r *http.Request) {
	l, err := s.opts.Library.List(state.CleanSearch(r.URL.Query().Get("search")))
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.writeJSON(w, r, l)
}

func (s *Server) libraryItem(w http.ResponseWriter, r *http.Request) {
	it, err := s.opts.Library.Read(r.PathValue("kind"), r.PathValue("name"))
	if err != nil {
		s.libraryFailed(w, r, err)
		return
	}
	w.Header().Set("ETag", quoted(it.Version))
	s.writeJSON(w, r, it)
}

// writeLibraryItem keeps the body's text as an item: over the version If-Match
// names, or, with none, as a new one.
func (s *Server) writeLibraryItem(w http.ResponseWriter, r *http.Request) {
	from, err := readItemVersion(r)
	var req model.LibraryWrite
	if err == nil {
		var body []byte
		if body, err = readBody(w, r, maxLibraryBody); err == nil {
			err = decodeBody(r, body, &req)
		}
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	it, err := s.opts.Library.Write(r.PathValue("kind"), r.PathValue("name"), req.Text, from)
	if err != nil {
		s.libraryFailed(w, r, err)
		return
	}
	status := http.StatusOK
	if from == "" {
		status = http.StatusCreated
	}
	w.Header().Set("ETag", quoted(it.Version))
	s.writeJSONStatus(w, r, status, it)
}

// removeLibraryItem moves an item's file to the folder of removed ones: the
// version If-Match names, or, with none, whatever is there.
func (s *Server) removeLibraryItem(w http.ResponseWriter, r *http.Request) {
	from, err := readItemVersion(r)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	to, err := s.opts.Library.Remove(r.PathValue("kind"), r.PathValue("name"), from)
	if err != nil {
		s.libraryFailed(w, r, err)
		return
	}
	s.writeJSON(w, r, model.LibraryRemoved{Path: to})
}

// libraryFailed answers what the library refuses; anything else is a server
// error.
func (s *Server) libraryFailed(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, library.ErrInvalid):
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
	case errors.Is(err, library.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
	case errors.Is(err, library.ErrChanged):
		writeProblem(w, r, http.StatusPreconditionFailed, problemLibraryChanged, err.Error())
	case errors.Is(err, library.ErrExists):
		writeProblem(w, r, http.StatusConflict, problemLibraryExists, err.Error())
	case errors.Is(err, library.ErrRefused):
		writeProblem(w, r, http.StatusConflict, problemLibraryRefused, err.Error())
	default:
		s.serverError(w, r, err)
	}
}

// readItemVersion is the version If-Match names, quoted as an ETag is; "" for
// none.
func readItemVersion(r *http.Request) (string, error) {
	match := strings.TrimSpace(r.Header.Get("If-Match"))
	if match == "" {
		return "", nil
	}
	bare, begins := strings.CutPrefix(match, `"`)
	bare, ends := strings.CutSuffix(bare, `"`)
	if !begins || !ends || bare == "" {
		return "", fmt.Errorf("If-Match must be an item's version, quoted as its ETag is, not %q", match)
	}
	return bare, nil
}

func quoted(version string) string { return `"` + version + `"` }
