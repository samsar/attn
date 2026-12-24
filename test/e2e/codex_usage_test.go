//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

const (
	// fakeLimits, in Codex's home, is what OpenAI answers the fake Codex, and
	// limitsAsked has a line for each time it was asked.
	fakeLimits  = "fake-limits.json"
	limitsAsked = "fake-limits-asked"
	// plantedAccount is in all that names Codex's account.
	plantedAccount = "PLANTED-account"
)

// codexLimits is the answer to account/rateLimits/read; an error, which ends
// the app-server without one, while there is none.
func codexLimits(dir string) (json.RawMessage, error) {
	f, err := os.OpenFile(filepath.Join(dir, limitsAsked), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = fmt.Fprintln(f, "asked")
	if err := errors.Join(err, f.Close()); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(dir, fakeLimits))
	return b, err
}

// codexUses is a line as Codex writes when a model answered at at: so much
// of the main limit's five hours used, and of its week.
func codexUses(at time.Time, five, week int) string {
	return fmt.Sprintf(`{"timestamp":%q,"ordinal":1,"type":"event_msg","payload":{"type":"token_count","rate_limits":{"limit_id":"codex","limit_name":null,`+
		`"primary":{"used_percent":%d.0,"window_minutes":300,"resets_at":%d},"secondary":{"used_percent":%d.0,"window_minutes":10080,"resets_at":%d}}}}`+"\n",
		at.UTC().Format(time.RFC3339Nano), five, at.Add(3*time.Hour).Unix(), week, at.Add(4*24*time.Hour).Unix())
}

// With a board open before Codex is signed in, nothing is asked, or said to have
// been; soon after the sign-in, not ten minutes later, OpenAI is.
func TestCodexUsageAtASignIn(t *testing.T) {
	c := codexSetup(t)
	answer := fmt.Sprintf(`{"rateLimits":{"limitId":"codex","primary":{"usedPercent":56,"windowDurationMins":300,"resetsAt":%d},"secondary":null}}`, time.Now().Add(time.Hour).Unix())
	if err := os.WriteFile(filepath.Join(c.home, fakeLimits), []byte(answer), 0o600); err != nil {
		t.Fatal(err)
	}
	restart(t, c.bin, c.env)
	watching(t, client.New(c.attnHome.Socket()))
	status := func(what, want string) {
		t.Helper()
		waitForOutputWithin(t, what, 30*time.Second, func() (string, bool) {
			out, _ := attn(t, c.bin, c.env, "status")
			return out, regexp.MustCompile(want).MatchString(out)
		})
	}
	const none = `codex .* · no account with usage limits signed in\n`
	status("no sign-in", none)
	time.Sleep(5 * time.Second) // a few looks with the board open
	status("still none", none)
	if _, err := os.Stat(filepath.Join(c.home, limitsAsked)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("asked before a sign-in: %v", err)
	}
	if err := os.WriteFile(filepath.Join(c.home, "auth.json"), []byte(plantedAccount), 0o600); err != nil {
		t.Fatal(err)
	}
	status("a sign-in", `codex .* · usage from \d+s ago · refreshed \d+s ago\n`)
}

