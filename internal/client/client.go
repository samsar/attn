// Package client is the attn API client the TUI and the CLI share. It
// speaks HTTP over the daemon's unix socket, and knows nothing else about
// the daemon.
package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/version"
)

var (
	// ErrDaemonUnreachable means nothing answered on the socket. It wraps only
	// a failure to connect while the caller's context was live, so the daemon
	// never received the request.
	ErrDaemonUnreachable = errors.New("the attn daemon is not reachable")
	// ErrResponseTooLarge means a response body exceeded the client's cap.
	ErrResponseTooLarge = errors.New("response too large")
)

// baseURL is the URL of every request; the transport dials the socket
// whatever the host.
const baseURL = "http://attn"

const (
	maxBodyBytes    = 4 << 20
	maxProblemBytes = 64 << 10
	// healthzTimeout bounds Healthz: the daemon answers it from memory, so
	// a slower answer means nothing usable is on the socket.
	healthzTimeout = 2 * time.Second
	// requestTimeout bounds the other reads, which may wait up to 2s for a
	// fresh poll.
	requestTimeout = 10 * time.Second
	// startTimeout bounds starting a run, which the daemon answers once
	// Claude lists it, or after 8s.
	startTimeout = 15 * time.Second
	// replyTimeout bounds a reply, which the daemon answers once it has
	// polled (2s at most) and typed it (8s at most).
	replyTimeout = 15 * time.Second
	// resumeTimeout bounds resume. For an agent whose process has ended, the
	// daemon polls (2s at most), reads your login shell's environment and starts
	// its conversation again (13s at most).
	resumeTimeout = 20 * time.Second
	// sqlTimeout bounds a sql statement: the query's 5s, its wait for its turn,
	// and rebuilding the attn.db copy it reads when that is over a minute old
	// (5s more at most).
	sqlTimeout = 20 * time.Second
	// doctorTimeout bounds Doctor: the daemon runs attn doctor for 12s at
	// most before it answers.
	doctorTimeout = 15 * time.Second
	// usageTimeout bounds RefreshUsage: a harness's fetch has 65s, and one that
	// already ran as long before it.
	usageTimeout = 140 * time.Second
	// responseHeaderTimeout bounds the wait for an answer to begin, including
	// the watch stream, which has no overall timeout. A starting daemon holds
	// requests until its first poll (6s at most), so longer silence means a
	// wedged daemon. Requests the daemon holds on purpose use Client.held.
	responseHeaderTimeout = 10 * time.Second
)

// APIError is a non-2xx answer, with the problem the daemon sent.
type APIError struct {
	Status  int
	Problem model.Problem
}

// Error is the problem's message. A 500 also names the request id the
// daemon logged the failure under; other statuses aren't daemon failures
// (a 503 means try again later) and aren't logged.
func (e *APIError) Error() string {
	msg := e.Problem.Detail
	if msg == "" {
		msg = e.Problem.Title
	}
	if e.Status == http.StatusInternalServerError && e.Problem.RequestID != "" {
		return fmt.Sprintf("%s (request %s; the daemon log has more)", msg, e.Problem.RequestID)
	}
	return msg
}

// Client talks to one daemon.
type Client struct {
	http *http.Client
	// held sends requests the daemon holds longer than responseHeaderTimeout
	// before answering: reads that wait for news, a run starting, a reply being
	// typed. Each has its own timeout covering the hold.
	held *http.Client
	// userAgent names the client in the daemon's request log: attn/<version>,
	// or what As set. actor is whom the client acts for (X-Attn-Actor, set by
	// Acting). build is this attn's build (X-Attn-Build); the daemon keeps any
	// that isn't its own, so attn status can name an attn mcp on an older build.
	userAgent string
	actor     string
	build     string
}

// New returns a client for the daemon serving socketPath. It dials the
// socket for every connection and never uses a proxy.
func New(socketPath string) *Client {
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
	}
	held := transport.Clone()
	held.ResponseHeaderTimeout = 0
	return &Client{http: &http.Client{Transport: transport}, held: &http.Client{Transport: held}, userAgent: userAgent("attn"), build: thisBuild()}
}

// CloseIdleConnections closes any idle keep-alive connections held by c's
// transports. Short-lived clients (such as daemon startup probes) should call
// this when done.
func (c *Client) CloseIdleConnections() {
	if c == nil {
		return
	}
	if c.http != nil {
		c.http.CloseIdleConnections()
	}
	if c.held != nil {
		c.held.CloseIdleConnections()
	}
}

// thisBuild is this attn's build as X-Attn-Build sends it, its file read
// once; "" when attn can't find its own file.
var thisBuild = sync.OnceValue(func() string {
	exe, err := executable.Self()
	if err != nil {
		return ""
	}
	return model.Build{Version: version.Version, Commit: version.Commit, Executable: exe}.Header()
})

