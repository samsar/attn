package claude

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
)

// Claude Code's cache of its account's usage, as of 2.1.289: each time
// Claude fetches /api/oauth/usage (for /usage, in a session or print mode)
// it writes the answer into its global config as cachedUsageUtilization:
// fetchedAtMs, the accountUuid signed in then, and utilization, whose
// five_hour and seven_day each hold a percentage and an ISO 8601
// resets_at, either possibly null. It writes at most once a minute, and
// ignores a cache whose accountUuid isn't the signed-in account's
// (oauthAccount.accountUuid, same file). attn reads only those two keys;
// the two ids are compared, never kept, logged or shown.
//
// Claude fetches usage only when asked, so attn refreshes it by running
// /usage in print mode, which Claude answers itself without the model,
// fetching and caching as in a session.

// maxGlobalConfigBytes caps what attn reads of Claude's global config,
// which records every project Claude has run in; typically a few hundred
// KiB.
const maxGlobalConfigBytes = 32 << 20

var errGlobalConfigTooLarge = fmt.Errorf("over %d MiB", maxGlobalConfigBytes>>20)

// GlobalConfig returns Claude Code's global config file as Claude finds it:
// .config.json in its config directory while that legacy file exists;
// otherwise .claude.json in CLAUDE_CONFIG_DIR or the home directory, named
// .claude-custom-oauth.json when CLAUDE_CODE_CUSTOM_OAUTH_URL is set.
func GlobalConfig(getenv func(string) string, userHome string) string {
	configDir := getenv("CLAUDE_CONFIG_DIR")
	legacy := filepath.Join(cmp.Or(configDir, filepath.Join(userHome, ".claude")), ".config.json")
	if _, err := os.Stat(legacy); err == nil {
		return legacy
	}
	name := ".claude.json"
	if getenv(customOAuthEnv) != "" {
		name = ".claude-custom-oauth.json"
	}
	return filepath.Join(cmp.Or(configDir, userHome), name)
}

// Bounds on one usage refresh: Claude starts, fetches (giving its API 5 s),
// prints a few lines and exits.
const (
	refreshTimeout   = 30 * time.Second
	maxRefreshStdout = 64 << 10
	maxRefreshStderr = 64 << 10
)

// refreshArgs runs /usage in print mode with nothing of the user's
// alongside: safe mode (no plugins, hooks, MCP servers, CLAUDE.md or
// skills, as of Claude 2.1.289), only the MCP servers --mcp-config names
// (none), every hook off, and no session saved.
var refreshArgs = []string{
	"-p", "/usage",
	"--safe-mode",
	"--strict-mcp-config",
	"--settings", `{"disableAllHooks":true}`,
	"--no-session-persistence",
}

// refetchesAfter is how old Claude lets its cache grow before /usage
// fetches anew.
const refetchesAfter = time.Minute

var errNotRenewed = errors.New("claude -p /usage left the usage cache as it was")

// RefreshUsage makes Claude refetch its account's usage into its global
// config cache, and waits: claude -p /usage in the attn home, marked as
// attn's own work (ATTN_INTERNAL=1), which the poll hides as a print
// session. Its output is dropped; only the cache counts, so a run that left
// it as it was failed.
func (a *Adapter) RefreshUsage(ctx context.Context) error {
	started := a.cfg.Now()
	path, err := a.ClaudePath()
	if err != nil {
		return err
	}
	_, err = a.cfg.Run(ctx, procutil.Cmd{
		Path:      path,
		Args:      refreshArgs,
		Env:       append(slices.Clone(a.env), "ATTN_INTERNAL=1"),
		Dir:       a.cfg.WorkDir,
		Timeout:   refreshTimeout,
		MaxStdout: maxRefreshStdout,
		MaxStderr: maxRefreshStderr,
	})
	// Claude exited 0 while a helper of its held the output open, so it did
	// its work; Run killed the helper.
	if err != nil && !errors.Is(err, procutil.ErrOutputLeftOpen) {
		return refreshFailed(err)
	}
	u, err := ReadUsageCache(a.cfg.UsageFile)
	if err != nil || u.State != model.UsageCached || u.FetchedAt.Before(started.Add(-refetchesAfter)) {
		return errNotRenewed
	}
	return nil
}

