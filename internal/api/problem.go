package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/textutil"
)

// Problem types, as RFC 7807 type URIs.
const (
	problemNotFound         = "urn:attn:problem:not-found"
	problemMethodNotAllowed = "urn:attn:problem:method-not-allowed"
	problemBadRequest       = "urn:attn:problem:bad-request"
	problemKeyReused        = "urn:attn:problem:idempotency-key-reused"
	problemProcessEnded     = model.ProblemProcessEnded
	problemConfigBlocked    = "urn:attn:problem:config-blocked"
	problemTooManyWatchers  = "urn:attn:problem:too-many-watchers"
	problemTooManyWaiting   = "urn:attn:problem:too-many-waiting"
	problemLocked           = "urn:attn:problem:locked"
	problemShuttingDown     = "urn:attn:problem:shutting-down"
	problemCantStart        = "urn:attn:problem:cant-start"
	problemExited           = "urn:attn:problem:exited"
	problemCantReply        = model.ProblemCantReply
	problemCantResume       = model.ProblemCantResume
	problemCantRestart      = model.ProblemCantRestart
	problemCantMove         = model.ProblemCantMove
	problemMovedOn          = model.ProblemMovedOn
	problemWorking          = model.ProblemWorking
	problemCantEnd          = model.ProblemCantEnd
	problemEnding           = model.ProblemEnding
	problemStaleCard        = model.ProblemStaleCard
	problemYours            = model.ProblemYours
	problemNoVersion        = "urn:attn:problem:no-version"
	problemNoHarness        = "urn:attn:problem:no-harness"
	problemChiefHome        = model.ProblemChiefHome
	problemCantStartChief   = model.ProblemCantStartChief
	problemHostNotAnswering = "urn:attn:problem:host-not-answering"
	problemHostOlder        = model.ProblemHostOlder
	problemNotSearched      = model.ProblemNotSearched
	problemTooLong          = model.ProblemTooLong
	problemSignedOut        = "urn:attn:problem:signed-out"
	problemNoHooks          = model.ProblemNoHooks
	problemBadStats         = model.ProblemBadStats
	problemSQLRefused       = model.ProblemSQLRefused
	problemSQLError         = model.ProblemSQLError
	problemMemoryFull       = model.ProblemMemoryFull
	problemForbidden        = "urn:attn:problem:forbidden"
	problemTooLarge         = "urn:attn:problem:too-large"
	problemNoTool           = model.ProblemNoTool
	problemNoActor          = model.ProblemNoActor
	problemRelayVersion     = model.ProblemRelayVersion
	problemChiefOnly        = model.ProblemChiefOnly
	problemBadProposal      = model.ProblemBadProposal
	problemDeclinedRecently = model.ProblemDeclinedRecently
	problemNotYours         = model.ProblemNotYours
	problemProposalCap      = model.ProblemProposalCap
	problemProposalEnded    = model.ProblemProposalEnded
	problemProposalStale    = model.ProblemProposalStale
	problemAnswerIsYours    = model.ProblemAnswerIsYours
	problemTaskCap          = model.ProblemTaskCap
	problemChiefOff         = model.ProblemChiefOff
	problemTaskBegun        = model.ProblemTaskBegun
	problemNoReach          = model.ProblemNoReach
	problemNotAMachine      = model.ProblemNotAMachine
	problemNotMissing       = model.ProblemNotMissing
	problemSearchOff        = model.ProblemSearchOff
	problemNoIndex          = model.ProblemNoIndex
	problemLibraryChanged   = model.ProblemLibraryChanged
	problemLibraryExists    = model.ProblemLibraryExists
	problemLibraryRefused   = model.ProblemLibraryRefused
	problemInternal         = "urn:attn:problem:internal"
)

