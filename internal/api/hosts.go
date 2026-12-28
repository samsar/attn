package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/textutil"
)

// Hosts is the nodes the daemon holds, its own first: internal/node/fleet's
// Fleet.
type Hosts interface {
	// For is host's node; false for a host the daemon doesn't hold.
	For(host string) (node.Node, bool)
	// Hosts is every host, local first.
	Hosts() []model.Host
}

var (
	// ErrNoHost is a host the daemon doesn't hold: one an agent ran on that
	// config.yaml no longer names, or none by that name.
	ErrNoHost = errors.New("no such host")
	// ErrNotAMachine is a host reached as config.yaml's ssh: or exec: says,
	// not a provider's machine.
	ErrNotAMachine = errors.New("not a provider's machine")
)

// NoReachError is a provider host attn has no way into now, and why: its
// provider hasn't said, or its machine isn't running.
type NoReachError struct{ Why string }

func (e *NoReachError) Error() string { return e.Why }

// Machines is the daemon's provider hosts, for the routes on a host's
// machine. Their errors are ErrNoHost, ErrNotAMachine and *NoReachError.
type Machines interface {
	// Reach is host's reach as the daemon dials it.
	Reach(host string) (provider.Reach, error)
	// Look lists host's provider now.
	Look(host string) error
	// Kept is the machines this attn made that no host holds.
	Kept() []model.KeptMachine
}

// notAnsweringRetrySeconds is the Retry-After for a host that isn't
// answering; the daemon redials it on its own.
const notAnsweringRetrySeconds = 5

// hosts is GET /v1/hosts: every host the daemon holds, local first, and how
// each is answering; and the machines attn made that none of them holds.
func (s *Server) hosts(w http.ResponseWriter, r *http.Request) {
	hosts := model.Hosts{Hosts: s.hostList()}
	if s.opts.Machines != nil {
		hosts.Kept = s.opts.Machines.Kept()
	}
	s.writeJSON(w, r, hosts)
}

// providers is GET /v1/providers: the providers built into this attn, what
// each can do, and what a form may offer of a new machine there. It runs
// no process: what a provider says of itself is in its code.
func (s *Server) providers(w http.ResponseWriter, r *http.Request) {
	out := model.Providers{Providers: make([]model.Provider, 0, len(s.opts.Providers))}
	for _, c := range s.opts.Providers {
		info, err := c.Info(r.Context())
		if err != nil {
			s.log.Warn("a provider doesn't say what it is; it is left out", "provider", c.Name(), "err", err)
			continue
		}
		p := model.Provider{Name: c.Name(), Capabilities: make([]string, 0, len(info.Capabilities))}
		for _, v := range info.Capabilities {
			p.Capabilities = append(p.Capabilities, string(v))
		}
		if p.Creates() {
			p.MaxCreated = provider.MaxCreated
		}
		for _, o := range c.Options() {
			p.Options = append(p.Options, model.ProviderOption{Name: o.Name, Kind: string(o.Kind), Words: o.Words})
		}
		out.Providers = append(out.Providers, p)
	}
	s.writeJSON(w, r, out)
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
		return nil, fmt.Errorf("%w: %s ran on %s, which config.yaml no longer names", ErrNoHost, id, host)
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
	s.log.Debug("its host isn't answering", "request_id", textutil.LogValue(requestID(r.Context())), "path", textutil.LogValue(r.URL.Path), "err", textutil.LogError(err))
	w.Header().Set("Retry-After", strconv.Itoa(notAnsweringRetrySeconds))
	writeProblem(w, r, http.StatusServiceUnavailable, problemHostNotAnswering, err.Error())
}

// nodeOfFailed answers why an agent's node couldn't be found.
func (s *Server) nodeOfFailed(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, state.ErrNotFound), errors.Is(err, ErrNoHost):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
	default:
		s.serverError(w, r, err)
	}
}

// hostReach is GET /v1/hosts/{name}/reach: a provider host's reach as the
// daemon dials it, its ssh: override where config.yaml has one, while its
// machine runs. A reach may hold a credential: it is served on the
// daemon's socket alone, and never logged.
func (s *Server) hostReach(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if thisMac(w, r, name) {
		return
	}
	if s.opts.Machines == nil {
		writeProblem(w, r, http.StatusNotFound, problemNotFound, "attn holds no host "+name)
		return
	}
	reach, err := s.opts.Machines.Reach(name)
	if err != nil {
		s.machineFailed(w, r, err)
		return
	}
	s.writeJSON(w, r, reach)
}

