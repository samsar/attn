// Package news is what each release of attn brought, as the board tells you
// after an upgrade.
package news

import "github.com/samsar/attn/internal/version"

// Release is what version brought: Headline in a few words, which a toast shows
// with the version before it, and Lines the rest.
type Release struct {
	Version  string
	Headline string
	Lines    []string
}

// Releases are the releases there is something to say of, newest first.
var Releases = []Release{
	{
		Version:  "v0.5.0",
		Headline: "setup, upgrades by themselves, and Linux",
		Lines: []string{
			"attn finds the coding agents you have by itself, with nothing to turn on in config.yaml. S on the board, or attn setup, connects them.",
			"After an upgrade the daemon and an open board move to the new attn by themselves, and attn's hooks follow.",
			"attn upgrade brings the newest version, however attn was installed; --check only looks.",
			"attn runs on Linux, installed by a script. Enter goes to your kitty and WezTerm tabs.",
			"An agent can install and check attn for you: attn setup --plan --json, attn doctor --json, attn docs agents.",
		},
	},
}

// Since are the releases after version from, up to version to, newest first.
func Since(from, to string) []Release {
	var out []Release
	for _, r := range Releases {
		if version.Newer(r.Version, from) && !version.Newer(r.Version, to) {
			out = append(out, r)
		}
	}
	return out
}