// refreshFailed says in attn's words why a refresh failed. A failure Claude
// reported on stderr is described by its exit status alone: stderr may
// quote the user's settings, account or the API's answer, and /v1/status
// and the daemon's log show what this returns.
func refreshFailed(err error) error {
	if exit, ok := errors.AsType[*procutil.ExitError](err); ok {
		return fmt.Errorf("claude -p /usage exited with status %d", exit.Code)
	}
	return fmt.Errorf("claude -p /usage: %w", err)
}

type globalConfig struct {
	OAuthAccount *struct {
		AccountUUID string `json:"accountUuid"`
	} `json:"oauthAccount"`
	CachedUsage *struct {
		FetchedAtMs float64 `json:"fetchedAtMs"`
		AccountUUID string  `json:"accountUuid"`
		Utilization struct {
			FiveHour *cachedWindow `json:"five_hour"`
			SevenDay *cachedWindow `json:"seven_day"`
		} `json:"utilization"`
	} `json:"cachedUsageUtilization"`
}

// cachedWindow is one usage window as Claude caches it. Its fields are raw
// JSON, so a value of another type reads as no number rather than zero.
type cachedWindow struct {
	Utilization any `json:"utilization"`
	ResetsAt    any `json:"resets_at"`
}

// ReadUsageCache reads the usage cached in Claude's global config at path.
// A mistyped field is dropped alone; a file that isn't JSON (mid-rewrite,
// say) or exceeds maxGlobalConfigBytes is an error. Errors don't name the
// path.
func ReadUsageCache(path string) (harness.Usage, error) {
	c, err := readGlobalConfig(path)
	if err != nil {
		return harness.Usage{Limits: limits(time.Time{}, nil, nil)}, err
	}
	return c.usage(), nil
}

var (
	errMalformedGlobalConfig = errors.New("invalid JSON")
	errUnexpectedJSONEOF     = errors.New("unexpected end of JSON input")
)

func jsonReadErr(err error) error {
	if errors.Is(err, io.EOF) {
		return errUnexpectedJSONEOF
	}
	return errMalformedGlobalConfig
}