// Codex's limits beside Claude's, in attn usage, attn status and /v1/usage:
// from what its agents were told, then, once a board watches, from OpenAI, asked
// once through Codex, then from what an agent was told since. A Codex that
// can't ask leaves the numbers and says so, and nothing names the account.
func TestCodexUsage(t *testing.T) {
	c := codexSetup(t)
	auth := filepath.Join(c.home, "auth.json")
	begun := time.Now().Add(-time.Hour)
	if err := errors.Join(os.WriteFile(auth, []byte(plantedAccount), 0o600), os.Chtimes(auth, begun, begun)); err != nil {
		t.Fatal(err)
	}
	c.write(t, 1, codexBegin(1, 0, "/tmp/e2e/codex"))
	says := func(line string) {
		t.Helper()
		f, err := os.OpenFile(c.rollout(1), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteString(line)
		if err := errors.Join(err, f.Close()); err != nil {
			t.Fatal(err)
		}
	}
	says(codexUses(time.Now().Add(-20*time.Minute), 12, 34))

	restart(t, c.bin, c.env)
	usage := func(what string, want ...string) string {
		t.Helper()
		var codex string
		waitForOutputWithin(t, what, 30*time.Second, func() (string, bool) {
			out, _ := attn(t, c.bin, c.env, "usage")
			var claude string
			claude, codex, _ = strings.Cut(out, "\n\n")
			ok := strings.HasPrefix(claude, "claude  ") && strings.HasPrefix(codex, "codex")
			for _, w := range want {
				ok = ok && regexp.MustCompile(w).MatchString(codex)
			}
			return out, ok
		})
		return codex
	}
	usage("what an agent was told", `^codex\s+`+regexp.QuoteMeta(c.home)+`\n5h\s+12% used · resets .*\n7d\s+34% used · resets .*\nas of\s+20m ago\n$`)
	if _, err := os.Stat(filepath.Join(c.home, limitsAsked)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("asked with no board open: %v", err)
	}

	answer := fmt.Sprintf(`{"accountId":%[1]q,"rateLimits":{"limitId":"codex","primary":null,"secondary":null},"rateLimitsByLimitId":{`+
		`"a_model":{"limitId":"a_model","limitName":"A model","primary":{"usedPercent":7,"windowDurationMins":60,"resetsAt":%[2]d},"secondary":null},`+
		`"codex":{"limitId":"codex","limitName":null,"primary":{"usedPercent":56,"windowDurationMins":300,"resetsAt":%[2]d},"secondary":{"usedPercent":57,"windowDurationMins":10080,"resetsAt":%[2]d}}}}`,
		plantedAccount, time.Now().Add(time.Hour).Unix())
	if err := os.WriteFile(filepath.Join(c.home, fakeLimits), []byte(answer), 0o600); err != nil {
		t.Fatal(err)
	}
	watching(t, client.New(c.attnHome.Socket()))
	usage("OpenAI's answer", `\ncodex\n5h\s+56% used · resets .*\n7d\s+57% used · resets .*\nas of\s+\d+s ago\nA model\n1h\s+7% used · resets .*\nas of\s+\d+s ago\n$`)
	if out, code := attn(t, c.bin, c.env, "status"); code != 0 || !regexp.MustCompile(`codex .* · usage from \d+s ago · refreshed \d+s ago\n`).MatchString(out) {
		t.Errorf("attn status: exit %d\n%s", code, out)
	}

	says(codexUses(time.Now(), 61, 58))
	usage("what an agent was told since", `\ncodex\n5h\s+61% used`, `\n7d\s+58% used`, `\nA model\n1h\s+7% used`)
	var u model.Usage
	if err := json.Unmarshal(get(t, c.attnHome, "/v1/usage"), &u); err != nil {
		t.Fatal(err)
	}
	if len(u.Accounts) != 2 || u.Accounts[1].Harness != model.HarnessCodex || u.Accounts[1].ConfigDir != c.home || u.Accounts[1].FiveHour == nil || u.Accounts[1].FiveHour.UsedPercent != 61 {
		t.Errorf("/v1/usage: %+v", u)
	}
	var kept model.UsageStats
	if err := json.Unmarshal(get(t, c.attnHome, "/v1/stats/usage?from="+time.Now().AddDate(0, 0, -1).Format(time.DateOnly)), &kept); err != nil {
		t.Fatal(err)
	}
	fives := []float64{}
	for _, sm := range kept.Samples {
		if sm.Harness == model.HarnessCodex && sm.ConfigDir == c.home && sm.Limit == "codex" && sm.Minutes == 300 {
			fives = append(fives, sm.UsedPercent)
		}
	}
	if len(fives) != 3 || fives[0] != 12 || fives[1] != 56 || fives[2] != 61 {
		t.Errorf("samples of its five hours: %v", fives)
	}
	if b, err := os.ReadFile(filepath.Join(c.home, limitsAsked)); err != nil || string(b) != "asked\n" {
		t.Errorf("asked %q, %v; want once", b, err)
	}

	// A new sign-in makes what was read before another's, and nothing answers.
	if err := errors.Join(os.Remove(filepath.Join(c.home, fakeLimits)), os.WriteFile(auth, []byte(plantedAccount+" again"), 0o600)); err != nil {
		t.Fatal(err)
	}
	usage("another sign-in", `\nlimit\s+–\nCodex has reported no usage yet\n$`)
	c.restart(t)
	usage("a Codex that can't ask", `\nlimit\s+–\nCodex has reported no usage yet; attn's last refresh, \d+s ago, failed: read the limits: codex app-server gave no answer: `)
	stopDaemon(t, c.bin, c.env, c.attnHome, daemonPID(t, c.attnHome))
	checkLog(t, c.attnHome, []string{plantedAccount, codexThread(1)})
}