// As returns a copy of c, sharing its connections, that names itself as
// product (e.g. attn-mcp) instead of attn, so the daemon's log can tell
// attn mcp's requests from the board's and the hooks'.
func (c *Client) As(product string) *Client {
	named := *c
	named.userAgent = userAgent(product)
	return &named
}

// Acting returns a copy of c, sharing its connections, that says it acts for
// actor (e.g. chief) with every request. The daemon logs it, and serves the
// tool routes that actor's list; the socket is the security boundary.
func (c *Client) Acting(actor string) *Client {
	named := *c
	named.actor = actor
	return &named
}

type requestIDKey struct{}

// WithRequestID returns ctx carrying id, which each request made with it
// sends as X-Request-Id: the daemon's own reads beneath a request it serves
// carry that request's id, so its log ties them to it.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestID is the request id ctx carries (WithRequestID), "" for none.
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

func userAgent(product string) string {
	return product + "/" + version.Version
}

// Hosts is every host the daemon holds, local first, and how each is
// answering.
func (c *Client) Hosts(ctx context.Context) (model.Hosts, error) {
	var h model.Hosts
	err := c.get(ctx, requestTimeout, "/v1/hosts", &h)
	return h, err
}

// Providers is the providers built into the daemon.
func (c *Client) Providers(ctx context.Context) (model.Providers, error) {
	var p model.Providers
	err := c.get(ctx, requestTimeout, "/v1/providers", &p)
	return p, err
}

// HostReach is how the daemon reaches provider host name's machine while
// it runs: an *APIError with model.ProblemNoReach while it has no way in,
// and model.ProblemNotAMachine for an ssh: or exec: host.
func (c *Client) HostReach(ctx context.Context, name string) (provider.Reach, error) {
	var r provider.Reach
	err := c.get(ctx, requestTimeout, "/v1/hosts/"+url.PathEscape(name)+"/reach", &r)
	return r, err
}

// LookHost asks the daemon to list host name's provider now.
func (c *Client) LookHost(ctx context.Context, name string) error {
	return c.post(ctx, "/v1/hosts/"+url.PathEscape(name)+"/look", nil)
}

// HoldHost adds or replaces one connection from config.yaml.
func (c *Client) HoldHost(ctx context.Context, name string) error {
	return c.post(ctx, "/v1/hosts/"+url.PathEscape(name)+"/hold", nil)
}

// Unhold releases a host already removed from config.yaml.
func (c *Client) Unhold(ctx context.Context, name string) error {
	return c.post(ctx, "/v1/hosts/"+url.PathEscape(name)+"/unhold", nil)
}

// DialHost asks the daemon to dial host name now, where it waits to.
func (c *Client) DialHost(ctx context.Context, name string) error {
	return c.post(ctx, "/v1/hosts/"+url.PathEscape(name)+"/dial", nil)
}

// ForgetHost confirms host name's missing machine gone, which ends its
// agents.
func (c *Client) ForgetHost(ctx context.Context, name string) (model.HostForgotten, error) {
	var f model.HostForgotten
	err := c.postJSON(ctx, "/v1/hosts/"+url.PathEscape(name)+"/forget", nil, &f)
	return f, err
}

// Doctor is what attn doctor finds as the daemon runs it, at most 10s
// old; the daemon may hold it while attn doctor runs.
func (c *Client) Doctor(ctx context.Context) (model.Diagnosis, error) {
	var d model.Diagnosis
	err := c.call(ctx, c.held, doctorTimeout, http.MethodGet, "/v1/doctor", nil, nil, &d)
	return d, err
}

func (c *Client) Healthz(ctx context.Context) (model.Health, error) {
	var h model.Health
	err := c.get(ctx, healthzTimeout, "/v1/healthz", &h)
	return h, err
}

// Status reports whether the daemon can trust what it shows.
func (c *Client) Status(ctx context.Context) (model.Status, error) {
	var s model.Status
	err := c.get(ctx, requestTimeout, "/v1/status", &s)
	return s, err
}

// Board is the board view, narrowed by search's words when it has any.
func (c *Client) Board(ctx context.Context, search string) (model.Board, error) {
	var b model.Board
	err := c.get(ctx, requestTimeout, viewPath("board", search), &b)
	return b, err
}

// Archived is the agents off the board, the most recent to leave first,
// narrowed by search's words when it has any.
func (c *Client) Archived(ctx context.Context, search string) (model.Archived, error) {
	var v model.Archived
	err := c.get(ctx, requestTimeout, viewPath("archived", search), &v)
	return v, err
}

// viewPath is the path of view name, with search when non-empty.
func viewPath(name, search string) string {
	path := "/v1/views/" + name
	if search != "" {
		path += "?" + url.Values{"search": {search}}.Encode()
	}
	return path
}

// Agents is every agent in attention order.
func (c *Client) Agents(ctx context.Context) (model.AgentList, error) {
	var l model.AgentList
	err := c.get(ctx, requestTimeout, "/v1/agents", &l)
	return l, err
}

