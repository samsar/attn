package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
)

// Which accounts OpenCode has connected is for OpenCode to say: attn never
// reads what it stores of them. It is asked with --standalone, so that no
// background server starts: a private server answers and ends with the
// question. Unlike the background one it resumes no session's turn, and it
// is told to run no automation. Where there is no database yet, it keeps
// its own in memory.

const (
	// accountsTimeout bounds each question. OpenCode answers within a
	// second, after up to five for its plugins.
	accountsTimeout = 10 * time.Second
	// maxAccounts caps `auth list`, which may name each account; maxModels
	// `models`, a line for each.
	maxAccounts = 256 << 10
	maxModels   = 1 << 20
	// maxConnectedTo caps the integrations named.
	maxConnectedTo = 32
	// configContentEnv is OpenCode's settings as JSON, over its files'.
	configContentEnv = "OPENCODE_CONFIG_CONTENT"
)

// integrationID is the shape of the integration ids attn shows: OpenCode's
// own (anthropic, openai), never a URL someone added.
var integrationID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// Asking is how AccountsOf asks an OpenCode: the one at Path, in Env, the
// login shell's environment, and Dir, a folder of attn's; Database is where
// its database is, or would be.
type Asking struct {
	Path     string
	Env      []string
	Dir      string
	Database string
}

// Accounts asks OpenCode which accounts are connected (harness.Connected);
// node.ErrNotInstalled where it isn't there.
func (a *Adapter) Accounts(ctx context.Context, env []string) (harness.Accounts, error) {
	path := a.Path()
	if path == "" {
		return harness.Accounts{}, node.ErrNotInstalled
	}
	return AccountsOf(ctx, a.cfg.Run, Asking{Path: path, Env: env, Dir: a.cfg.WorkDir, Database: a.placed.Load().database})
}

// AccountsOf asks the OpenCode at q which accounts are connected, and, with
// none, whether it has a model to run all the same: its own free ones, or a
// provider its config sets up. An error says only how it failed, never what
// OpenCode printed.
func AccountsOf(ctx context.Context, run runner, q Asking) (harness.Accounts, error) {
	out, err := ask(ctx, run, q, maxAccounts, "auth", "list", "--standalone", "--format", "json")
	if err != nil {
		return harness.Accounts{}, err
	}
	accounts, err := readAccounts(out)
	if err != nil || accounts.Count > 0 {
		return accounts, err
	}
	if out, err = ask(ctx, run, q, maxModels, "models", "--standalone"); err != nil {
		return harness.Accounts{}, err
	}
	accounts.Models = len(bytes.TrimSpace(out)) > 0
	return accounts, nil
}

// readAccounts reads `opencode auth list --format json`: each integration's
// id and how many connections it has. The connections' own fields, which
// may name an account, are never decoded.
func readAccounts(out []byte) (harness.Accounts, error) {
	var integrations []struct {
		ID          string     `json:"id"`
		Connections []struct{} `json:"connections"`
	}
	if err := json.Unmarshal(out, &integrations); err != nil {
		return harness.Accounts{}, &harness.NoAnswer{Err: errors.New("opencode auth list says nothing attn reads of its accounts")}
	}
	var accounts harness.Accounts
	for _, i := range integrations {
		if len(i.Connections) == 0 {
			continue
		}
		accounts.Count += len(i.Connections)
		if integrationID.MatchString(i.ID) && len(accounts.To) < maxConnectedTo {
			accounts.To = append(accounts.To, i.ID)
		}
	}
	accounts.Models = accounts.Count > 0
	return accounts, nil
}

// ask runs the OpenCode at q with args, a question of it.
func ask(ctx context.Context, run runner, q Asking, maxStdout int64, args ...string) ([]byte, error) {
	out, err := run(ctx, procutil.Cmd{
		Path: q.Path, Args: args, Env: askEnv(q), Dir: q.Dir,
		Timeout: accountsTimeout, MaxStdout: maxStdout, MaxStderr: maxCmdStderr,
	})
	if err != nil {
		return nil, &harness.NoAnswer{Err: failed("opencode "+args[0], err)}
	}
	return out, nil
}

// askEnv is the environment OpenCode is asked in: q's, as its server gets
// one, with attn's plugin hushed (attn hook hands nothing on), automations
// off and, where it has no database, one in memory.
func askEnv(q Asking) []string {
	env := append(ServerEnv(q.Env), "ATTN_INTERNAL=1")
	if content, ok := automationsOff(valueIn(env, configContentEnv)); ok {
		env = append(env, configContentEnv+"="+content)
	}
	if q.Database != "" {
		if _, err := os.Stat(q.Database); err != nil {
			env = append(env, DatabaseEnv+"=:memory:")
		}
	}
	return env
}

// automationsOff is content, OpenCode's settings as JSON ("" for none), with
// automations off; not ok for content that isn't a JSON object, which is
// left as it is, since the providers it sets up may be what is asked about.
func automationsOff(content string) (string, bool) {
	settings := map[string]json.RawMessage{}
	if content != "" {
		if err := json.Unmarshal([]byte(content), &settings); err != nil || settings == nil {
			return "", false
		}
	}
	settings["automations"] = json.RawMessage("false")
	out, err := json.Marshal(settings)
	return string(out), err == nil
}

// valueIn is the value of the last of env's variables named key, "" for
// none.
func valueIn(env []string, key string) string {
	value := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			value = v
		}
	}
	return value
}
