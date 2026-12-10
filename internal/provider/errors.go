package provider

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/samsar/attn/internal/textutil"
)

// ErrorType is what kind of failure a provider's call met, which callers
// branch on.
type ErrorType string

const (
	// NeedsYou: a sign-in, a key or a choice only a person can make.
	NeedsYou ErrorType = "needs-you"
	// NotFound: the provider has no such machine.
	NotFound ErrorType = "not-found"
	// Unsupported: the provider has no such verb.
	Unsupported ErrorType = "unsupported"
	// Busy: the machine is changing already.
	Busy ErrorType = "busy"
	// Limit: a quota or rate limit, asked again after RetryAfter where the
	// provider gives it.
	Limit ErrorType = "limit"
	// Transient: worth asking again soon.
	Transient ErrorType = "transient"
	// Refused: the provider won't, and asking again won't change that.
	Refused ErrorType = "refused"
	// Broken: the provider itself failed: no answer, one attn can't use, an
	// error of no type, or none within its time.
	Broken ErrorType = "broken"
)

// errorTypes are the types a provider may answer with.
var errorTypes = []ErrorType{NeedsYou, NotFound, Unsupported, Busy, Limit, Transient, Refused, Broken}

// Error is a provider's call failing: its type, why in the provider's words
// (redacted once it has passed through Calls), and for a limit, when to
// ask again.
type Error struct {
	Type       ErrorType
	Why        string
	RetryAfter time.Duration
}

func (e *Error) Error() string { return cmp.Or(e.Why, string(e.Type)) }

// TypeOf is err's type: an *Error's own where attn knows it, none for
// no error, a call its caller ended or one that got no slot, and broken
// for any other error, an *Error of no type or one attn doesn't know
// included, so only those read as none.
func TypeOf(err error) ErrorType {
	if e, ok := errors.AsType[*Error](err); ok {
		if !slices.Contains(errorTypes, e.Type) {
			return Broken
		}
		return e.Type
	}
	if err == nil || errors.Is(err, ErrNoSlot) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ""
	}
	return Broken
}

// typed is err as an *Error of a type attn knows, its why redacted:
// broken for an error of no type, or of a type attn doesn't know.
func typed(err error) *Error {
	e, ok := errors.AsType[*Error](err)
	if !ok || !slices.Contains(errorTypes, e.Type) {
		return &Error{Type: Broken, Why: Redact(err.Error())}
	}
	return &Error{Type: e.Type, Why: Redact(e.Why), RetryAfter: e.RetryAfter}
}

// maxWhyRunes caps a provider's why.
const maxWhyRunes = 200

// redacted is what stands in for a secret.
const redacted = "[redacted]"

// sensitiveName is a key or flag whose value is a secret, by its last word:
// token, key, secret, password or passwd, after any words joined by _ or -
// (api_key, x-api-key, access_token, client_secret), or apikey,
// accesstoken or authtoken. A name that only ends in one (monkey) isn't.
const sensitiveName = `(?:[a-z0-9]+[_-])*(?:api_?key|access_?token|auth_?token|token|key|secret|password|passwd)`

// keyStart is what may come before a key: the start, a space, or what
// opens or separates JSON, YAML, a query or a list. Never a / or a ., so
// a file named token in a path is no key.
const keyStart = `(?:^|[\s{,;(\[?&])`

// secrets are what Redact takes out, in order, each with what stands in its
// place:
//   - an Authorization header's credentials, its scheme (Basic, Bearer)
//     kept;
//   - a bearer token;
//   - a URL's user:pass@, to the last @ before its host, as a password may
//     hold one;
//   - the value of a flag by a secret's name (--token x, --password=x,
//     --api-key x);
//   - the value of a key by a secret's name, after = or :, as JSON, YAML,
//     a query or the environment give it (token=x, "token":"x",
//     api_key: x, password = x), its quotes kept.
//
// Redact then takes out long runs of base64 or hex (redactRun).
var secrets = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`(?i)(\b(?:proxy-)?authorization["']?\s*[:=]\s*["']?(?:[a-z]+\s+)?)[^\s"',;]+`), "${1}" + redacted},
	{regexp.MustCompile(`(?i)\bbearer\s+\S+`), "Bearer " + redacted},
	{regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^\s/?#]*:[^\s/?#]*@`), "${1}" + redacted + "@"},
	{regexp.MustCompile(`(?i)(--` + sensitiveName + `(?:=|\s+))(?:"[^"]*"|'[^']*'|[^\s"']+)`), "${1}" + redacted},
	{regexp.MustCompile(`(?i)(` + keyStart + `["']?` + sensitiveName + `["']?\s*[:=]\s*)"[^"]*"`), "${1}\"" + redacted + "\""},
	{regexp.MustCompile(`(?i)(` + keyStart + `["']?` + sensitiveName + `["']?\s*[:=]\s*)'[^']*'`), "${1}'" + redacted + "'"},
	{regexp.MustCompile(`(?i)(` + keyStart + `["']?` + sensitiveName + `["']?\s*[:=]\s*)[^\s"',;&}\]]+`), "${1}" + redacted},
}

// longRun is a run of 32 or more base64 or hex characters, / included so
// a path is seen whole.
var longRun = regexp.MustCompile(`[A-Za-z0-9+/=_-]{32,}`)

// minSecretRunes is how long a run must be to be taken for a secret by its
// look alone.
const minSecretRunes = 32

// redactRun takes a long run out, unless it holds a /, in which case it is
// a path and only a part of it that looks made, not named, is: 32 or more
// characters, letters and digits mixed. A long name in a path stays.
func redactRun(run string) string {
	if !strings.Contains(run, "/") {
		return redacted
	}
	parts := strings.Split(run, "/")
	for i, part := range parts {
		if len(part) >= minSecretRunes && strings.ContainsFunc(part, unicode.IsDigit) && strings.ContainsFunc(part, unicode.IsLetter) {
			parts[i] = redacted
		}
	}
	return strings.Join(parts, "/")
}

// Redact makes s, a provider's words, fit to log, show and serve: cleaned
// for a terminal, every secret it recognizes replaced, then cut to 200
// runes. The cut comes last, so a secret it would split is still caught.
func Redact(s string) string {
	s = textutil.Clean(s, 0)
	for _, secret := range secrets {
		s = secret.re.ReplaceAllString(s, secret.with)
	}
	s = longRun.ReplaceAllStringFunc(s, redactRun)
	return textutil.Clean(s, maxWhyRunes)
}