// Agent is one agent, as its own view shows it.
func (c *Client) Agent(ctx context.Context, id string) (model.AgentDetail, error) {
	var d model.AgentDetail
	err := c.get(ctx, requestTimeout, "/v1/agents/"+url.PathEscape(id), &d)
	return d, err
}

// Process is what agent id's live process and its descendants use, read
// now. The first read takes about a second while the daemon samples CPU.
func (c *Client) Process(ctx context.Context, id string) (model.Process, error) {
	var p model.Process
	err := c.get(ctx, requestTimeout, "/v1/agents/"+url.PathEscape(id)+"/process", &p)
	return p, err
}

// Transcript is a window of one of agent id's conversations, as q asks: its
// end, the records before a cursor, or those after one, which the daemon
// waits up to q.Wait for.
func (c *Client) Transcript(ctx context.Context, id string, q model.TranscriptQuery) (model.Transcript, error) {
	return c.transcript(ctx, "/v1/agents/"+url.PathEscape(id)+"/transcript", q)
}

// ConversationTranscript is a window of session, a conversation Search found,
// as Transcript is of an agent's.
func (c *Client) ConversationTranscript(ctx context.Context, session string, q model.TranscriptQuery) (model.Transcript, error) {
	q.Session = "" // the path has it
	return c.transcript(ctx, "/v1/conversations/"+url.PathEscape(session)+"/transcript", q)
}