// problemTitles are the problems' titles, but for the two that name the agent's
// harness (refuseEnding).
var problemTitles = map[string]string{
	problemNotFound:         "not found",
	problemMethodNotAllowed: "method not allowed",
	problemBadRequest:       "bad request",
	problemKeyReused:        "idempotency key reused",
	problemProcessEnded:     "its process has ended",
	problemConfigBlocked:    "config.yaml can't take the change now",
	problemTooManyWatchers:  "too many watchers",
	problemTooManyWaiting:   "too many reads waiting",
	problemLocked:           "its harness holds its sessions locked",
	problemShuttingDown:     "shutting down",
	problemCantStart:        "can't start agents here",
	problemExited:           "it exited as it started",
	problemCantReply:        "it can't take a reply now",
	problemCantResume:       "attn can't resume it",
	problemCantRestart:      "attn can't restart it now",
	problemCantMove:         "attn can't move it into its tmux now",
	problemMovedOn:          "it moved on from the turn the reply answers",
	problemCantEnd:          "attn never ends a process it didn't start",
	problemStaleCard:        "its card changed since it was read",
	problemYours:            "you wrote that field",
	problemNoVersion:        "the write names no version of the card",
	problemNoHarness:        "attn doesn't run that harness here",
	problemChiefHome:        "that is the chief of staff's home",
	problemCantStartChief:   "attn won't start the chief now",
	problemHostNotAnswering: "its host isn't answering",
	problemHostOlder:        "its host's attn is older",
	problemNotSearched:      "its harness's transcripts aren't searched",
	problemTooLong:          "the transcript is too long to search",
	problemSignedOut:        "its harness there isn't signed in",
	problemNoHooks:          "attn's hooks aren't in its harness there",
	problemBadStats:         "the stats don't take that range or key",
	problemSQLRefused:       "attn runs one SELECT or WITH statement, nothing else",
	problemSQLError:         "SQLite didn't run the statement",
	problemMemoryFull:       "memory holds no more notes now",
	problemForbidden:        "the chief can't do that",
	problemTooLarge:         "the body is too large",
	problemNoTool:           "attn mcp's tools have no such tool",
	problemNoActor:          "the daemon serves that actor no tools",
	problemRelayVersion:     "the daemon doesn't serve that relay",
	problemChiefOnly:        "only the chief does that",
	problemBadProposal:      "attn won't keep that proposal",
	problemDeclinedRecently: "the person declined that lately",
	problemNotYours:         "the person didn't write that field",
	problemProposalCap:      "past a cap on what the chief writes, proposes or says",
	problemProposalEnded:    "the proposal has ended",
	problemProposalStale:    "what the proposal was made against moved on",
	problemAnswerIsYours:    "the person answers proposals",
	problemTaskCap:          "past the tasks the chief may give in a day",
	problemChiefOff:         "the chief is off",
	problemTaskBegun:        "the task doesn't take that as it stands",
	problemNoReach:          "attn has no way into its machine now",
	problemNotAMachine:      "not a provider's machine",
	problemNotMissing:       "its machine isn't missing",
	problemSearchOff:        "conversations aren't searched",
	problemNoIndex:          "conversations can't be searched now",
	problemLibraryChanged:   "the item changed since it was read",
	problemLibraryExists:    "the library has that item already",
	problemLibraryRefused:   "attn doesn't take that file",
	problemInternal:         "internal error",
}

// writeProblem answers r with a problem of type typ. It logs nothing;
// serverError logs the server errors it reports.
func writeProblem(w http.ResponseWriter, r *http.Request, status int, typ, detail string) {
	writeTitled(w, r, status, typ, problemTitles[typ], detail)
}

// refuseEnding answers r with err, the state's refusal of done or drop over
// what becomes of the agent's process: it is working (problemWorking), or attn
// ends it already (problemEnding).
func refuseEnding(w http.ResponseWriter, r *http.Request, err error) {
	harness := ""
	if refusal, ok := errors.AsType[*state.Refusal](err); ok {
		harness = refusal.Harness
	}
	word := model.HarnessWordsOf(harness).Word
	typ, title := problemWorking, "it is working: say whether to end its "+word
	if errors.Is(err, state.ErrEnding) {
		typ, title = problemEnding, "attn is ending its "+word+" already"
	}
	writeTitled(w, r, http.StatusConflict, typ, title, err.Error())
}

