package chief

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// What the chief writes, on a card, in a proposal or in memory, may repeat
// a secret from an agent's text, and stays in attn.db and in its prompts. So
// secrets are removed first, each replaced by removed: private keys, tokens
// identified by their issuers' prefixes, authorization values (whatever
// scheme they name), cookies, the credentials in a URL, API key headers,
// and the values of secret-named keys as .env lines, JSON, YAML, a query
// or a flag give them. This is a best effort: a secret written another way
// can pass.
// Only the count is recorded (on the event of a card's write), never the
// values, and nothing is logged.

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
	keyAuthHeader = regexp.MustCompile(`(?i)\b((?:(?:x-)?api[-_]?key|x-auth-token)["']?[ \t]*:[ \t]*)(?:Bearer|Basic|Token|Bot|Digest)[ \t]+[^\n]+`)
	// keyHeader is an API key or auth token header: its value, quoted or
	// bare. It covers X-API-Key: ..., "X-API-Key": ... and X-Auth-Token: ....
	keyHeader = regexp.MustCompile(`(?i)\b((?:(?:x-)?api[-_]?key|x-auth-token)["']?[ \t]*:[ \t]*)("[^"\n]*"|'[^'\n]*'|[^\s"']+)`)
	// secretName is a key or header whose name ends in a word that names a
	// secret, after any words joined by . _ or -: db_password,
	// client-secret, api-key, X-Amz-Security-Token, db.password.
	secretName = `(?:[A-Za-z0-9]+[._-])*(?:secret|token|password|passwd|pass|api[-_]?key|access[-_]?key|private[-_]?key|credentials?|signature)` //nolint:gosec // G101: key names, not credentials
	// keyStart is what may come before such a name: the start, whitespace,
	// or what opens or separates JSON, YAML, a list, a query or a flag.
	// Never / or ., so a file named token in a path is no key.
	keyStart = `(?:^|[\s{,;(\[?&=-])`
	// quotedValue is a quoted string, backslash escapes and all, as JSON,
	// a tool line or a shell writes one.
	quotedValue = `"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'`
	// authName is any authorization header's name, with an identifier
	// prefix: Authorization, PROXY_AUTHORIZATION, HTTP_AUTHORIZATION,
	// MY_AUTHORIZATION.
	authName = `(?:[A-Za-z0-9]+[_-])*authorization`
	// authColon is an authorization header's value after a colon, whatever
	// scheme it names (ApiKey, SSWS, OAuth2.0, AWS4-HMAC-SHA256), to the
	// line's end, as a Digest's is. A value that starts with "=" is code
	// (authorization := ...), not a header.
	authColon = regexp.MustCompile(`(?i)\b(` + authName + `["']?[ \t]*:[ \t]*)(` + quotedValue + `|"[^\n]*|[^=\n][^\n]*)`)
	// authAssign is an authorization setting assigned with =, whose value
	// names an auth scheme and its token (ApiKey abc, Bearer abc). The
	// scheme is required, so code such as authorization = "" or
	// authorization = nil survives.
	authAssign = regexp.MustCompile(`(?i)\b(` + authName + `["']?[ \t]*=[ \t]*)([A-Za-z][A-Za-z0-9._~-]*[ \t]+[^\n]+|"(?:[A-Za-z][A-Za-z0-9._~-]*[ \t]+[^"\s][^"]*)")`)
	// cookieValue is a Cookie or Set-Cookie header's whole value, which is a
	// credential whether or not its names say so. A value that starts with
	// "=" is code (cookie := ...), not a header.
	cookieValue = regexp.MustCompile(`(?i)\b((?:set-)?cookie["']?[ \t]*:[ \t]*)(` + quotedValue + `|[^=\n][^\n]*)`)
	// keyAssign is a secret-named key assigned with =, as .env, JSON, a
	// query or a flag gives it: db_password=..., "api_key": ..., ?token=...,
	// --password=.... A bare value may not start with "=", so code such as
	// signature == want survives.
	keyAssign = regexp.MustCompile(`(?i)(` + keyStart + `["']?` + secretName + `["']?[ \t]*=[ \t]*)(` + quotedValue + `|"[^\n]*|[^\s"'=][^\s"']*)`)
	// keyColon is a secret-named key and a value after a colon: JSON, YAML or
	// a header. A bare value must run to the line's end, so prose such as
	// "password: is asked" is left alone, and may not start with "=", so
	// password := x survives.
	keyColon = regexp.MustCompile(`(?mi)(` + keyStart + `["']?` + secretName + `["']?[ \t]*:[ \t]*)(` + quotedValue + `|"[^\n]*|[^\s"'\n=][^\s"'\n]*[ \t]*$)`)
	// camelName is a camelCase secret name, where the capital is what marks
	// the word: clientSecret, dbPassword, accessToken, apiKey. Case matters,
	// so unlike secretName this rule is not folded; it keeps bypass and
	// monkey from reading as pass, and only a key that is a secret by its
	// name (apiKey, signingKey) is a key, not sortKey or publicKey.
	camelName = `[A-Za-z0-9._-]*(?:(?:Secret|Token|Password|Passwd|Pass|Credentials?|Signature)|(?:Api|API|Access|Private|Secret|Signing|Encryption|Master|Client|Deploy|Ssh|api|access|private|secret|signing|encryption|master|client|deploy|ssh)Key)`
	// keyCamelStart is keyStart, and a dot or underscore, which a camelCase
	// name may follow: auth.clientSecret, my_clientSecret.
	keyCamelStart = `(?:^|[\s{,;(\[?&=-_.])`
	// keyCamelAssign is keyAssign for a camelCase name.
	keyCamelAssign = regexp.MustCompile(`(` + keyCamelStart + `["']?` + camelName + `["']?[ \t]*=[ \t]*)(` + quotedValue + `|"[^\n]*|[^\s"'=][^\s"']*)`)
	// keyCamelColon is keyColon for a camelCase name.
	keyCamelColon = regexp.MustCompile(`(?m)(` + keyCamelStart + `["']?` + camelName + `["']?[ \t]*:[ \t]*)(` + quotedValue + `|"[^\n]*|[^=\n][^\n]*)`)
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
// the bare issuer tokens, so a token in one is counted once; the key and
// .env rules then see removed and leave it.
func Scrub(s string) (string, int) { return scrub(s, nil) }