// lookHost is POST /v1/hosts/{name}/look: list the host's provider now,
// and again every 10 s while its machine is starting or missing, two
// minutes at most. Looks within 10 s of each other are one.
func (s *Server) lookHost(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if thisMac(w, r, name) {
		return
	}
	if s.opts.Machines == nil {
		writeProblem(w, r, http.StatusNotFound, problemNotFound, "attn holds no host "+name)
		return
	}
	if err := s.opts.Machines.Look(name); err != nil {
		s.machineFailed(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) holdHost(w http.ResponseWriter, r *http.Request) {
	changeHost(w, r, s.opts.Hold, "host_not_held")
}

func (s *Server) unholdHost(w http.ResponseWriter, r *http.Request) {
	changeHost(w, r, s.opts.Unhold, "host_not_removed")
}

func changeHost(w http.ResponseWriter, r *http.Request, change func(context.Context, string) error, code string) {
	name := r.PathValue("name")
	if thisMac(w, r, name) {
		return
	}
	if change == nil {
		writeProblem(w, r, http.StatusNotFound, problemNotFound, "host changes unavailable")
		return
	}
	if err := change(r.Context(), name); err != nil {
		writeProblem(w, r, http.StatusConflict, code, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// dialHost is POST /v1/hosts/{name}/dial: dial the host now where the
// daemon waits to, as once you logged ssh in to it. A connected host, this
// Mac among them, is left as it is, and asks while one waits are one.
func (s *Server) dialHost(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !slices.ContainsFunc(s.hostList(), func(h model.Host) bool { return h.Name == name }) {
		writeProblem(w, r, http.StatusNotFound, problemNotFound, "attn holds no host "+name)
		return
	}
	if s.opts.Hosts != nil {
		n, _ := s.opts.Hosts.For(name)
		if waits, ok := n.(redialer); ok {
			waits.Redial()
		}
	}
	w.WriteHeader(http.StatusAccepted)
}

// redialer is a node the daemon dials, and may wait to dial again: a
// remote host's (wire.Remote).
type redialer interface{ Redial() }

// thisMac answers a route on a host's machine for local, this Mac, which
// is no provider's, and reports whether it did.
func thisMac(w http.ResponseWriter, r *http.Request, name string) bool {
	if name != model.HostLocal {
		return false
	}
	writeProblem(w, r, http.StatusBadRequest, problemNotAMachine, "local is this machine, not a provider's machine")
	return true
}

// forgetHost is POST /v1/hosts/{name}/forget: you confirm a missing
// machine is gone, which ends its host's agents as gone. Refused for a
// host whose machine isn't missing.
func (s *Server) forgetHost(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	hosts := s.hostList()
	i := slices.IndexFunc(hosts, func(h model.Host) bool { return h.Name == name })
	switch {
	case i < 0:
		writeProblem(w, r, http.StatusNotFound, problemNotFound, "attn holds no host "+name)
		return
	case hosts[i].MachineState != model.MachineMissing:
		writeProblem(w, r, http.StatusConflict, problemNotMissing,
			fmt.Sprintf("%s's machine isn't missing: attn host forget takes a host whose provider lists its machine no more", name))
		return
	}
	ended, err := s.opts.State.Gone(name, s.opts.Now())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.log.Info("host forgotten: its machine is gone", "host", name, "ended", ended)
	s.writeJSON(w, r, model.HostForgotten{Host: name, Ended: ended})
}

// machineFailed answers why a route on a host's machine failed.
func (s *Server) machineFailed(w http.ResponseWriter, r *http.Request, err error) {
	noReach, held := errors.AsType[*NoReachError](err)
	switch {
	case errors.Is(err, ErrNoHost):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
	case errors.Is(err, ErrNotAMachine):
		writeProblem(w, r, http.StatusBadRequest, problemNotAMachine, err.Error()+": config.yaml gives its reach")
	case held:
		writeProblem(w, r, http.StatusConflict, problemNoReach, noReach.Why)
	default:
		s.serverError(w, r, err)
	}
}
