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