func readGlobalConfig(path string) (globalConfig, error) {
	f, err := openRegular(path)
	if err != nil {
		return globalConfig{}, withoutPath(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return globalConfig{}, withoutPath(err)
	}
	if info.Size() > maxGlobalConfigBytes {
		return globalConfig{}, errGlobalConfigTooLarge
	}
	lim := &io.LimitedReader{R: f, N: maxGlobalConfigBytes + 1}
	c, err := parseGlobalConfigStream(bufio.NewReaderSize(lim, 32*1024))
	if lim.N == 0 {
		return globalConfig{}, errGlobalConfigTooLarge
	}
	if err != nil {
		if _, isIO := errors.AsType[*fs.PathError](err); isIO {
			return globalConfig{}, withoutPath(err)
		}
		return globalConfig{}, fmt.Errorf("not JSON: %w", err)
	}
	return c, nil
}

// parseGlobalConfigStream streams a JSON file, decoding only top-level
// "oauthAccount" and "cachedUsageUtilization" while validating and skipping
// every other value without allocating it into memory.
func parseGlobalConfigStream(r *bufio.Reader) (globalConfig, error) {
	c, err := skipJSONSpace(r)
	if err != nil {
		return globalConfig{}, jsonReadErr(err)
	}
	var out globalConfig
	if c != '{' {
		// Any other valid JSON value (e.g. null, []) yields empty globalConfig,
		// matching json.Unmarshal ignoring *json.UnmarshalTypeError.
		if err := skipConfigJSONValue(r, 0); err != nil {
			return globalConfig{}, err
		}
		return out, expectJSONEOF(r)
	}
	_, _ = r.ReadByte()
	c, err = skipJSONSpace(r)
	if err != nil {
		return globalConfig{}, jsonReadErr(err)
	}
	if c == '}' {
		_, _ = r.ReadByte()
		return out, expectJSONEOF(r)
	}
	var keyBuf, valBuf bytes.Buffer
	for {
		c, err = skipJSONSpace(r)
		if err != nil {
			return globalConfig{}, jsonReadErr(err)
		}
		if c != '"' {
			return globalConfig{}, errMalformedGlobalConfig
		}
		keyBuf.Reset()
		if err := readConfigJSONString(r, &keyBuf); err != nil {
			return globalConfig{}, err
		}
		c, err = skipJSONSpace(r)
		if err != nil {
			return globalConfig{}, jsonReadErr(err)
		}
		if c != ':' {
			return globalConfig{}, errMalformedGlobalConfig
		}
		_, _ = r.ReadByte()
		keyBytes := keyBuf.Bytes()
		// Decode only the two top-level keys we care about; skip everything else.
		switch {
		case bytes.Equal(keyBytes, []byte(`"oauthAccount"`)):
			valBuf.Reset()
			if err := captureJSONValue(r, &valBuf, 0); err != nil {
				return globalConfig{}, err
			}
			if uerr := json.Unmarshal(valBuf.Bytes(), &out.OAuthAccount); uerr != nil {
				if _, mistyped := errors.AsType[*json.UnmarshalTypeError](uerr); !mistyped {
					return globalConfig{}, errMalformedGlobalConfig
				}
			}
		case bytes.Equal(keyBytes, []byte(`"cachedUsageUtilization"`)):
			valBuf.Reset()
			if err := captureJSONValue(r, &valBuf, 0); err != nil {
				return globalConfig{}, err
			}
			if uerr := json.Unmarshal(valBuf.Bytes(), &out.CachedUsage); uerr != nil {
				if _, mistyped := errors.AsType[*json.UnmarshalTypeError](uerr); !mistyped {
					return globalConfig{}, errMalformedGlobalConfig
				}
			}
		default:
			if err := skipConfigJSONValue(r, 0); err != nil {
				return globalConfig{}, err
			}
		}
		c, err = skipJSONSpace(r)
		if err != nil {
			return globalConfig{}, jsonReadErr(err)
		}
		if c == ',' {
			_, _ = r.ReadByte()
			continue
		}
		if c == '}' {
			_, _ = r.ReadByte()
			return out, expectJSONEOF(r)
		}
		return globalConfig{}, errMalformedGlobalConfig
	}
}

const maxJSONNesting = 10000

func skipJSONSpace(r *bufio.Reader) (byte, error) {
	for {
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			_ = r.UnreadByte()
			return b, nil
		}
	}
}

func expectJSONEOF(r *bufio.Reader) error {
	_, err := skipJSONSpace(r)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return errMalformedGlobalConfig
}

func skipConfigJSONValue(r *bufio.Reader, depth int) error {
	return scanJSONValue(r, nil, depth)
}

func captureJSONValue(r *bufio.Reader, dst *bytes.Buffer, depth int) error {
	return scanJSONValue(r, dst, depth)
}

