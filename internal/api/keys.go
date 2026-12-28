package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/safefile"
)

// maxKeysBody caps a change to the keys: a few dozen short names.
const maxKeysBody = 64 << 10

// keys serves the key map: every binding with its current keys, the reserved
// keys, and config.yaml as last read.
func (s *Server) keys(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, r, s.opts.Keys.Map())
}

// changeKeys writes a key change to config.yaml and answers the resulting
// keys. A change is news to the watch streams.
func (s *Server) changeKeys(w http.ResponseWriter, r *http.Request) {
	var c model.KeyChange
	body, err := readBody(w, r, maxKeysBody)
	if err == nil {
		err = decodeBody(r, body, &c)
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	m, err := s.opts.Keys.Change(c)
	_, problems := errors.AsType[*config.ProblemsError](err)
	switch {
	case errors.Is(err, config.ErrRefused):
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	case problems, errors.Is(err, config.ErrCantEdit), errors.Is(err, safefile.ErrChanged):
		writeProblem(w, r, http.StatusConflict, problemConfigBlocked, err.Error())
		return
	case err != nil:
		s.serverError(w, r, fmt.Errorf("change the keys: %w", err))
		return
	}
	s.Notify()
	s.writeJSON(w, r, m)
}

// readBodyTimeout bounds reading a non-streaming request body.
const readBodyTimeout = 15 * time.Second

// readBody reads at most limit bytes of r's body.
func readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	rc := http.NewResponseController(w)
	if rc.SetReadDeadline(time.Now().Add(readBodyTimeout)) == nil {
		defer func() { _ = rc.SetReadDeadline(time.Time{}) }()
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return nil, fmt.Errorf("read the body: %w", err)
	}
	return body, nil
}

// decodeBody decodes body into v: one JSON value, sent as application/json,
// with only v's fields.
func decodeBody(r *http.Request, body []byte, v any) error {
	if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType != "application/json" {
		return fmt.Errorf("the body must be application/json, not %q", mediaType)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("decode the body: %w", err)
	}
	if dec.More() {
		return errors.New("decode the body: more than one JSON value")
	}
	return nil
}