func writeTitled(w http.ResponseWriter, r *http.Request, status int, typ, title, detail string) {
	p := model.Problem{
		Type:      typ,
		Title:     title,
		Status:    status,
		Detail:    detail,
		Instance:  r.URL.Path,
		RequestID: requestID(r.Context()),
	}
	body, err := json.Marshal(p)
	if err != nil {
		// A problem is strings and numbers; should that change, the status and
		// detail still reach the client.
		http.Error(w, detail, status)
		return
	}
	body = append(body, '\n')
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	writeWithDeadline(w, defaultWriteTimeout, status, body)
}

// writeWithDeadline writes status and body, setting a per-write deadline on
// connections that support ResponseController and clearing it afterwards so
// keep-alive connections are not affected.
func writeWithDeadline(w http.ResponseWriter, timeout time.Duration, status int, body []byte) {
	if timeout > 0 {
		rc := http.NewResponseController(w)
		if rc.SetWriteDeadline(time.Now().Add(timeout)) == nil {
			defer func() { _ = rc.SetWriteDeadline(time.Time{}) }()
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(body) // fails only when the client has gone
}

// serverError answers a 500 for err and logs it once with the request id
// the client also gets, since the problem is all the client sees.
func (s *Server) serverError(w http.ResponseWriter, r *http.Request, err error) {
	s.log.Error("request failed", "request_id", textutil.LogValue(requestID(r.Context())), "method", textutil.LogValue(r.Method), "path", textutil.LogValue(r.URL.Path), "err", textutil.LogError(err))
	writeProblem(w, r, http.StatusInternalServerError, problemInternal, err.Error())
}

// writeJSON answers v as JSON with 200.
func (s *Server) writeJSON(w http.ResponseWriter, r *http.Request, v any) {
	s.writeJSONStatus(w, r, http.StatusOK, v)
}

// writeJSONStatus answers v as JSON with status. It encodes before writing
// anything, so an unencodable value becomes a logged 500 rather than a
// success with a truncated body.
func (s *Server) writeJSONStatus(w http.ResponseWriter, r *http.Request, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		s.serverError(w, r, fmt.Errorf("encode response: %w", err))
		return
	}
	body = append(body, '\n')
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	writeWithDeadline(w, s.opts.WriteTimeout, status, body)
}

// writeRawJSON writes an already-encoded JSON payload without re-marshaling it.
func (s *Server) writeRawJSON(w http.ResponseWriter, status int, raw json.RawMessage) {
	body := make([]byte, len(raw)+1)
	copy(body, raw)
	body[len(raw)] = '\n'
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	writeWithDeadline(w, s.opts.WriteTimeout, status, body)
}

type requestIDKey struct{}

// clientRequestID is the shape of a request id a client may choose.
var clientRequestID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// withRequestID gives every request an id (the client's own if it sent a
// valid one) and sets it on the response and in the request's context.
func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-Id")
		if !clientRequestID.MatchString(id) {
			id = newRequestID()
		}
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id)))
	})
}

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails
	return hex.EncodeToString(b[:])
}

func requestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// recoverPanics turns a handler's panic into a 500 problem and one ERROR
// log line with the stack, instead of a dropped connection. The panic
// net/http uses to abort a response is passed on.
func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler { //nolint:errorlint // the sentinel is recovered as itself, never wrapped
				panic(v)
			}
			s.log.Error("handler panicked", "request_id", textutil.LogValue(requestID(r.Context())), "method", textutil.LogValue(r.Method), "path", textutil.LogValue(r.URL.Path),
				"panic", textutil.LogValue(fmt.Sprint(v)), "stack", string(debug.Stack()))
			writeProblem(w, r, http.StatusInternalServerError, problemInternal, "the daemon hit an internal error")
		}()
		next.ServeHTTP(w, r)
	})
}