func (c *Client) transcript(ctx context.Context, path string, q model.TranscriptQuery) (model.Transcript, error) {
	v := url.Values{}
	for name, value := range map[string]string{"host": q.Host, "session": q.Session, "item": q.Item, "before": q.Before, "after": q.After, "at": q.At} {
		if value != "" {
			v.Set(name, value)
		}
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if wait := int(q.Wait / time.Second); wait > 0 {
		v.Set("wait", strconv.Itoa(wait))
	}
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	var t model.Transcript
	err := c.call(ctx, c.held, requestTimeout+q.Wait, http.MethodGet, path, nil, nil, &t)
	return t, err
}

// Matches is the records of one of agent id's conversations that hold every word
// of q.Search.
func (c *Client) Matches(ctx context.Context, id string, q model.MatchQuery) (model.Matches, error) {
	return c.matches(ctx, "/v1/agents/"+url.PathEscape(id)+"/transcript/matches", q)
}

// ConversationMatches is the matches in session, a conversation Search found.
func (c *Client) ConversationMatches(ctx context.Context, session string, q model.MatchQuery) (model.Matches, error) {
	q.Session = ""
	return c.matches(ctx, "/v1/conversations/"+url.PathEscape(session)+"/transcript/matches", q)
}

func (c *Client) matches(ctx context.Context, path string, q model.MatchQuery) (model.Matches, error) {
	v := url.Values{"q": {q.Search}}
	for name, value := range map[string]string{"host": q.Host, "session": q.Session, "item": q.Item, "after": q.After} {
		if value != "" {
			v.Set(name, value)
		}
	}
	var m model.Matches
	err := c.call(ctx, c.held, requestTimeout, http.MethodGet, path+"?"+v.Encode(), nil, nil, &m)
	return m, err
}

// Search is the conversations where one message holds each of query's words,
// up to limit, or the daemon's most where limit is 0.
func (c *Client) Search(ctx context.Context, query string, limit int) (model.Found, error) {
	v := url.Values{"q": {query}}
	if limit > 0 {
		v.Set("limit", strconv.Itoa(limit))
	}
	var f model.Found
	err := c.get(ctx, requestTimeout, "/v1/search?"+v.Encode(), &f)
	return f, err
}

// RebuildSearch has the daemon delete the search index and build it again.
func (c *Client) RebuildSearch(ctx context.Context) (model.SearchStatus, error) {
	var s model.SearchStatus
	err := c.call(ctx, c.http, requestTimeout, http.MethodPost, "/v1/search/rebuild", nil, nil, &s)
	return s, err
}

// Conversations is every conversation of agent id, the most recent
// first.
func (c *Client) Conversations(ctx context.Context, id string) (model.Conversations, error) {
	var cs model.Conversations
	err := c.get(ctx, requestTimeout, "/v1/agents/"+url.PathEscape(id)+"/conversations", &cs)
	return cs, err
}

// Work is the background work of agent id's current conversation, the
// most recent first.
func (c *Client) Work(ctx context.Context, id string) (model.Work, error) {
	var w model.Work
	err := c.get(ctx, requestTimeout, "/v1/agents/"+url.PathEscape(id)+"/work", &w)
	return w, err
}

// Events is a page of agent id's event log, newest first: up to limit events
// before seq before, or the newest when before is 0.
func (c *Client) Events(ctx context.Context, id string, before int64, limit int) (model.AgentEvents, error) {
	v := url.Values{}
	if before > 0 {
		v.Set("before", strconv.FormatInt(before, 10))
	}
	if limit > 0 {
		v.Set("limit", strconv.Itoa(limit))
	}
	path := "/v1/agents/" + url.PathEscape(id) + "/events"
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	var e model.AgentEvents
	err := c.get(ctx, requestTimeout, path, &e)
	return e, err
}

// Card is agent id's card, each field with who wrote it. changed is judged
// against version since when given, else against the version you last saw.
func (c *Client) Card(ctx context.Context, id string, since *int64) (model.Card, error) {
	path := "/v1/agents/" + url.PathEscape(id) + "/card"
	if since != nil {
		path += "?since=" + strconv.FormatInt(*since, 10)
	}
	var card model.Card
	err := c.get(ctx, requestTimeout, path, &card)
	return card, err
}

// WriteCard writes p to agent id's card as you, at the version p names, and
// returns the card as it then is. A write at a stale version is refused
// (412), writes nothing, and is never retried.
func (c *Client) WriteCard(ctx context.Context, id string, p model.CardPatch) (model.Card, error) {
	body, err := json.Marshal(p)
	if err != nil {
		return model.Card{}, fmt.Errorf("encode the write of the card: %w", err)
	}
	var card model.Card
	err = c.call(ctx, c.http, requestTimeout, http.MethodPatch, "/v1/agents/"+url.PathEscape(id)+"/card", body,
		http.Header{"Content-Type": {"application/json"}}, &card)
	return card, err
}

// Facts is what agent id's current conversation says since you last looked,
// or since since when non-zero, to the nanosecond.
func (c *Client) Facts(ctx context.Context, id string, since time.Time) (model.Facts, error) {
	path := "/v1/agents/" + url.PathEscape(id) + "/facts"
	if !since.IsZero() {
		path += "?since=" + url.QueryEscape(since.Format(time.RFC3339Nano))
	}
	var f model.Facts
	err := c.get(ctx, requestTimeout, path, &f)
	return f, err
}

// Changes is what changed on agents after event seq after, or since a time
// when non-zero (to the nanosecond), up to limit events (0 for the daemon's
// maximum).
func (c *Client) Changes(ctx context.Context, after int64, since time.Time, limit int) (model.Changes, error) {
	v := url.Values{"after": {strconv.FormatInt(after, 10)}}
	if !since.IsZero() {
		v.Set("since", since.Format(time.RFC3339Nano))
	}
	if limit > 0 {
		v.Set("limit", strconv.Itoa(limit))
	}
	var ch model.Changes
	err := c.get(ctx, requestTimeout, "/v1/changes?"+v.Encode(), &ch)
	return ch, err
}

func (c *Client) Actions(ctx context.Context) ([]model.Action, error) {
	var l model.ActionList
	err := c.get(ctx, requestTimeout, "/v1/actions", &l)
	return l.Actions, err
}

// Keys is the key map: every binding with its current keys, the keys none
// can take, and config.yaml as the daemon last read it.
func (c *Client) Keys(ctx context.Context) (model.KeyMap, error) {
	var m model.KeyMap
	err := c.get(ctx, requestTimeout, "/v1/keys", &m)
	return m, err
}

// ChangeKeys has the daemon write change to config.yaml and returns the
// resulting keys. When the answer is lost it retries once, which is safe:
// the same change made twice changes nothing.
func (c *Client) ChangeKeys(ctx context.Context, change model.KeyChange) (model.KeyMap, error) {
	body, err := json.Marshal(change)
	if err != nil {
		return model.KeyMap{}, fmt.Errorf("encode the change to the keys: %w", err)
	}
	header := http.Header{"Content-Type": {"application/json"}}
	var m model.KeyMap
	err = c.call(ctx, c.http, requestTimeout, http.MethodPatch, "/v1/keys", body, header, &m)
	if lostAnswer(ctx, err) {
		err = c.call(ctx, c.http, requestTimeout, http.MethodPatch, "/v1/keys", body, header, &m)
	}
	return m, err
}

// Hook hands the daemon one hook event. Only ctx bounds it: the hook gives
// it a few milliseconds, then spools the event instead.
// SendHook delivers one hook event over socketPath using a lightweight
// one-shot unix socket HTTP request, avoiding Client's executable stat and
// keep-alive connection pools on the short-lived `attn hook` hot path.
func SendHook(ctx context.Context, socketPath string, e model.HookEvent) error {
	body, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode /v1/hooks: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/v1/hooks", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent("attn"))
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
		DisableKeepAlives: true,
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return transportError(ctx, err)
	}
	defer closeBody(resp)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return apiError(resp)
}

func (c *Client) Hook(ctx context.Context, e model.HookEvent) error {
	return c.post(ctx, "/v1/hooks", e)
}

// post sends v to path as JSON and expects no response body.
func (c *Client) post(ctx context.Context, path string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	resp, err := c.do(ctx, c.http, http.MethodPost, path, body, http.Header{"Content-Type": {"application/json"}})
	if err != nil {
		return err
	}
	closeBody(resp)
	return nil
}

