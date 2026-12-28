// Package scripts holds attn's install script, which attn upgrade runs again.
package scripts

import _ "embed"

// Install is install.sh.
//
//go:embed install.sh
var Install []byte
