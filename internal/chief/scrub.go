package chief

import (
	"regexp"
	"strings"
)

// An errand's packet goes to the chief's account, so secrets in agents'
// text are removed first, each replaced by removed: private keys, tokens
// identified by their issuers' prefixes, authorization values (Bearer,
// Basic, Token and the like), the credentials in a URL, API key headers,
// and the values of .env-style lines whose names or shapes mark them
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
	// GitLab, Slack, AWS access keys, Google, Stripe, npm, Hugging Face,
	// SendGrid, DigitalOcean, Shopify, PyPI, Vault, Doppler, Supabase, and
	// JSON web tokens.
	tokens = regexp.MustCompile(`\b(?:` + strings.Join([]string{
		`sk-ant-[A-Za-z0-9_-]{16,}`,
		`sk-(?:proj-|svcacct-|admin-)?[A-Za-z0-9_-]{20,}`,
		`gh[pousr]_[A-Za-z0-9]{30,}`,
		`github_pat_[A-Za-z0-9_]{22,}`,
		`glpat-[A-Za-z0-9_-]{20,}`,
		`glrt-[A-Za-z0-9_-]{20,}`,
		`glptt-[A-Za-z0-9_-]{20,}`,
		`xox[abposr]-[A-Za-z0-9-]{10,}`,
		`xapp-[A-Za-z0-9-]{10,}`,
		`(?:AKIA|ASIA)[0-9A-Z]{16}`,
		`AIza[0-9A-Za-z_-]{35}`,
		`GOCSPX-[A-Za-z0-9_-]{20,}`,
		`(?:sk|rk)_(?:live|test)_[0-9A-Za-z]{20,}`,
		`whsec_[A-Za-z0-9_-]{20,}`,
		`SG\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}`,
		`dop_v1_[a-f0-9]{64}`,
		`shpat_[a-f0-9]{32}`,
		`pypi-[A-Za-z0-9_-]{16,}`,
		`hvs\.[A-Za-z0-9_-]{20,}`,
		`dp\.pt\.[A-Za-z0-9_-]{20,}`,
		`sbp_[a-f0-9]{40}`,
		`npm_[A-Za-z0-9]{36}`,
		`hf_[A-Za-z0-9]{30,}`,
		`eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`,
	}, "|") + `)`)
	// digestHeader is a Digest authorization header: its whole value runs
	// to the line's end and holds commas and quotes, so it is taken as one.
	digestHeader = regexp.MustCompile(`(?i)\b((?:proxy-)?authorization[ \t]*:[ \t]*Digest[ \t]+)[^\n]+`)
	// authHeader is a Bearer, Basic, Token or Bot authorization header and
	// its value. It needs the header, so prose such as "Basic
	// authentication is required" is left alone; the value has no minimum
	// length, since even a short one is a secret.
	authHeader = regexp.MustCompile(`(?i)\b((?:proxy-)?authorization[ \t]*:[ \t]*)(?:Bearer|Basic|Token|Bot)[ \t]+("[^"\n]*"|'[^'\n]*'|[^\s"']+)`)
	// authSetting is a secret-named setting whose value names an auth
	// scheme: API_TOKEN=Bearer secret, PASSWORD: Basic .... The whole
	// value goes, whatever its length.
	authSetting = regexp.MustCompile(`(?mi)((?:^|\s)(?:export\s+)?[A-Za-z0-9_]*(?:SECRET|TOKEN|PASSWORD|PASSWD|PASS|API_?KEY|PRIVATE_?KEY|ACCESS_?KEY|CREDENTIALS?|COOKIE|SESSION|JWT|BEARER)[A-Za-z0-9_]*[ \t]*[=:][ \t]*)(?:Bearer|Basic|Token|Bot|Digest)[ \t]+("[^"\n]*"|'[^'\n]*'|[^\s"']+)`)
	// keyAuthHeader is an API key or auth token header whose value names an
	// auth scheme: X-API-Key: Bearer .... Its whole value goes.
	keyAuthHeader = regexp.MustCompile(`(?i)\b((?:(?:x-)?api[-_]?key|x-auth-token)[ \t]*:[ \t]*)(?:Bearer|Basic|Token|Bot|Digest)[ \t]+[^\n]+`)
	// keyHeader is an API key or auth token header: its value, quoted or
	// bare. It covers X-API-Key: ..., apiKey: ... and X-Auth-Token: ....
	keyHeader = regexp.MustCompile(`(?i)\b((?:(?:x-)?api[-_]?key|x-auth-token)[ \t]*:[ \t]*)("[^"\n]*"|'[^'\n]*'|[^\s"']+)`)
	// bearer is a bare Bearer token, with no header or setting around it.
	// The 16-rune minimum keeps prose such as "Bearer authentication" out.
	bearer = regexp.MustCompile(`(?i)\bBearer[ \t]+[A-Za-z0-9._~+/=-]{16,}`)
	// envLine is an upper-case .env-style setting whose name marks it
	// secret, and its value: NAME=value, export NAME=value or NAME: value,
	// quoted or bare, at a line's start or after a space, as on a command
	// line. URL, URI, DSN, CONNECTION and PWD catch database and cache URLs
	// and MYSQL_PWD, whose values often carry a password.
	envLine = regexp.MustCompile(`(?m)((?:^|\s)(?:export\s+)?[A-Z0-9_]*(?:SECRET|TOKEN|PASSWORD|PASSWD|PASS|API_?KEY|PRIVATE_?KEY|ACCESS_?KEY|CREDENTIALS?|COOKIE|SESSION|JWT|BEARER|URL|URI|DSN|CONNECTION|PWD)[A-Z0-9_]*[ \t]*[=:][ \t]*)("[^"\n]*"|'[^'\n]*'|[^\s"']+)`)
	// envLower is envLine for a lower- or mixed-case secret name, which it
	// takes as an assignment, with or without spaces around "=": a prose
	// "password: is asked" is not a secret, but password = ... and
	// github_token=... are.
	envLower = regexp.MustCompile(`(?mi)((?:^|\s)(?:export\s+)?[A-Za-z0-9_]*(?:SECRET|TOKEN|PASSWORD|PASSWD|PASS|API_?KEY|PRIVATE_?KEY|ACCESS_?KEY|CREDENTIALS?)[A-Za-z0-9_]*[ \t]*=[ \t]*)("[^"\n]*"|'[^'\n]*'|[^\s"']+)`)
	// envLowerAmbiguous is envLower for names whose lower-case use is often
	// not a secret. It takes only an assignment with no space before "=",
	// so a code line "session = ..." or "url = ..." survives, while
	// session=... and url=... do not.
	envLowerAmbiguous = regexp.MustCompile(`(?mi)((?:^|\s)(?:export\s+)?[A-Za-z0-9_]*(?:COOKIE|SESSION|JWT|BEARER|URL|URI|DSN|CONNECTION|PWD)[A-Za-z0-9_]*=[ \t]*)("[^"\n]*"|'[^'\n]*'|[^\s"']+)`)
	// authLine is a .npmrc-style auth token or password, whose name is
	// often lower-case and follows the registry's colon:
	// //registry/:_authToken=....
	authLine = regexp.MustCompile(`(?mi)((?:^|[\s:])(?:export\s+)?[A-Za-z0-9_.-]*(?:_authToken|authToken|_auth|_password)[A-Za-z0-9_.-]*[ \t]*[=:][ \t]*)("[^"\n]*"|'[^'\n]*'|[^\s"']+)`)
	// urlCred is the user and password in a URL's authority:
	// scheme://user:password@host.
	urlCred = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^\s/@:]+(?::[^\s/@]*)?@`)
)

// Scrub returns s with every secret it recognizes replaced by removed,
// and how many it replaced. Authorization headers and settings run before
// the bare issuer tokens, so a token in one is counted once; the .env
// rules then see removed and leave it.
func Scrub(s string) (string, int) {
	n := 0
	s = privateKey.ReplaceAllStringFunc(s, func(string) string {
		n++
		return removed
	})
	s = digestHeader.ReplaceAllStringFunc(s, func(header string) string {
		m := digestHeader.FindStringSubmatch(header)
		n++
		return m[1] + removed
	})
	s = authHeader.ReplaceAllStringFunc(s, func(header string) string {
		m := authHeader.FindStringSubmatch(header)
		n++
		return m[1] + removed
	})
	s = authSetting.ReplaceAllStringFunc(s, func(setting string) string {
		m := authSetting.FindStringSubmatch(setting)
		n++
		return m[1] + removed
	})
	s = keyAuthHeader.ReplaceAllStringFunc(s, func(header string) string {
		m := keyAuthHeader.FindStringSubmatch(header)
		n++
		return m[1] + removed
	})
	s = keyHeader.ReplaceAllStringFunc(s, func(header string) string {
		m := keyHeader.FindStringSubmatch(header)
		if strings.Contains(m[2], removed) {
			return header // a keyAuthHeader already took it
		}
		n++
		return m[1] + removed
	})
	s = envLine.ReplaceAllStringFunc(s, func(setting string) string {
		m := envLine.FindStringSubmatch(setting)
		if strings.Contains(m[2], removed) {
			return setting // a token already removed
		}
		n++
		return m[1] + removed
	})
	s = envLower.ReplaceAllStringFunc(s, func(setting string) string {
		m := envLower.FindStringSubmatch(setting)
		if strings.Contains(m[2], removed) {
			return setting // a token already removed
		}
		n++
		return m[1] + removed
	})
	s = envLowerAmbiguous.ReplaceAllStringFunc(s, func(setting string) string {
		m := envLowerAmbiguous.FindStringSubmatch(setting)
		if strings.Contains(m[2], removed) {
			return setting // a token already removed
		}
		n++
		return m[1] + removed
	})
	s = authLine.ReplaceAllStringFunc(s, func(setting string) string {
		m := authLine.FindStringSubmatch(setting)
		if strings.Contains(m[2], removed) {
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
	s = tokens.ReplaceAllStringFunc(s, func(string) string {
		n++
		return removed
	})
	s = bearer.ReplaceAllStringFunc(s, func(string) string {
		n++
		return removed
	})
	return s, n
}
