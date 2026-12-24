// Package adapter lists the harnesses attn has an adapter for.
package adapter

import (
	"github.com/samsar/attn/internal/adapter/antigravity"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/harness"
)

// Kinds are those harnesses, in config.Known's order. Only a test changes it,
// adding a harness of its own.
var Kinds = harness.Kinds{claude.Kind, opencode.Kind, codex.Kind, antigravity.Kind}
