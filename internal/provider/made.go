package provider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"time"
)

// MaxCreated is how many machines attn may have made with a provider
// before it refuses to make another: a machine may bill for as long as it
// lasts.
const MaxCreated = 3

// markKept is how old a provider's mark must be, as a list is asked, for
// that list to show whether the machine it was made for is there: longer
// than a create may take.
const markKept = createLimit + 5*time.Minute

// Marks say when attn last set out to make a machine with each provider,
// so a machine no host holds, as a create cut off leaves it, is looked for
// where there may be one, and no provider is asked anything for nothing.
type Marks interface {
	// At is when attn last set out to make one with provider; ok is false
	// where there is no mark.
	At(provider string) (at time.Time, ok bool, err error)
	// Clear takes away provider's mark of at, leaving one made since.
	Clear(ctx context.Context, provider string, at time.Time) error
}

var madeName = regexp.MustCompile(`^(.+)-[0-9a-f]{6}$`)

// NameFor is a name for a machine made for host: <host>-<6 hex>, as a
// provider's names may be everyone's.
func NameFor(host string) (string, error) {
	suffix := make([]byte, 3)
	if _, err := rand.Read(suffix); err != nil {
		return "", err
	}
	return host + "-" + hex.EncodeToString(suffix), nil
}

// MadeFor is the host a machine NameFor named was made for, "" for an id
// of any other shape.
func MadeFor(id string) string {
	if m := madeName.FindStringSubmatch(id); m != nil {
		return m[1]
	}
	return ""
}