func scanJSONValue(r *bufio.Reader, dst *bytes.Buffer, depth int) error {
	if depth > maxJSONNesting {
		return errMalformedGlobalConfig
	}
	c, err := skipJSONSpace(r)
	if err != nil {
		return jsonReadErr(err)
	}
	switch c {
	case '"':
		return readConfigJSONString(r, dst)
	case '{':
		_, _ = r.ReadByte()
		if dst != nil {
			dst.WriteByte('{')
		}
		c, err = skipJSONSpace(r)
		if err != nil {
			return jsonReadErr(err)
		}
		if c == '}' {
			_, _ = r.ReadByte()
			if dst != nil {
				dst.WriteByte('}')
			}
			return nil
		}
		for {
			c, err = skipJSONSpace(r)
			if err != nil {
				return jsonReadErr(err)
			}
			if c != '"' {
				return errMalformedGlobalConfig
			}
			if err := readConfigJSONString(r, dst); err != nil {
				return err
			}
			c, err = skipJSONSpace(r)
			if err != nil {
				return jsonReadErr(err)
			}
			if c != ':' {
				return errMalformedGlobalConfig
			}
			_, _ = r.ReadByte()
			if dst != nil {
				dst.WriteByte(':')
			}
			if err := scanJSONValue(r, dst, depth+1); err != nil {
				return err
			}
			c, err = skipJSONSpace(r)
			if err != nil {
				return jsonReadErr(err)
			}
			if c == ',' {
				_, _ = r.ReadByte()
				if dst != nil {
					dst.WriteByte(',')
				}
				continue
			}
			if c == '}' {
				_, _ = r.ReadByte()
				if dst != nil {
					dst.WriteByte('}')
				}
				return nil
			}
			return errMalformedGlobalConfig
		}
	case '[':
		_, _ = r.ReadByte()
		if dst != nil {
			dst.WriteByte('[')
		}
		c, err = skipJSONSpace(r)
		if err != nil {
			return jsonReadErr(err)
		}
		if c == ']' {
			_, _ = r.ReadByte()
			if dst != nil {
				dst.WriteByte(']')
			}
			return nil
		}
		for {
			if err := scanJSONValue(r, dst, depth+1); err != nil {
				return err
			}
			c, err = skipJSONSpace(r)
			if err != nil {
				return jsonReadErr(err)
			}
			if c == ',' {
				_, _ = r.ReadByte()
				if dst != nil {
					dst.WriteByte(',')
				}
				continue
			}
			if c == ']' {
				_, _ = r.ReadByte()
				if dst != nil {
					dst.WriteByte(']')
				}
				return nil
			}
			return errMalformedGlobalConfig
		}
	case 't':
		return readJSONLiteral(r, "true", dst)
	case 'f':
		return readJSONLiteral(r, "false", dst)
	case 'n':
		return readJSONLiteral(r, "null", dst)
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return readJSONNumber(r, dst)
	default:
		return errMalformedGlobalConfig
	}
}

func readConfigJSONString(r *bufio.Reader, dst *bytes.Buffer) error {
	b, err := r.ReadByte()
	if err != nil {
		return jsonReadErr(err)
	}
	if b != '"' {
		return errMalformedGlobalConfig
	}
	if dst != nil {
		dst.WriteByte('"')
	}
	for {
		b, err = r.ReadByte()
		if err != nil {
			return jsonReadErr(err)
		}
		if b < 0x20 {
			return errMalformedGlobalConfig
		}
		if dst != nil {
			dst.WriteByte(b)
		}
		if b == '"' {
			return nil
		}
		if b == '\\' {
			esc, err := r.ReadByte()
			if err != nil {
				return jsonReadErr(err)
			}
			if dst != nil {
				dst.WriteByte(esc)
			}
			switch esc {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			case 'u':
				for range 4 {
					h, err := r.ReadByte()
					if err != nil {
						return jsonReadErr(err)
					}
					if !isHex(h) {
						return errMalformedGlobalConfig
					}
					if dst != nil {
						dst.WriteByte(h)
					}
				}
			default:
				return errMalformedGlobalConfig
			}
		}
	}
}

func isHex(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F'
}

func readJSONLiteral(r *bufio.Reader, lit string, dst *bytes.Buffer) error {
	for i := range len(lit) {
		b, err := r.ReadByte()
		if err != nil {
			return jsonReadErr(err)
		}
		if b != lit[i] {
			return errMalformedGlobalConfig
		}
		if dst != nil {
			dst.WriteByte(b)
		}
	}
	return nil
}

