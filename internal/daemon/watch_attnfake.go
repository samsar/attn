//go:build attnfake

package daemon

import (
	"os"
	"time"
)

// A build with the attnfake tag lists every provider as often as
// ATTN_PROVIDER_EVERY says while all is well, so the end-to-end tests
// see a machine change within a second. make build never sets the tag.
func init() {
	if every, err := time.ParseDuration(os.Getenv("ATTN_PROVIDER_EVERY")); err == nil && every > 0 {
		watchEvery = every
	}
}