// Usage is the usage limits of the accounts the daemon follows. An older
// daemon sends no limits, only an account's two windows: they are the
// account's one limit here, so whatever shows usage knows one shape.
func (c *Client) Usage(ctx context.Context) (model.Usage, error) {
	var u model.Usage
	if err := c.get(ctx, requestTimeout, "/v1/usage", &u); err != nil {
		return model.Usage{}, err
	}
	for i := range u.Accounts {
		if a := &u.Accounts[i]; a.Limits == nil {
			a.Limits = []model.UsageLimit{limitOfWindows(*a)}
		}
	}
	return u, nil
}

// RefreshUsage has the harnesses fetch their usage now, and says what came of
// each once all have; the daemon holds it meanwhile.
func (c *Client) RefreshUsage(ctx context.Context) (model.UsageRefresh, error) {
	var r model.UsageRefresh
	err := c.call(ctx, c.held, usageTimeout, http.MethodPost, "/v1/usage/refresh", nil, nil, &r)
	return r, err
}

// limitOfWindows is the limit a's FiveHour and SevenDay are windows of, one
// that is absent being a window without a number.
func limitOfWindows(a model.AccountUsage) model.UsageLimit {
	l := model.UsageLimit{ID: a.Harness, Windows: []model.LimitWindow{
		{Slot: "five_hour", Minutes: model.FiveHourMinutes}, {Slot: "seven_day", Minutes: model.SevenDayMinutes},
	}}
	for i, w := range []*model.UsageWindow{a.FiveHour, a.SevenDay} {
		if w != nil {
			l.Windows[i].UsedPercent, l.Windows[i].ResetsAt, l.ReportedAt = &w.UsedPercent, w.ResetsAt, w.ReportedAt
		}
	}
	return l
}

// Stats reads the stats answer name (model.StatsTime, …) for q into v, that
// answer's type (model.TimeStats, …).
func (c *Client) Stats(ctx context.Context, name string, q model.StatsQuery, v any) error {
	params := url.Values{}
	for k, val := range map[string]string{"from": q.From, "to": q.To, "project": q.Project, "agent": q.Agent} {
		if val != "" {
			params.Set(k, val)
		}
	}
	for _, b := range q.By {
		params.Add("by", b)
	}
	path := "/v1/stats/" + url.PathEscape(name)
	if len(params) > 0 {
		path += "?" + params.Encode()
	}
	return c.get(ctx, requestTimeout, path, v)
}

// SQL runs statement, one read-only SELECT or WITH, on the daemon's copy
// of attn.db.
func (c *Client) SQL(ctx context.Context, statement string) (model.SQLResult, error) {
	var res model.SQLResult
	err := c.get(ctx, sqlTimeout, "/v1/sql?"+url.Values{"q": {statement}}.Encode(), &res)
	return res, err
}

// NewIdempotencyKey is a fresh key for one action.
func NewIdempotencyKey() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Act takes action on agent id under the idempotency key, which the caller
// makes once per action (NewIdempotencyKey). When the answer is lost it
// retries once under the same key; the daemon never acts twice on one key.
// Resume may restart the agent's conversation, and answers once it has.
func (c *Client) Act(ctx context.Context, id, action string, req model.ActionRequest, key string) (model.ActionResult, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return model.ActionResult{}, fmt.Errorf("encode the %s request: %w", action, err)
	}
	path := "/v1/agents/" + url.PathEscape(id) + "/actions/" + url.PathEscape(action)
	header := http.Header{"Idempotency-Key": {key}, "Content-Type": {"application/json"}}
	hc, timeout := c.http, requestTimeout
	if action == model.ActionResume {
		hc, timeout = c.held, resumeTimeout
	}
	var res model.ActionResult
	err = c.call(ctx, hc, timeout, http.MethodPost, path, body, header, &res)
	if lostAnswer(ctx, err) {
		err = c.call(ctx, hc, timeout, http.MethodPost, path, body, header, &res)
	}
	return res, err
}

// StartRun has the daemon start Claude as req asks, as a run attn hosts,
// under an idempotency key made once per run. The daemon answers once Claude
// lists the session, or after a few seconds. A lost answer is retried once
// under the same key, so the run starts once.
func (c *Client) StartRun(ctx context.Context, req model.RunRequest, key string) (model.RunResult, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return model.RunResult{}, fmt.Errorf("encode the run: %w", err)
	}
	header := http.Header{"Idempotency-Key": {key}, "Content-Type": {"application/json"}}
	var res model.RunResult
	err = c.call(ctx, c.held, startTimeout, http.MethodPost, "/v1/runs", body, header, &res)
	if lostAnswer(ctx, err) {
		err = c.call(ctx, c.held, startTimeout, http.MethodPost, "/v1/runs", body, header, &res)
	}
	return res, err
}

