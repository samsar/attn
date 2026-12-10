//go:build attnfake

package builtins

import (
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/fakeprov"
)

// A build with the attnfake tag has the fake provider, its machines the file
// the environment's ATTN_FAKE_PROVIDER names, so an end-to-end test can put
// a fake machine to sleep under a real daemon. It runs no process, so it
// takes no slot.
func init() {
	tagged[fakeprov.Name] = func(o Options, _ *provider.Slots) provider.Provider { return fakeprov.FromEnv(o.Env) }
}
