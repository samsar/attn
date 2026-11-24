package model

import "time"

// AskStar names the ask for a star for attn's repository, which attn makes
// once, ever, after StarAgents agents.
const AskStar = "star"

// StarAgents is how many agents attn keeps, hosted or adopted, the chief's
// desks not counted, before it asks for a star.
const StarAgents = 5

// RepoURL is attn's repository, where a star goes.
const RepoURL = "https://github.com/samsar/attn"

// Ask is an ask attn made: its name, and when it was first made.
type Ask struct {
	Name    string    `json:"name"`
	AskedAt time.Time `json:"asked_at"`
}