// Chief is the chief of staff's desk: whether it runs, its agent, and why
// attn can't start it, when it can't.
func (c *Client) Chief(ctx context.Context) (model.Chief, error) {
	var ch model.Chief
	err := c.get(ctx, requestTimeout, "/v1/chief", &ch)
	return ch, err
}

// ChiefErrands is a page of the chief's card errands, newest first: up to
// limit (0 for the daemon's default) older than errand before ("" for the
// newest), with the day's count and spend, pause reasons, and the agents
// judged stuck.
func (c *Client) ChiefErrands(ctx context.Context, before string, limit int) (model.Errands, error) {
	v := url.Values{}
	if before != "" {
		v.Set("before", before)
	}
	if limit > 0 {
		v.Set("limit", strconv.Itoa(limit))
	}
	path := "/v1/chief/errands"
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	var e model.Errands
	err := c.get(ctx, requestTimeout, path, &e)
	return e, err
}

// StartChief has the daemon start the chief's desk as req says, under an
// idempotency key made once per start, or returns the running one. The
// daemon answers once the harness lists it, or after a few seconds. A lost
// answer is retried once under the same key, which then finds the desk
// running.
func (c *Client) StartChief(ctx context.Context, req model.ChiefRequest, key string) (model.Chief, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return model.Chief{}, fmt.Errorf("encode the request: %w", err)
	}
	header := http.Header{"Idempotency-Key": {key}, "Content-Type": {"application/json"}}
	var ch model.Chief
	err = c.call(ctx, c.held, resumeTimeout, http.MethodPost, "/v1/chief", body, header, &ch)
	if lostAnswer(ctx, err) {
		err = c.call(ctx, c.held, resumeTimeout, http.MethodPost, "/v1/chief", body, header, &ch)
	}
	return ch, err
}

// Reply has the daemon type req at agent id's prompt, under an idempotency
// key made once per reply, and returns the operation once typed: sent, or
// failed or unconfirmed. A lost answer is retried once under the same key;
// the daemon never types a reply twice.
func (c *Client) Reply(ctx context.Context, id string, req model.ReplyRequest, key string) (model.Operation, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return model.Operation{}, fmt.Errorf("encode the reply: %w", err)
	}
	path := "/v1/agents/" + url.PathEscape(id) + "/replies"
	header := http.Header{"Idempotency-Key": {key}, "Content-Type": {"application/json"}}
	var op model.Operation
	err = c.call(ctx, c.held, replyTimeout, http.MethodPost, path, body, header, &op)
	if lostAnswer(ctx, err) {
		err = c.call(ctx, c.held, replyTimeout, http.MethodPost, path, body, header, &op)
	}
	return op, err
}

// Restart has the daemon restart agent id's Claude, one it hosts, onto the
// installed version, saving first unless req says not to, under an
// idempotency key made once per restart. It returns the operation, which
// waits for the agent's safe point and GET /v1/operations follows. A lost
// answer is retried once under the same key.
func (c *Client) Restart(ctx context.Context, id string, req model.RestartRequest, key string) (model.Operation, error) {
	var op model.Operation
	err := c.restart(ctx, "/v1/agents/"+url.PathEscape(id)+"/restart", req, key, &op)
	return op, err
}

// RestartAll restarts, as Restart does, every agent the daemon hosts on an
// older Claude than the installed one, if none is open.
func (c *Client) RestartAll(ctx context.Context, req model.RestartRequest, key string) (model.Restarts, error) {
	var rs model.Restarts
	err := c.restart(ctx, "/v1/restarts", req, key, &rs)
	return rs, err
}

// restart posts req to path under key into out, retrying once under the
// same key when the answer is lost.
func (c *Client) restart(ctx context.Context, path string, req model.RestartRequest, key string, out any) error {
	body, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode the restart: %w", err)
	}
	header := http.Header{"Idempotency-Key": {key}, "Content-Type": {"application/json"}}
	err = c.call(ctx, c.http, requestTimeout, http.MethodPost, path, body, header, out)
	if lostAnswer(ctx, err) {
		err = c.call(ctx, c.http, requestTimeout, http.MethodPost, path, body, header, out)
	}
	return err
}

// CancelRestart has the daemon cancel agent id's open restart while it waits
// or saves, returning the skipped operation. It isn't retried: a second call
// finds none open.
func (c *Client) CancelRestart(ctx context.Context, id string) (model.Operation, error) {
	var op model.Operation
	err := c.call(ctx, c.http, requestTimeout, http.MethodDelete, "/v1/agents/"+url.PathEscape(id)+"/restart", nil, nil, &op)
	return op, err
}

// MovePreview is what moving agent id into attn's tmux now would leave
// behind: the variables its Claude started with that your login shell's
// environment lacks or sets differently. Reading the login shell takes a
// moment.
func (c *Client) MovePreview(ctx context.Context, id string) (model.MovePreview, error) {
	var p model.MovePreview
	err := c.get(ctx, moveTimeout, "/v1/agents/"+url.PathEscape(id)+"/move", &p)
	return p, err
}

