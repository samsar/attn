package model

import "time"

// HostLocal names the daemon's own machine; every other host is named in
// config.yaml's hosts:.
const HostLocal = "local"

// Remote reports whether a runs on a host other than this Mac.
func (a Agent) Remote() bool { return a.Host != "" && a.Host != HostLocal }

// HostKind is how attn reaches a host's node.
type HostKind string

const (
	// HostKindLocal is the daemon's own node, in its process.
	HostKindLocal HostKind = "local"
	// HostKindExec is a node reached by running config.yaml's exec:
	// command, whose stdin and stdout reach attn node dial-stdio there.
	HostKindExec HostKind = "exec"
)

// HostState is how a host's node is answering.
type HostState string

const (
	// HostConnecting: not yet reached since the daemon started.
	HostConnecting HostState = "connecting"
	HostConnected  HostState = "connected"
	// HostOffline: its node doesn't answer now. Its agents show since
	// when, and are never marked ended.
	HostOffline HostState = "offline"
	// HostRefused: its node answers but attn won't use it: another attn
	// build, or a node another host already reaches.
	HostRefused HostState = "refused"
)

// Host is one entry of GET /v1/hosts.
type Host struct {
	// Name is the host's name in config.yaml, or local.
	Name  string    `json:"name"`
	Kind  HostKind  `json:"kind"`
	State HostState `json:"state"`
	// Why says why it isn't connected.
	Since time.Time `json:"since,omitzero"`
	Why   string    `json:"why,omitempty"`
	// Node is what its last handshake said; absent before any.
	Node *HostNode `json:"node,omitempty"`
	// Gap is the last gap in what attn read of the node's log, kept until
	// the next gap or a daemon restart.
	Gap *HostGap `json:"gap,omitempty"`
}

// HostGap is a stretch of a host's log attn couldn't read, by the host's
// clock. Records is 0 when the node can't count them. Why is the log
// over its cap, restarted, a failed write there, or a skipped record.
type HostGap struct {
	From    time.Time `json:"from,omitzero"`
	To      time.Time `json:"to,omitzero"`
	Records int       `json:"records,omitempty"`
	Why     string    `json:"why"`
}

// HostNode is a host's node as its handshake says. Hash is the SHA-256 of
// its executable; SkewMS is its clock's offset from this Mac's, positive
// when ahead.
type HostNode struct {
	ID      string `json:"id"`
	Machine string `json:"machine"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Hash    string `json:"hash,omitempty"`
	SkewMS  int64  `json:"skew_ms"`
}

// Hosts is GET /v1/hosts, local first.
type Hosts struct {
	Hosts []Host `json:"hosts"`
}
