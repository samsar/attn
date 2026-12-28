package harness

import "time"

// Installer puts attn's hooks in a harness and takes them out. They are lines
// in a file the harness shares with everyone's hooks, or a folder of attn's
// alone (model.HarnessFacts.Plugin).
type Installer interface {
	// In is where they go: the file, or the folder the harness looks for
	// plugins in.
	In(p Place) string
	// Path is in as attn names it to you: the file, or attn's own folder.
	Path(in string) string
	// Put puts them in, changing nothing where they are in already. An error
	// says what to do about it, a harness too old for them included, and names
	// the file it is about: it may be printed among other harnesses'.
	Put(s Site) (Edit, error)
	// Take takes them out, leaving all else as it was, and where there are none
	// changes nothing.
	Take(s Site) (Edit, error)
	// Stand says how hooks that run s.Attn, as any build of it wrote them,
	// stand there.
	Stand(s Site) Stand
}

// Stand is how attn's hooks stand in a harness: not in it, in it and waiting
// for you, or running.
type Stand struct {
	In bool
	// Waiting is what you do before the harness runs the hooks that are in it,
	// approve them there say; "" where it runs them.
	Waiting string
}

// Place is the environment a harness's things are found by.
type Place struct {
	Getenv   func(string) string
	UserHome string
	// OnHost says it is a host's login shell's.
	OnHost bool
}

// Site is one place attn's hooks go, and the attn they run.
type Site struct {
	// In is where, as Installer.In says it, or said it when they were put in.
	In string
	// Attn is the absolute path of the attn they run.
	Attn string
	// OnHost says whose any other attn's hooks there are. On a host they are
	// someone else's: Put leaves them and adds none beside them, and Take takes
	// out Attn's alone. On this Mac they are an older or a moved attn's: Put
	// replaces them, and Take takes out every attn's.
	OnHost bool
	// MakesHome says the harness is about to run here, which makes the folder it
	// keeps its things in where that isn't there yet: Put may make it, for hooks
	// that go in it.
	MakesHome bool
	// Bin is the harness's executable here, "" where none is found.
	Bin string
	// Backups is the folder a file of the harness's is copied into before it
	// changes, the copy named by Now.
	Backups string
	Now     time.Time
	// Without are the events a Put adds no hook for, as you took attn's out of
	// them.
	Without []string
	// Dry has a Put write nothing: its Edit's Changed says whether it would.
	Dry bool
}

// Edit is what a Put or a Take did.
type Edit struct {
	Changed bool
	// Backup is the copy of the file as it was, "" where there is none.
	Backup string
	// Theirs: on a host, someone else's hooks are there, or files attn didn't
	// write, so attn's didn't go in.
	Theirs bool
	// NoHome: on a host, the harness has never run, so there is nowhere yet for
	// its hooks. They go in as an agent starts there.
	NoHome bool
	// Did says it in a line, and Next what follows from it, or what you do about
	// it, each "" for nothing to say.
	Did, Next string
	// Reports says what now reports to which attn home, such as "the hooks report
	// to the attn home of each Claude session's environment"; "" where nothing
	// new does.
	Reports string
}
