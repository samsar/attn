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
		{"a bearer token", "Authorization: Bearer abcdefghijklmnopqrstuvwxyz", "Authorization: [removed]", 1},
		{"nothing secret", "the token bucket refills; Author: someone; skip-ant-tests; password: is asked", "the token bucket refills; Author: someone; skip-ant-tests; password: is asked", 0},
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
