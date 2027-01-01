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
		Version:  "v0.7.0",
		Headline: "a chief that learns how you work",
		Lines: []string{
			"As a task ends, the chief (~) may suggest a lesson to keep, as a card in its view (4): y keeps it, r changes the words, x says no for good.",
			"Once a week it goes through what you typed in all your sessions, and suggests lessons, or rules and workflows for your library (7). This goes to Claude on your plan; chief: review: off stops it.",
			"It may propose changes to its own instructions. You see them line by line, and can take them back.",
			"It searches the web, and tells you of a task that has gone quiet.",
			"On Linux, attn opens tabs and windows in Ghostty 1.4, and brings them forward on Hyprland.",
		},
	},
	{
		Version:  "v0.6.1",
		Headline: "a chief that runs your tasks, and a board that fits a phone",
		Lines: []string{
			"Tell the chief (~) what you want done: it starts an agent for each task, hears from them, and brings you what only you can settle.",
			"Its view (4) shows one card at a time. Answer a decision there with 1 to 4, or r in your own words.",
			"Your library (7) keeps your rules, workflows and notes, as files you edit in your own editor.",
			"Under 60 columns every view fits a phone, and takes taps.",
			"z shows more or less, in place of ctrl+z. The chief's errands and shift change are gone.",
		},
	},
	{
		Version:  "v0.6.0",
		Headline: "search on every agent and host, and a new look",
		Lines: []string{
			"Search (6) finds what was said in Codex and OpenCode too, and on your hosts.",
			"attn reply reaches OpenCode agents. They restart onto a new version, and a session of yours opens in attn beside your own window.",
			"An agent's Overview is one column: its goal first, then what you asked and what it answered.",
			"Every popup looks and works the same, and New agent remembers the last host and agent you chose.",
		},
	},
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
