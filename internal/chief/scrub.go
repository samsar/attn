package chief

import (
	"regexp"
	"strings"
)

// An errand's packet goes to the chief's account, so secrets in agents'
// text are removed first, each replaced by removed: private keys, tokens
// identified by their issuers' prefixes, bearer tokens, the credentials in
// a URL, and the values of .env-style lines whose names or shapes mark them
// secret. This is a best effort: a secret written another way can pass.
// Only the count is recorded (on the errand and its card's event), never
// the values, and nothing is logged. Tool output, where secrets land most,
// never enters a packet.

// removed replaces each secret the scrubber takes out.
const removed = "[removed]"

var (
	// privateKey is a PEM private key, to its end, or to the text's end if
	// cut short.
	privateKey = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----.*?(-----END [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----|\z)`)
	// tokens match secrets by issuer prefix: Anthropic, OpenAI, GitHub,
	// GitLab, Slack, AWS access keys, Google API keys, Stripe, npm, Hugging
	// Face, and JSON web tokens.
	tokens = regexp.MustCompile(`\b(?:` + strings.Join([]string{
		`sk-ant-[A-Za-z0-9_-]{16,}`,
		`sk-(?:proj-|svcacct-|admin-)?[A-Za-z0-9_-]{20,}`,
		`gh[pousr]_[A-Za-z0-9]{30,}`,
		`github_pat_[A-Za-z0-9_]{22,}`,
		`glpat-[A-Za-z0-9_-]{20,}`,
		`xox[abposr]-[A-Za-z0-9-]{10,}`,
		`(?:AKIA|ASIA)[0-9A-Z]{16}`,
		`AIza[0-9A-Za-z_-]{35}`,
		`(?:sk|rk)_live_[0-9A-Za-z]{20,}`,
		`npm_[A-Za-z0-9]{36}`,
		`hf_[A-Za-z0-9]{30,}`,
		`eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`,
	}, "|") + `)`)
	// envLine is a .env-style setting whose capitalized name marks it secret,
	// and its value: NAME=value, export NAME=value or NAME: value, quoted or
	// bare, at a line's start or after a space, as on a command line. URL,
	// URI, DSN, CONNECTION and PWD catch database and cache URLs and
	// MYSQL_PWD, whose values often carry a password.
	envLine = regexp.MustCompile(`(?m)((?:^|\s)(?:export\s+)?[A-Z0-9_]*(?:SECRET|TOKEN|PASSWORD|PASSWD|API_?KEY|PRIVATE_?KEY|ACCESS_?KEY|CREDENTIALS?|URL|URI|DSN|CONNECTION|PWD)[A-Z0-9_]*[ \t]*[=:][ \t]*)("[^"\n]*"|'[^'\n]*'|[^\s"']+)`)
	// authLine is a .npmrc-style auth token, whose name is often lower-case
	// and follows the registry's colon: //registry/:_authToken=....
	authLine = regexp.MustCompile(`(?m)((?:^|[\s:])(?:export\s+)?[A-Za-z0-9_.-]*(?:_authToken|authToken|_auth)[A-Za-z0-9_.-]*[ \t]*[=:][ \t]*)("[^"\n]*"|'[^'\n]*'|[^\s"']+)`)
	// urlCred is the user and password in a URL's authority:
	// scheme://user:password@host.
	urlCred = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^\s/@:]+(?::[^\s/@]*)?@`)
	// bearer is an opaque bearer token after the scheme's name.
	bearer = regexp.MustCompile(`(?i)\bBearer[ \t]+[A-Za-z0-9._~+/=-]{16,}`)
)

// Scrub returns s with every secret it recognizes replaced by removed,
// and how many it replaced.
func Scrub(s string) (string, int) {
	n := 0
	s = privateKey.ReplaceAllStringFunc(s, func(string) string {
		n++
		return removed
	})
	s = tokens.ReplaceAllStringFunc(s, func(string) string {
		n++
		return removed
	})
	s = envLine.ReplaceAllStringFunc(s, func(setting string) string {
		m := envLine.FindStringSubmatch(setting)
		if m[2] == removed {
			return setting // a token already removed
		}
		n++
		return m[1] + removed
	})
	s = authLine.ReplaceAllStringFunc(s, func(setting string) string {
		m := authLine.FindStringSubmatch(setting)
		if m[2] == removed {
			return setting // a token already removed
		}
		n++
		return m[1] + removed
	})
	s = urlCred.ReplaceAllStringFunc(s, func(cred string) string {
		m := urlCred.FindStringSubmatch(cred)
		n++
		return m[1] + removed + "@"
	})
	s = bearer.ReplaceAllStringFunc(s, func(string) string {
		n++
		return removed
	})
	return s, n
}
