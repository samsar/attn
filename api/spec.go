// Package api is the attn daemon's API contract, openapi.yaml, built into
// attn so that what it says of its API is this build's.
package api

import _ "embed" // for the spec

// Spec is openapi.yaml as this build has it.
//
//go:embed openapi.yaml
var Spec []byte
