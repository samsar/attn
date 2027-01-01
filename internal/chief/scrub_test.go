package chief

import (
	"strings"
	"testing"
)

// Every known kind of secret is removed and counted, each in place; text
// that only looks like one stays.
func TestScrub(t *testing.T) {
	key := "-----BEGIN OPENSSH " + "PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\nAAAABG5vbmU=\n-----END OPENSSH PRIVATE KEY-----"
	for _, tt := range []struct {
		name, in, want string
		n              int
	}{
		{"a private key", "here: " + key + " done", "here: [removed] done", 1},
		{"a private key cut short", "-----BEGIN RSA " + "PRIVATE KEY-----\nMIIEpAIBAAKCAQEA", "[removed]", 1},
		{"Anthropic's", "export key sk-ant-" + "api03-abcdefghijklmnopqrstuvwxyz0123", "export key [removed]", 1},
		{"OpenAI's", "the key sk-proj-" + "abcdefghijklmnopqrstuvwxyz is set", "the key [removed] is set", 1},
		{"GitHub's", "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789 and github_pat_" + "11ABCDEFG0123456789_abcdefghij", "[removed] and [removed]", 2},
		{"GitLab's", "glpat-" + "abcdefghij0123456789", "[removed]", 1},
		{"Slack's", "xoxb-" + "1234567890-abcdefghij", "[removed]", 1},
		{"AWS's", "AKIA" + "ABCDEFGHIJKLMNOP", "[removed]", 1},
		{"Google's", "AIzaSy" + "A0123456789abcdefghijklmnopqrstuv", "[removed]", 1},
		{"Stripe's", "sk_live_" + "0123456789abcdefghijklmn", "[removed]", 1},
		{"a JSON web token", "Bearer eyJhbGciOiJIUzI1NiJ9." + "eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcdefghijklmnop", "Bearer [removed]", 1},
		{".env lines", "DATABASE_PASSWORD=hunter2\nexport STRIPE_SECRET='a b c'\nAPI_KEY: x9", "DATABASE_PASSWORD=[removed]\nexport STRIPE_SECRET=[removed]\nAPI_KEY: [removed]", 3},
		{"a setting on a command line", "Bash: GITHUB_TOKEN=abc123 gh pr list", "Bash: GITHUB_TOKEN=[removed] gh pr list", 1},
		{"a token in a setting, counted once", "OPENAI_API_KEY=sk-proj-" + "abcdefghijklmnopqrstuvwxyz", "OPENAI_API_KEY=[removed]", 1},
		{"a URL's credentials", "postgres://app:S3cret@db.internal/prod", "postgres://[removed]@db.internal/prod", 1},
		{"a password in a database URL", "DATABASE_URL=postgres://app:S3cret@db.internal/prod", "DATABASE_URL=[removed]", 1},
		{"a MySQL password", "MYSQL_PWD=hunter2", "MYSQL_PWD=[removed]", 1},
		{"an npm auth token", "//registry.npmjs.org/:_authToken=abcdef", "//registry.npmjs.org/:_authToken=[removed]", 1},
		{"an npm password", "//registry.npmjs.org/:_password=abcdef", "//registry.npmjs.org/:_password=[removed]", 1},
		{"a bearer token", "Authorization: Bearer abcdefghijklmnopqrstuvwxyz", "Authorization: [removed]", 1},
		{"a short bearer header", "Authorization: Bearer " + "abcdefghijk", "Authorization: [removed]", 1},
		{"a bearer token in a setting", "API_TOKEN=Bearer " + "s3cr3t-value-0123456789", "API_TOKEN=[removed]", 1},
		{"a short bearer in a setting", "API_TOKEN=Bearer " + "secret", "API_TOKEN=[removed]", 1},
		{"a quoted bearer in a setting", `API_TOKEN=Bearer "secret"`, "API_TOKEN=[removed]", 1},
		{"a quoted bearer setting", `API_TOKEN="Bearer secret"`, "API_TOKEN=[removed]", 1},
		{"an issuer token in an auth setting, counted once", "TOKEN=Bearer sk-ant-" + "api03-abcdefghijklmnopqrstuvwxyz0123", "TOKEN=[removed]", 1},
		{"basic auth", "Authorization: Basic " + "dXNlcjpwYXNz", "Authorization: [removed]", 1},
		{"a short basic header", "Authorization: Basic " + "YTpi", "Authorization: [removed]", 1},
		{"a password in a basic setting", "PASSWORD=Basic " + "YTpi", "PASSWORD=[removed]", 1},
		{"a password in a colon setting", "PASSWORD: Basic " + "dXNlcjpwYXNz", "PASSWORD: [removed]", 1},
		{"a bearer in a colon setting", "API_TOKEN: Bearer " + "secret", "API_TOKEN: [removed]", 1},
		{"a lowercase colon setting", "api_token: Bearer " + "secret", "api_token: [removed]", 1},
		{"a token header", "Authorization: Token " + "abcdefghijkl", "Authorization: [removed]", 1},
		{"a bot header", "Authorization: Bot " + "abcdefghijkl", "Authorization: [removed]", 1},
		{"a proxy authorization header", "Proxy-Authorization: Basic " + "dXNlcjpwYXNz", "Proxy-Authorization: [removed]", 1},
		{"a digest header", `Authorization: Digest username="Mufasa", realm="testrealm@host.com", nonce="dcd98b7102dd2f0e", uri="/dir/index.html", response="6629fae49393a05397450978507c4ef1"`, "Authorization: Digest [removed]", 1},
		{"an api key header", "X-API-Key: " + "abc123", "X-API-Key: [removed]", 1},
		{"a camel-case api key header", "apiKey: " + "abc123", "apiKey: [removed]", 1},
		{"an x-auth-token header", "X-Auth-Token: " + "abc123", "X-Auth-Token: [removed]", 1},
		{"a key header naming a scheme", "X-API-Key: Bearer " + "secret", "X-API-Key: [removed]", 1},
		{"a camel-case key header naming a scheme", "apiKey: Basic " + "dXNlcjpwYXNz", "apiKey: [removed]", 1},
		{"a lowercase .env name", "github_token=" + "abc123", "github_token=[removed]", 1},
		{"a mixed-case key name", "apiKey=" + "abc123", "apiKey=[removed]", 1},
		{"a lowercase password", "db_pass=" + "abc123", "db_pass=[removed]", 1},
		{"a spaced password", `password = "hunter2"`, "password = [removed]", 1},
		{"a spaced db_pass", `db_pass = "hunter2"`, "db_pass = [removed]", 1},
		{"a spaced apiKey", "apiKey = " + "\"abc123\"", "apiKey = [removed]", 1},
		{"a spaced github_token", "github_token = " + "\"abc123\"", "github_token = [removed]", 1},
		{"a quoted issuer token, counted once", "OPENAI_API_KEY=\"sk-proj-" + "abcdefghijklmnopqrstuvwxyz\"", "OPENAI_API_KEY=[removed]", 1},
		{"a Slack app token", "xapp-" + "1-A1234567890-abcdefghij", "[removed]", 1},
		{"a GitLab runner token", "glrt-" + "abcdefghijklmnopqrstuv", "[removed]", 1},
		{"a GitLab pipeline token", "glptt-" + "abcdefghijklmnopqrstuv", "[removed]", 1},
		{"a Stripe test key", "sk_test_" + "0123456789abcdefghijklmn", "[removed]", 1},
		{"a Stripe webhook secret", "whsec_" + "abcdefghijklmnopqrstuv", "[removed]", 1},
		{"a SendGrid key", "SG." + "abcdefghijklmnopqrstuv." + "abcdefghijklmnopqrstuv", "[removed]", 1},
		{"a DigitalOcean token", "dop_v1_" + strings.Repeat("a", 64), "[removed]", 1},
		{"a Google OAuth secret", "GOCSPX-" + "abcdefghijklmnopqrstuv", "[removed]", 1},
		{"a Shopify token", "shpat_" + strings.Repeat("a", 32), "[removed]", 1},
		{"a PyPI token", "pypi-" + "abcdefghijklmnopqrstuv", "[removed]", 1},
		{"a Vault token", "hvs." + "abcdefghijklmnopqrstuv", "[removed]", 1},
		{"a Doppler token", "dp.pt." + "abcdefghijklmnopqrstuv", "[removed]", 1},
		{"a Supabase key", "sbp_" + strings.Repeat("a", 40), "[removed]", 1},
		{"a JSON password", `{"db_password": "hunter2"}`, `{"db_password": [removed]}`, 1},
		{"a JSON password without a space", `{"DB_PASSWORD":"hunter2"}`, `{"DB_PASSWORD":[removed]}`, 1},
		{"a JSON api key", `{"api_key":"x"}`, `{"api_key":[removed]}`, 1},
		{"a hyphenated secret", "client-secret=hunter2", "client-secret=[removed]", 1},
		{"a dotted secret", "db.password=hunter2", "db.password=[removed]", 1},
		{"a flag's secret", "--from-literal=password=hunter2", "--from-literal=password=[removed]", 1},
		{"a cookie", "Cookie: sid=x", "Cookie: [removed]", 1},
		{"a set-cookie header", "Set-Cookie: __Host-sid=abcdef; Path=/", "Set-Cookie: [removed]", 1},
		{"an AWS session token", "X-Amz-Security-Token: x", "X-Amz-Security-Token: [removed]", 1},
		{"an authorization scheme", "Authorization: ApiKey x", "Authorization: [removed]", 1},
		{"an AWS authorization", "Authorization: AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20260101/us-east-1/s3/aws4_request", "Authorization: [removed]", 1},
		{"a query token", "https://x.test/cb?access_token=x", "https://x.test/cb?access_token=[removed]", 1},
		{"a query signature", "https://x.test/a?X-Amz-Signature=x", "https://x.test/a?X-Amz-Signature=[removed]", 1},
		{"a flag's password", "--password=hunter2", "--password=[removed]", 1},
		{"a flag's hyphenated secret", "--client-secret=hunter2", "--client-secret=[removed]", 1},
		{"a flag's hyphenated key", "--api-key=x", "--api-key=[removed]", 1},
		{"a JSON authorization", `{"Authorization": "ApiKey x"}`, `{"Authorization": [removed]}`, 1},
		{"a JSON cookie", `{"Cookie": "sid=x"}`, `{"Cookie": [removed]}`, 1},
		{"a JSON api key header", `{"X-API-Key": "x"}`, `{"X-API-Key": [removed]}`, 1},
		{"a hyphenated JSON key", `{"api-key":"x"}`, `{"api-key":[removed]}`, 1},
		{"an access-key JSON key", `{"access-key":"x"}`, `{"access-key":[removed]}`, 1},
		{"an x-api-key JSON key", `{"x-api-key":"x"}`, `{"x-api-key":[removed]}`, 1},
		{"a camelCase client secret", `{"clientSecret":"x"}`, `{"clientSecret":[removed]}`, 1},
		{"a camelCase database password", `{"dbPassword":"x"}`, `{"dbPassword":[removed]}`, 1},
		{"a camelCase access token", `{"accessToken":"x"}`, `{"accessToken":[removed]}`, 1},
		{"an OAuth authorization", "Authorization: OAuth2.0 x", "Authorization: [removed]", 1},
		{"a custom authorization scheme", "Authorization: Custom_Scheme x", "Authorization: [removed]", 1},
		{"a multi-word authorization value", "Authorization: SSWS abc def", "Authorization: [removed]", 1},
		{"a quoted multi-word secret", `password="correct horse battery staple"`, "password=[removed]", 1},
		{"a quoted secret with a quote in it", `password="a\"b c"`, "password=[removed]", 1},
		{"a JSON secret with a quote in it", `{"db_password": "a\"b c"}`, `{"db_password": [removed]}`, 1},
		{"an equality authorization", "Authorization=ApiKey x", "Authorization=[removed]", 1},
		{"a spaced equality authorization", `Authorization = "ApiKey x"`, "Authorization = [removed]", 1},
		{"an HTTP authorization", "HTTP_AUTHORIZATION=ApiKey x", "HTTP_AUTHORIZATION=[removed]", 1},
		{"a proxy authorization", "PROXY_AUTHORIZATION=ApiKey x", "PROXY_AUTHORIZATION=[removed]", 1},
		{"a prefixed authorization", "MY_AUTHORIZATION=Bearer x", "MY_AUTHORIZATION=[removed]", 1},
		{"a prefixed colon authorization", "MY_AUTHORIZATION: Basic dXNlcjpwYXNz", "MY_AUTHORIZATION: [removed]", 1},
		{"a JSON prefixed authorization", `{"MY_AUTHORIZATION":"ApiKey x"}`, `{"MY_AUTHORIZATION":[removed]}`, 1},
		{"authorization assignments in code", "authorization = \"\"\nauthorization = nil\nauthorization = header\nauthorization = \"Bearer \" + tok", "authorization = \"\"\nauthorization = nil\nauthorization = header\nauthorization = \"Bearer \" + tok", 0},
		{"a dotted camelCase secret", "auth.clientSecret=x", "auth.clientSecret=[removed]", 1},
		{"a deploy key", `{"deployKey":"x"}`, `{"deployKey":[removed]}`, 1},
		{"an ssh key", `{"sshKey":"x"}`, `{"sshKey":[removed]}`, 1},
		{"an uppercase API key", `{"myAPIKey":"x"}`, `{"myAPIKey":[removed]}`, 1},
		{"an underscored camelCase secret", `{"my_clientSecret":"x"}`, `{"my_clientSecret":[removed]}`, 1},
		{"a dotted camelCase password", "config.dbPassword: hunter2", "config.dbPassword: [removed]", 1},
		{"a camelCase passphrase", "clientSecret: correct horse battery staple", "clientSecret: [removed]", 1},
		{"a truncated quoted secret", `password="` + strings.Repeat("a", 300), "password=[removed]", 1},
		{"keys that only end in key", "{\"publicKey\":\"ssh-rsa AAAA\"}\n{\"sortKey\":\"user#1\"}\n{\"cacheKey\":\"v1:abc\"}\n{\"primaryKey\":\"id\"}\n{\"foreignKey\":\"user_id\"}", "{\"publicKey\":\"ssh-rsa AAAA\"}\n{\"sortKey\":\"user#1\"}\n{\"cacheKey\":\"v1:abc\"}\n{\"primaryKey\":\"id\"}\n{\"foreignKey\":\"user_id\"}", 0},
		{"Go code that only looks secret", "cookie := r.Cookie(\"sid\")\nauthorization := r.Header.Get(\"Auth\")\nif signature == want {\nif signature == nil {", "cookie := r.Cookie(\"sid\")\nauthorization := r.Header.Get(\"Auth\")\nif signature == want {\nif signature == nil {", 0},
		{"nothing secret", "the token bucket refills; Author: someone; skip-ant-tests; password: is asked; Basic needs; Basic authentication; Bearer authentication; token authentication; session = requests.Session()", "the token bucket refills; Author: someone; skip-ant-tests; password: is asked; Basic needs; Basic authentication; Bearer authentication; token authentication; session = requests.Session()", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, n := Scrub(tt.in)
			if got != tt.want || n != tt.n {
				t.Errorf("Scrub(%q) = %q, %d; want %q, %d", tt.in, got, n, tt.want, tt.n)
			}
			if strings.Contains(got, "hunter2") || strings.Contains(got, "b3BlbnNz") {
				t.Errorf("a secret is left: %q", got)
			}
		})
	}
}

