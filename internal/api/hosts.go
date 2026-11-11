package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// Hosts is the nodes the daemon holds, its own first: internal/node/fleet's
// Fleet.
type Hosts interface {
	// For is host's node; false for a host the daemon doesn't hold.
	For(host string) (node.Node, bool)
	// Hosts is every host, local first.
	Hosts() []model.Host
}

// errNoHost is an agent that ran on a host the daemon no longer holds.
var errNoHost = errors.New("no such host")

// notAnsweringRetrySeconds is the Retry-After for a host that isn't
// answering; the daemon redials it on its own.
const notAnsweringRetrySeconds = 5

// hosts is GET /v1/hosts: every host the daemon holds, local first, and how
// each is answering.
func (s *Server) hosts(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, r, model.Hosts{Hosts: s.hostList()})
}

// hostList is every host, local first; just the daemon's own node when it
// holds no others.
func (s *Server) hostList() []model.Host {
	if s.opts.Hosts != nil {
		return s.opts.Hosts.Hosts()
	}
	info := s.opts.Node.Info()
	return []model.Host{{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected,
		Node: &model.HostNode{ID: info.ID, Machine: info.Host}}}
}

// nodeOf is the node of agent id's host, which reads its transcript, work
// and facts.
func (s *Server) nodeOf(id string) (node.Node, error) {
	host, err := s.opts.State.HostOf(id)
	if err != nil {
		return nil, err
	}
	if s.opts.Hosts == nil {
		return s.opts.Node, nil
	}
	n, ok := s.opts.Hosts.For(host)
	if !ok {
		return nil, fmt.Errorf("%w: %s ran on %s, which config.yaml no longer names", errNoHost, id, host)
	}
	return n, nil
}

// hostName is host's machine name from its node's handshake, else the host's
// own name until one arrives.
func (s *Server) hostName(host string) string {
	for _, h := range s.hostList() {
		if h.Name != host {
			continue
		}
		if h.Node != nil && h.Node.Machine != "" {
			return h.Node.Machine
		}
		break
	}
	return host
}

// notAnswering answers a read of an agent whose host isn't answering
// (node.ErrNotAnswering): 503 in the words its card uses, logged at debug,
// since it isn't a daemon failure and an open agent view retries every few
// seconds.
func (s *Server) notAnswering(w http.ResponseWriter, r *http.Request, err error) {
	s.log.Debug("its host isn't answering", "request_id", requestID(r.Context()), "path", r.URL.Path, "err", err)
	w.Header().Set("Retry-After", strconv.Itoa(notAnsweringRetrySeconds))
	writeProblem(w, r, http.StatusServiceUnavailable, problemHostNotAnswering, err.Error())
}

// nodeOfFailed answers why an agent's node couldn't be found.
func (s *Server) nodeOfFailed(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, state.ErrNotFound), errors.Is(err, errNoHost):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
	default:
		s.serverError(w, r, err)
	}
}
