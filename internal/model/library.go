package model

import (
	"path/filepath"
	"regexp"
	"time"
)

// The kinds of item in your library, in the order they are listed.
const (
	LibraryRule     = "rule"
	LibraryWorkflow = "workflow"
	LibraryNote     = "note"
)

// LibraryKinds is every kind of item in your library, in the order they are
// listed.
var LibraryKinds = []string{LibraryRule, LibraryWorkflow, LibraryNote}

// LibraryNameRule is what an item can be called, and MaxLibraryName the longest
// that can be.
const (
	LibraryNameRule = "letters, digits, - and _, 64 at most"
	MaxLibraryName  = 64
)

// LibraryExt ends the name of an item's file.
const LibraryExt = ".md"

// libraryName holds no separator and no dot, so no name leads out of its kind's
// folder.
var libraryName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// IsLibraryName reports whether an item can be called name.
func IsLibraryName(name string) bool { return libraryName.MatchString(name) }

// LibraryFolder is the folder of kind's items in the library.
func LibraryFolder(kind string) string { return kind + "s" }

// The library's refusals, as RFC 7807 type URIs, for clients to tell apart.
const (
	// ProblemLibraryChanged: the item changed, or was removed, since the version
	// the write names.
	ProblemLibraryChanged = "urn:attn:problem:library-changed"
	// ProblemLibraryExists: a write that names no version would replace an item.
	ProblemLibraryExists = "urn:attn:problem:library-exists"
	// ProblemLibraryRefused: a file attn doesn't read, write or remove, or past a
	// bound.
	ProblemLibraryRefused = "urn:attn:problem:library-refused"
)

// Library is your rules, workflows and notes, each a markdown file under Dir:
// the rules first, then the workflows, then the notes, each kind by title.
type Library struct {
	Dir   string        `json:"dir"`
	Items []LibraryItem `json:"items"`
	// Search is the words the items were narrowed to, cleaned; "" for all.
	Search string `json:"search,omitempty"`
	// Problems say what of the folder isn't listed, and why.
	Problems []string `json:"problems,omitempty"`
}

// LibraryItem is one of your library's files.
type LibraryItem struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Title is the file's first heading, else its name; About its first
	// paragraph, on one line.
	Title string `json:"title"`
	About string `json:"about,omitempty"`
	// Path is where the file is, for your editor; "" for what attn doesn't open:
	// a link, a folder.
	Path string `json:"path,omitempty"`
	// Version is a hash of the text, which a write names; "" for a file attn
	// doesn't read.
	Version   string    `json:"version,omitempty"`
	ChangedAt time.Time `json:"changed_at"`
	// Problem is why attn doesn't read the file.
	Problem string `json:"problem,omitempty"`
}

// Named reports whether the item's kind and name lead to its file, as the API's
// routes take them. They don't for a link, a folder, or a file without .md, which
// can sit beside the item of the same name.
func (it LibraryItem) Named() bool {
	return IsLibraryName(it.Name) && filepath.Base(it.Path) == it.Name+LibraryExt
}

// LibraryText is an item with the whole of its text.
type LibraryText struct {
	LibraryItem

	Text string `json:"text"`
}

// LibraryWrite is an item's new text.
type LibraryWrite struct {
	Text string `json:"text"`
}

// LibraryRemoved is where a removed item's file is now.
type LibraryRemoved struct {
	Path string `json:"path"`
}