// moveTimeout bounds MovePreview: the daemon's own 8s bound, plus a margin.
const moveTimeout = 10 * time.Second

// Move has the daemon move agent id, a session you started, into its tmux
// once its turn is done and nothing runs in the background or waits on you.
// It returns the waiting operation, and retries once under the same key when
// the answer is lost.
func (c *Client) Move(ctx context.Context, id, key string) (model.Operation, error) {
	path := "/v1/agents/" + url.PathEscape(id) + "/move"
	header := http.Header{"Idempotency-Key": {key}}
	var op model.Operation
	err := c.call(ctx, c.http, requestTimeout, http.MethodPost, path, nil, header, &op)
	if lostAnswer(ctx, err) {
		err = c.call(ctx, c.http, requestTimeout, http.MethodPost, path, nil, header, &op)
	}
	return op, err
}

// CancelMove has the daemon cancel agent id's open move while it waits,
// returning the skipped operation. It isn't retried: a second call finds
// none open.
func (c *Client) CancelMove(ctx context.Context, id string) (model.Operation, error) {
	var op model.Operation
	err := c.call(ctx, c.http, requestTimeout, http.MethodDelete, "/v1/agents/"+url.PathEscape(id)+"/move", nil, nil, &op)
	return op, err
}

// Operation is operation id as it is now or, with wait, once it has ended,
// waiting up to wait (20s at most).
func (c *Client) Operation(ctx context.Context, id string, wait time.Duration) (model.Operation, error) {
	path := "/v1/operations/" + url.PathEscape(id)
	if s := int(wait / time.Second); s > 0 {
		path += "?wait=" + strconv.Itoa(s)
	}
	var op model.Operation
	err := c.call(ctx, c.held, requestTimeout+wait, http.MethodGet, path, nil, nil, &op)
	return op, err
}

// lostAnswer reports whether err leaves unknown whether the daemon got the
// request: anything but a refused connection, an answer, or the caller
// giving up.
func lostAnswer(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil || errors.Is(err, ErrDaemonUnreachable) {
		return false
	}
	_, answered := errors.AsType[*APIError](err)
	return !answered
}

func (c *Client) get(ctx context.Context, timeout time.Duration, path string, v any) error {
	return c.call(ctx, c.http, timeout, http.MethodGet, path, nil, nil, v)
}

// call sends one request through hc within timeout and decodes a 2xx answer
// into v.
func (c *Client) call(ctx context.Context, hc *http.Client, timeout time.Duration, method, path string, body []byte, header http.Header, v any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := c.do(ctx, hc, method, path, body, header)
	if err != nil {
		return err
	}
	defer closeBody(resp)
	return decodeAnswer(resp, withoutQuery(path), v)
}

// decodeAnswer decodes a 2xx answer's body, read up to maxBodyBytes, into
// v.
func decodeAnswer(resp *http.Response, path string, v any) error {
	b, err := readAnswer(resp, path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		if ended := resp.Request.Context().Err(); ended != nil && !json.Valid(b) {
			err = ended // it was cut short
		}
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}

// readAnswer reads a 2xx answer's body, up to maxBodyBytes.
func readAnswer(resp *http.Response, path string) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(b) > maxBodyBytes {
		return nil, fmt.Errorf("%w: %s is over %d bytes", ErrResponseTooLarge, path, maxBodyBytes)
	}
	return b, nil
}

// do sends a request through hc and returns a 2xx response; anything else
// is an error.
func (c *Client) do(ctx context.Context, hc *http.Client, method, path string, body []byte, header http.Header) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.userAgent)
	if c.actor != "" {
		req.Header.Set("X-Attn-Actor", c.actor)
	}
	if c.build != "" {
		req.Header.Set(model.BuildHeader, c.build)
	}
	if id := RequestID(ctx); id != "" {
		req.Header.Set("X-Request-Id", id)
	}
	maps.Copy(req.Header, header)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, transportError(ctx, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer closeBody(resp)
		return nil, apiError(resp)
	}
	return resp, nil
}

// withoutQuery is a path or URL as an error names it: its query may hold the
// words searched for.
func withoutQuery(path string) string {
	path, _, _ = strings.Cut(path, "?")
	return path
}

// transportError marks a failure to connect as ErrDaemonUnreachable and
// leaves any other error as is, so a deadline still matches
// context.DeadlineExceeded.
func transportError(ctx context.Context, err error) error {
	if u, ok := errors.AsType[*url.Error](err); ok {
		u.URL = withoutQuery(u.URL)
	}
	if opErr, ok := errors.AsType[*net.OpError](err); ok && opErr.Op == "dial" && ctx.Err() == nil {
		return fmt.Errorf("%w: %w", ErrDaemonUnreachable, err)
	}
	return err
}