// ScrubRead is Scrub for what the chief reads of its agents, which it judges their
// work by: after a colon it leaves a link, a test's result and a sentence as they
// are ("PR URL: https://…", "--- PASS: TestLeak", "Token: the parser …"), where
// what the chief writes loses them.
func ScrubRead(s string) (string, int) { return scrub(s, plain) }

// plain reports whether value, after a name and a colon in prefix, reads as text and
// not as a secret, for the names that prose and test runs have too.
func plain(prefix, value string) bool {
	name, colon := strings.CutSuffix(strings.TrimSpace(prefix), ":")
	if !colon {
		return false
	}
	name = strings.ToLower(name[strings.LastIndexFunc(name, func(r rune) bool { return !isNameRune(r) })+1:])
	first, _, more := strings.Cut(strings.TrimSpace(value), " ")
	first = strings.TrimRight(first, ",;.")
	switch name {
	case "url", "uri":
		return plainURL(first)
	case "pass":
		return strings.HasPrefix(first, "Test") || !tokenLike(first)
	case "token", "signature":
		return more && !strings.ContainsAny(first, `"'`) && !tokenLike(first)
	}
	return false
}

func isNameRune(r rune) bool {
	return r == '_' || r == '-' || r == '.' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// tokenLike reports whether a word may be a password or a token: letters and digits
// together, or very long.
func tokenLike(w string) bool {
	return len(w) >= 20 || len(w) >= 6 && strings.ContainsFunc(w, unicode.IsLetter) && strings.ContainsFunc(w, unicode.IsDigit)
}

// plainURL reports whether s is a web link with no credentials in it: no user, and no
// part that looks made up of random letters, as a webhook's has. A commit's hash and
// an id in hex are no such part.
func plainURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil {
		return false
	}
	_, rest, _ := strings.Cut(s, u.Host)
	return !slices.ContainsFunc(strings.FieldsFunc(rest, func(r rune) bool { return strings.ContainsRune("/?&=#", r) }), func(part string) bool {
		return len(part) >= 20 && strings.ContainsFunc(part, unicode.IsUpper) && strings.ContainsFunc(part, unicode.IsLower) && strings.ContainsFunc(part, unicode.IsDigit)
	})
}