func BenchmarkScrubCleanProse(b *testing.B) {
	in := strings.Repeat("Implemented the incremental cursor for transcript reads and verified unit tests pass cleanly.\n", 40)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		_, _ = Scrub(in)
	}
}

func BenchmarkScrubMixedSecrets(b *testing.B) {
	in := strings.Repeat("Authorization: Bearer secret-token-value-1234567890\n"+
		"db_password=hunter2\n"+
		"https://admin:supersecret@db.example.com/app\n"+
		"normal line with no secrets at all\n", 10)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		_, _ = Scrub(in)
	}
}

// What the chief judges an agent's work by reads as it was; a secret in the same
// place doesn't.
func TestScrubRead(t *testing.T) {
	random := "Ab1" + strings.Repeat("xY9", 8)
	for _, s := range []string{
		"PR URL: https://github.com/acme/app/pull/482",
		"Preview URL: https://app-git-fix-acme.example.app/a?b=c, then merge",
		"URL: https://github.com/acme/app/commit/0123456789abcdef0123456789abcdef01234567",
		"--- PASS: TestLeak (0.02s)",
		"--- PASS: TestSha256Sum (0.02s)",
		"PASS: 412, FAIL: 3",
		"Pass: 45 of 47, two flaked",
		"Token: the parser now returns one",
		"New Signature: `func Foo(ctx context.Context) error`",
	} {
		if got, n := ScrubRead(s); got != s || n != 0 {
			t.Errorf("%q reads %q", s, got)
		}
	}
	for _, s := range []string{
		"Webhook URL: https://hooks.example.com/services/T0/B0/" + random,
		"URL: https://me:" + "hunter22@example.com/x",
		"PASS: " + "hunter22",
		"db_pass: " + "swordfish",
		"Token: " + random,
		"Token: " + random + " expires soon",
		"accessToken: " + "swordfish, // mine",
		"DATABASE_URL=https://example.com/x",
		"API_KEY: " + random,
	} {
		if got, n := ScrubRead(s); n == 0 || strings.Contains(got, random) || strings.Contains(got, "hunter22") || strings.Contains(got, "swordfish") {
			t.Errorf("%q reads %q", s, got)
		}
	}
}