func readJSONNumber(r *bufio.Reader, dst *bytes.Buffer) error {
	b, err := r.ReadByte()
	if err != nil {
		return errMalformedGlobalConfig
	}
	if b == '-' {
		if dst != nil {
			dst.WriteByte(b)
		}
		b, err = r.ReadByte()
		if err != nil {
			return errMalformedGlobalConfig
		}
	}
	switch {
	case b == '0':
		if dst != nil {
			dst.WriteByte(b)
		}
	case b >= '1' && b <= '9':
		if dst != nil {
			dst.WriteByte(b)
		}
		for {
			b, err = r.ReadByte()
			if err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}
				return errMalformedGlobalConfig
			}
			if b >= '0' && b <= '9' {
				if dst != nil {
					dst.WriteByte(b)
				}
				continue
			}
			_ = r.UnreadByte()
			break
		}
	default:
		return errMalformedGlobalConfig
	}
	b, err = r.ReadByte()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return errMalformedGlobalConfig
	}
	if b == '.' {
		if dst != nil {
			dst.WriteByte(b)
		}
		digits := 0
		for {
			b, err = r.ReadByte()
			if err != nil {
				if errors.Is(err, io.EOF) {
					if digits == 0 {
						return errMalformedGlobalConfig
					}
					return nil
				}
				return errMalformedGlobalConfig
			}
			if b >= '0' && b <= '9' {
				digits++
				if dst != nil {
					dst.WriteByte(b)
				}
				continue
			}
			_ = r.UnreadByte()
			break
		}
		if digits == 0 {
			return errMalformedGlobalConfig
		}
		b, err = r.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return errMalformedGlobalConfig
		}
	}
	if b == 'e' || b == 'E' {
		if dst != nil {
			dst.WriteByte(b)
		}
		b, err = r.ReadByte()
		if err != nil {
			return errMalformedGlobalConfig
		}
		if b == '+' || b == '-' {
			if dst != nil {
				dst.WriteByte(b)
			}
			b, err = r.ReadByte()
			if err != nil {
				return errMalformedGlobalConfig
			}
		}
		if b < '0' || b > '9' {
			return errMalformedGlobalConfig
		}
		if dst != nil {
			dst.WriteByte(b)
		}
		for {
			b, err = r.ReadByte()
			if err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}
				return errMalformedGlobalConfig
			}
			if b >= '0' && b <= '9' {
				if dst != nil {
					dst.WriteByte(b)
				}
				continue
			}
			_ = r.UnreadByte()
			break
		}
		return nil
	}
	_ = r.UnreadByte()
	return nil
}

// withoutPath strips the path a *fs.PathError names from err.
func withoutPath(err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		return pe.Err
	}
	return err
}

// limits is Claude's one limit, read at reportedAt, with both its windows
// whether or not Claude caches a number for them.
func limits(reportedAt time.Time, five, seven *cachedWindow) []model.UsageLimit {
	return []model.UsageLimit{{ID: ID, ReportedAt: reportedAt, Windows: []model.LimitWindow{
		five.window("five_hour", model.FiveHourMinutes),
		seven.window("seven_day", model.SevenDayMinutes),
	}}}
}

// usage returns what c caches of the signed-in account's usage. A cache
// written for another account, or for an unnamed one, or undated, isn't
// that account's.
func (c globalConfig) usage() harness.Usage {
	none := func(state model.UsageCacheState) harness.Usage {
		return harness.Usage{State: state, Limits: limits(time.Time{}, nil, nil)}
	}
	var account string
	if c.OAuthAccount != nil {
		account = c.OAuthAccount.AccountUUID
	}
	cached := c.CachedUsage
	switch {
	case account == "":
		return none(model.UsageNoAccount)
	case cached == nil:
		return none(model.UsageNotCached)
	case cached.AccountUUID != account:
		return none(model.UsageOtherAccount)
	}
	ms := cached.FetchedAtMs
	if ms < 1 || ms > maxResetsAt*1000 {
		return none(model.UsageNotCached)
	}
	fetched := time.UnixMilli(int64(ms)).UTC()
	return harness.Usage{
		State:     model.UsageCached,
		FetchedAt: fetched,
		Limits:    limits(fetched, cached.Utilization.FiveHour, cached.Utilization.SevenDay),
	}
}

// Bounds on a usage window's numbers, past which they aren't a window's.
const (
	maxUsedPercent = 1000
	// maxResetsAt is 2100-01-01 in Unix seconds.
	maxResetsAt = 4102444800
)

// window is w as the limit's window slot, minutes long: without a number
// unless w is whole, a percentage of at least 0 and a reset time.
func (w *cachedWindow) window(slot string, minutes int) model.LimitWindow {
	out := model.LimitWindow{Slot: slot, Minutes: minutes}
	if w == nil {
		return out
	}
	used, isNumber := w.Utilization.(float64)
	text, isText := w.ResetsAt.(string)
	if !isNumber || !isText {
		return out
	}
	resets, err := time.Parse(time.RFC3339Nano, text)
	if err != nil || used < 0 || used > maxUsedPercent || resets.Unix() < 1 || resets.Unix() > maxResetsAt {
		return out
	}
	out.UsedPercent, out.ResetsAt = &used, resets.UTC()
	return out
}