// scrub is Scrub, but for the values after a name that keep, where given, says to
// leave.
func scrub(s string, keep func(prefix, value string) bool) (string, int) {
	if s == "" {
		return s, 0
	}
	n := 0
	if strings.Contains(s, "PRIVATE KEY") {
		s = scrubWhole(s, privateKey, &n)
	}
	hasColon := strings.IndexByte(s, ':') >= 0
	hasEq := strings.IndexByte(s, '=') >= 0
	if hasColon {
		s = scrubSubmatch(s, digestHeader, removed, false, nil, &n)
		s = scrubSubmatch(s, authHeader, removed, false, nil, &n)
		s = scrubSubmatch(s, authColon, removed, true, nil, &n)
	}
	if hasEq {
		s = scrubSubmatch(s, authAssign, removed, true, nil, &n)
	}
	if hasColon || hasEq {
		s = scrubSubmatch(s, authSetting, removed, false, nil, &n)
	}
	if hasColon {
		s = scrubSubmatch(s, keyAuthHeader, removed, false, nil, &n)
		s = scrubSubmatch(s, keyHeader, removed, true, nil, &n)
		s = scrubSubmatch(s, cookieValue, removed, true, nil, &n)
	}
	if hasEq {
		s = scrubSubmatch(s, keyAssign, removed, true, nil, &n)
	}
	if hasColon {
		s = scrubSubmatch(s, keyColon, removed, true, keep, &n)
	}
	if hasEq {
		s = scrubSubmatch(s, keyCamelAssign, removed, true, nil, &n)
	}
	if hasColon {
		s = scrubSubmatch(s, keyCamelColon, removed, true, keep, &n)
	}
	if hasColon || hasEq {
		s = scrubSubmatch(s, envLine, removed, true, keep, &n)
	}
	if hasEq {
		s = scrubSubmatch(s, envLower, removed, true, nil, &n)
		s = scrubSubmatch(s, envLowerAmbiguous, removed, true, nil, &n)
	}
	if hasColon || hasEq {
		s = scrubSubmatch(s, authLine, removed, true, nil, &n)
	}
	if hasColon && strings.Contains(s, "://") && strings.IndexByte(s, '@') >= 0 {
		s = scrubSubmatch(s, urlCred, removed+"@", false, nil, &n)
	}
	s = scrubWhole(s, tokens, &n)
	s = scrubWhole(s, bearer, &n)
	return s, n
}

// scrubWhole replaces every match of re in s with removed in a single pass.
func scrubWhole(s string, re *regexp.Regexp, n *int) string {
	locs := re.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for _, loc := range locs {
		b.WriteString(s[last:loc[0]])
		b.WriteString(removed)
		last = loc[1]
		*n++
	}
	b.WriteString(s[last:])
	return b.String()
}

// scrubSubmatch replaces every match of re in s with capture group 1 + repl
// using FindAllStringSubmatchIndex (running the regex once instead of twice).
// When skipRemoved is true, matches whose capture group 2 already contains
// removed are kept verbatim, as are those keep, where given, says of groups 1 and 2.
func scrubSubmatch(s string, re *regexp.Regexp, repl string, skipRemoved bool, keep func(prefix, value string) bool, n *int) string {
	locs := re.FindAllStringSubmatchIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	changed := false
	for _, loc := range locs {
		if skipRemoved && len(loc) >= 6 && loc[4] >= 0 && strings.Contains(s[loc[4]:loc[5]], removed) {
			continue
		}
		if keep != nil && len(loc) >= 6 && loc[4] >= 0 && keep(s[loc[2]:loc[3]], s[loc[4]:loc[5]]) {
			continue
		}
		if !changed {
			b.Grow(len(s))
			changed = true
		}
		b.WriteString(s[last:loc[0]])
		b.WriteString(s[loc[2]:loc[3]])
		b.WriteString(repl)
		last = loc[1]
		*n++
	}
	if !changed {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}
