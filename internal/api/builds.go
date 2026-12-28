package api

import (
	"cmp"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// Client builds. Every attn client sends X-Attn-Build beside its User-Agent.
// For an hour the daemon keeps each client (and whom it acts for) that sent a
// build not its own, and logs each such build once, naming the client and
// actor but never a path. Logging stops after clientBuildsKept builds, so no
// client makes a line per request. GET /v1/status lists them, so attn status
// can name an attn mcp left running on an older binary, serving its own
// tools: one relaying the daemon's is never kept (logged, routes.go). So the
// chief's attn mcp kept since its desk started is one serving its own tools,
// which reloads the desk (desk.go). A malformed header is ignored.

const (
	// clientBuildsKept bounds the clients kept and the builds logged: at most an
	// attn mcp per session.
	clientBuildsKept = 64
	// clientBuildFor is how long a client is kept after its last request.
	clientBuildFor = time.Hour
)

// clientKey names a client heard from on a build: the client, its actor, and
// the build, by its file where it names one.
type clientKey struct {
	client, actor string
	build         buildKey
}

// buildKey names a build by version, commit and file.
type buildKey struct {
	version, commit string
	device          int64
	inode           uint64
}

func buildKeyOf(b model.Build) buildKey {
	return buildKey{version: b.Version, commit: b.Commit, device: b.Executable.Device, inode: b.Executable.Inode}
}

// heardBuild is a client heard on a build not the daemon's: the build, and
// its last request.
type heardBuild struct {
	build model.Build
	last  time.Time
}

// clientBuilds is the clients heard on a build other than the daemon's, and
// the builds logged; full once those reach clientBuildsKept. Safe for
// concurrent use.
type clientBuilds struct {
	own       model.Build
	ownHeader string
	log       *slog.Logger

	mu     sync.Mutex
	kept   map[clientKey]heardBuild
	logged map[buildKey]bool
	full   bool
}

func newClientBuilds(own model.Build, log *slog.Logger) *clientBuilds {
	var ownHeader string
	if h := own.Header(); func() bool { _, err := model.ParseBuild(h); return err == nil }() {
		ownHeader = h
	}
	return &clientBuilds{own: own, ownHeader: ownHeader, log: log, kept: map[clientKey]heardBuild{}, logged: map[buildKey]bool{}}
}

// needsCheck reports whether header may represent a build other than the
// daemon's own. The common case (same build or empty) avoids ParseBuild and
// middleware string allocations entirely.
func (c *clientBuilds) needsCheck(header string) bool {
	return header != "" && header != c.ownHeader
}

// heard records a request from client, acting for actor, whose header named
// its build: kept and logged once if the build isn't the daemon's and there
// is room; ignored if the header is empty or malformed.
func (c *clientBuilds) heard(header, client, actor string, now time.Time) {
	if !c.needsCheck(header) {
		return
	}
	b, err := model.ParseBuild(header)
	if err != nil || b.Same(c.own) {
		return
	}
	key := clientKey{client: client, actor: actor, build: buildKeyOf(b)}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, kept := c.kept[key]; !kept && len(c.kept) >= clientBuildsKept {
		c.forgetOldest()
	}
	c.kept[key] = heardBuild{build: b, last: now}
	switch {
	case c.logged[key.build]:
	case len(c.logged) < clientBuildsKept:
		c.logged[key.build] = true
		c.log.Info("a client of another build than the daemon's asks it", "client", textutil.LogValue(client), "actor", textutil.LogValue(actor), "version", textutil.LogValue(b.Version))
	case !c.full:
		c.full = true
		c.log.Info("clients of more builds than the daemon logs ask it: it logs no more of them", "logged", clientBuildsKept)
	}
}

// forgetOldest forgets the client with the oldest last request. Callers hold
// mu.
func (c *clientBuilds) forgetOldest() {
	var oldest clientKey
	first := true
	for k, h := range c.kept {
		if first || h.last.Before(c.kept[oldest].last) {
			oldest, first = k, false
		}
	}
	delete(c.kept, oldest)
}

// list is the clients heard from in the hour before now, most recent first.
// A client is Older when the file now at its build's path is the daemon's
// (a newer build replaced it); otherwise it runs another build.
func (c *clientBuilds) list(now time.Time) []model.ClientBuild {
	c.mu.Lock()
	maps.DeleteFunc(c.kept, func(_ clientKey, h heardBuild) bool { return now.Sub(h.last) > clientBuildFor })
	heard := slices.Collect(maps.Keys(c.kept))
	builds := maps.Clone(c.kept)
	c.mu.Unlock()
	out := make([]model.ClientBuild, 0, len(heard))
	for _, k := range heard {
		h := builds[k]
		at, err := executable.At(h.build.Executable.Path)
		out = append(out, model.ClientBuild{
			Client: k.client, Actor: k.actor, Version: h.build.Version, LastRequest: h.last,
			Older: err == nil && h.build.Executable.Known() && at.SameFile(c.own.Executable),
		})
	}
	slices.SortFunc(out, func(a, b model.ClientBuild) int {
		return cmp.Or(b.LastRequest.Compare(a.LastRequest), cmp.Compare(a.Client, b.Client), cmp.Compare(a.Actor, b.Actor))
	})
	if len(out) == 0 {
		return nil
	}
	return out
}

// heardSince reports whether client, acting for actor, was heard on a build
// not the daemon's at or after at, in the hour before now.
func (c *clientBuilds) heardSince(client, actor string, at, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, h := range c.kept {
		if k.client == client && k.actor == actor && !h.last.Before(at) && now.Sub(h.last) <= clientBuildFor {
			return true
		}
	}
	return false
}

// clients is the client builds GET /v1/status lists. The chief's attn mcp is
// listed only while the desk's serves its own tools (deskBehind), which its
// reload will fix; otherwise that attn mcp went with an ended desk, and attn
// status would promise a reload no one waits for.
func (s *Server) clients() []model.ClientBuild {
	out := s.builds.list(s.opts.Now())
	if s.deskBehind() {
		return out
	}
	out = slices.DeleteFunc(out, func(c model.ClientBuild) bool { return c.Actor == chiefActor })
	if len(out) == 0 {
		return nil
	}
	return out
}

// forget forgets every client acting for actor: the chief's attn mcp, once
// the desk's reload has started another.
func (c *clientBuilds) forget(actor string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.kept, func(k clientKey, _ heardBuild) bool { return k.actor == actor })
}
