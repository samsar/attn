// Package wire carries the node contract (internal/node) over a byte
// stream: unencrypted HTTP/2 with prior knowledge, so one stream carries
// many calls and a watch at once, with JSON bodies under /node/v0/. A
// Server answers for a node on a listener (also taking HTTP/1.1 for curl);
// a Remote is a node.Node that reaches one over a stream it redials
// whenever it drops.
//
// v0 promises no compatibility between builds, so a Remote connects only
// to a node of its own build.
package wire

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/version"
)

const (
	// prefix begins every path of the contract.
	prefix = "/node/v0/"
	// Proto is the protocol this build speaks, and MinProto the oldest it
	// takes.
	Proto    = 0
	MinProto = 0
	// clockHeader carries the node's clock on every answer, so the Mac can
	// measure the skew between the two clocks.
	clockHeader = "Attn-Clock"
	// maxSnapshot and maxAnswer cap what the Mac reads of an answer; past
	// its cap a call fails. A snapshot of a few hundred runs is well under
	// a MiB, a transcript window under a few.
	maxSnapshot = 16 << 20
	maxAnswer   = 64 << 20
	// maxRequest caps what the node reads of a request; a reply's text and
	// an environment are the largest. maxHook caps a hook event, as the
	// daemon caps one.
	maxRequest = 4 << 20
	maxHook    = 16 << 10
	maxProblem = 64 << 10
	// maxLogPage is the most records a log page holds, and the default
	// when a read names no limit.
	maxLogPage = 500
	// maxRuns, maxQueuedRuns and maxHarnesses bound what a host's answer may
	// name, so an answer of many tiny entries can't make the daemon allocate
	// past these however few bytes it takes: a view holds maxRuns runs and
	// exits, the runs and exits a page queues (its records times the view
	// each carries) at most maxQueuedRuns, and a handshake maxHarnesses
	// harnesses.
	maxRuns       = 50_000
	maxQueuedRuns = 200_000
	maxHarnesses  = 64
	// pingAfter is how long either end lets a connection go silent before
	// pinging, and pingWait how long it waits for the answer, so a dead
	// stream drops within 30 s even when the transport under it hasn't
	// noticed.
	pingAfter = 15 * time.Second
	pingWait  = 15 * time.Second
)

// Hello is the node's handshake (GET /node/v0/hello). Hash is the SHA-256
// of the node's executable, read once at start; Log is set only for a
// node that keeps a log (node.Logged). Kept and Tmux say how a served node
// runs: what keeps it running, and the tmux its runtime found.
// InstalledBy is the attn that put the node there (node/install.json's
// by), read at each answer; empty for a node no attn installed, and from
// a build that doesn't say. Tmux is read at each answer too. Home is the
// node's user's home folder, where a new agent there starts by default.
type Hello struct {
	Proto       int             `json:"proto"`
	MinProto    int             `json:"min_proto"`
	Version     string          `json:"version"`
	Commit      string          `json:"commit"`
	Date        string          `json:"date"`
	Hash        string          `json:"hash"`
	OS          string          `json:"os"`
	Arch        string          `json:"arch"`
	Clock       time.Time       `json:"clock"`
	Info        node.Info       `json:"info"`
	Log         *node.LogInfo   `json:"log,omitempty"`
	Kept        *model.HostKept `json:"kept,omitempty"`
	Tmux        *model.HostTmux `json:"tmux,omitempty"`
	InstalledBy string          `json:"installed_by,omitempty"`
	Home        string          `json:"home,omitempty"`
}

// Owner is the attn whose node h's is: the one its log follows, else,
// while no attn follows it, the one that installed it; "" for none.
// followed says which.
func (h Hello) Owner() (attn string, followed bool) {
	if h.Log != nil && h.Log.Follows != "" {
		return h.Log.Follows, true
	}
	return h.InstalledBy, false
}

// Self returns this build's handshake for a node with the given info and
// executable hash.
func Self(info node.Info, hash string) Hello {
	return Hello{
		Proto: Proto, MinProto: MinProto,
		Version: version.Version, Commit: version.Commit, Date: version.Date,
		Hash: hash, OS: runtime.GOOS, Arch: runtime.GOARCH, Info: info,
	}
}

// HashFile returns the hex SHA-256 of the file at path.
func HashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("hash %s: %w", path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash %s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// protocols is unencrypted HTTP/2, plus HTTP/1.1 where a person may use
// curl.
func protocols(http1 bool) *http.Protocols {
	var p http.Protocols
	p.SetUnencryptedHTTP2(true)
	p.SetHTTP1(http1)
	return &p
}

// http2Config pings a silent connection; both ends use it.
func http2Config() *http.HTTP2Config {
	return &http.HTTP2Config{SendPingTimeout: pingAfter, PingTimeout: pingWait}
}
