package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/samsar/attn/internal/model"
)

// maxHookBody caps a hook event: a few short fields.
const maxHookBody = 16 << 10

// hook takes in one hook event for the node and answers at once: the hook
// that sent it may be holding up a Claude session. Unknown fields from a
// newer hook are ignored; a newer version is refused, and the hook spools it
// for an attn that can read it.
func (s *Server) hook(w http.ResponseWriter, r *http.Request) {
	e, err := decodeHook(w, r)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	s.opts.Node.Ingest(e)
	w.WriteHeader(http.StatusAccepted)
}

func decodeHook(w http.ResponseWriter, r *http.Request) (model.HookEvent, error) {
	var e model.HookEvent
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHookBody))
	if err != nil {
		return e, fmt.Errorf("read the body: %w", err)
	}
	if err := json.Unmarshal(body, &e); err != nil {
		return e, fmt.Errorf("decode the hook event: %w", err)
	}
	switch {
	case e.V != model.HookEventVersion:
		return e, fmt.Errorf("a hook event of version %d; this daemon reads version %d", e.V, model.HookEventVersion)
	case e.Event == "":
		return e, errors.New("a hook event names its event")
	}
	return e, nil
}