// apiError reads a non-2xx answer: its problem when it sent one, else its
// status text.
func apiError(resp *http.Response) error {
	e := &APIError{Status: resp.StatusCode, Problem: model.Problem{Status: resp.StatusCode, Title: http.StatusText(resp.StatusCode)}}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxProblemBytes))
	if err != nil {
		return e
	}
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	var p model.Problem
	if mediaType == "application/problem+json" && json.Unmarshal(body, &p) == nil {
		e.Problem = p
	}
	return e
}

// closeBody drains the rest of a body, up to a limit, so the connection can
// be reused, then closes it.
func closeBody(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxProblemBytes)) // best effort: a failed drain only costs the connection
	resp.Body.Close()
}

// Memory is the chief's memory at a glance: each scope's notes, the
// summaries due, and why its compactor waits.
func (c *Client) Memory(ctx context.Context) (model.Memory, error) {
	var m model.Memory
	err := c.get(ctx, requestTimeout, "/v1/memory", &m)
	return m, err
}

// MemoryWake is the view of memory a desk begins from, with project's
// beside yours where named ("" for none), in lines lines (0 for 96).
func (c *Client) MemoryWake(ctx context.Context, project string, lines int) (model.MemoryWake, error) {
	v := url.Values{}
	if project != "" {
		v.Set("project", project)
	}
	if lines > 0 {
		v.Set("lines", strconv.Itoa(lines))
	}
	var w model.MemoryWake
	err := c.get(ctx, requestTimeout, withQuery("/v1/memory/wake", v), &w)
	return w, err
}

// MemoryNotes is memory's notes, newest first: those matching q's words
// where given.
func (c *Client) MemoryNotes(ctx context.Context, q model.NotesQuery) (model.MemoryNotes, error) {
	v := url.Values{}
	for name, value := range map[string]string{"q": q.Q, "scope": q.Scope, "before": q.Before} {
		if value != "" {
			v.Set(name, value)
		}
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	var n model.MemoryNotes
	err := c.get(ctx, requestTimeout, withQuery("/v1/memory/notes", v), &n)
	return n, err
}

// MemoryZoom is a summary's two halves.
func (c *Client) MemoryZoom(ctx context.Context, scope string, level, idx int) (model.MemoryZoom, error) {
	v := url.Values{"scope": {scope}, "level": {strconv.Itoa(level)}, "idx": {strconv.Itoa(idx)}}
	var z model.MemoryZoom
	err := c.get(ctx, requestTimeout, withQuery("/v1/memory/zoom", v), &z)
	return z, err
}

// AddNote keeps a note, as the chief where the client acts for it, else as
// you.
func (c *Client) AddNote(ctx context.Context, req model.NoteRequest) (model.NoteAnswer, error) {
	var a model.NoteAnswer
	err := c.postJSON(ctx, "/v1/memory/notes", req, &a)
	return a, err
}

// Forget forgets a note, a scope whole, or every note.
func (c *Client) Forget(ctx context.Context, req model.ForgetRequest) (model.Forgotten, error) {
	var f model.Forgotten
	err := c.postJSON(ctx, "/v1/memory/forget", req, &f)
	return f, err
}

// postJSON posts req as JSON to path and decodes the answer into v.
func (c *Client) postJSON(ctx context.Context, path string, req, v any) error {
	body, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	return c.call(ctx, c.http, requestTimeout, http.MethodPost, path, body, http.Header{"Content-Type": {"application/json"}}, v)
}

// withQuery is path with v's query, where it has one.
func withQuery(path string, v url.Values) string {
	if len(v) == 0 {
		return path
	}
	return path + "?" + v.Encode()
}

// Proposals is a page of the chief's proposals, newest first.
func (c *Client) Proposals(ctx context.Context, q model.ProposalsQuery) (model.Proposals, error) {
	v := url.Values{}
	for name, value := range map[string]string{"state": q.State, "agent": q.Agent, "before": q.Before} {
		if value != "" {
			v.Set(name, value)
		}
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	var p model.Proposals
	err := c.get(ctx, requestTimeout, withQuery("/v1/proposals", v), &p)
	return p, err
}

// Propose makes a proposal, which the daemon takes from the chief alone.
func (c *Client) Propose(ctx context.Context, req model.ProposeRequest) (model.Proposed, error) {
	var p model.Proposed
	err := c.postJSON(ctx, "/v1/proposals", req, &p)
	return p, err
}

// AcceptProposal does what proposal id shows, as you.
func (c *Client) AcceptProposal(ctx context.Context, id string, req model.AcceptRequest) (model.ProposalAnswer, error) {
	var a model.ProposalAnswer
	err := c.postJSON(ctx, "/v1/proposals/"+url.PathEscape(id)+"/accept", req, &a)
	return a, err
}

// DeclineProposal declines proposal id.
func (c *Client) DeclineProposal(ctx context.Context, id string) (model.ProposalAnswer, error) {
	var a model.ProposalAnswer
	err := c.call(ctx, c.http, requestTimeout, http.MethodPost, "/v1/proposals/"+url.PathEscape(id)+"/decline", nil, nil, &a)
	return a, err
}
