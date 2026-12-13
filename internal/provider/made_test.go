package provider_test

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/providertest"
)

// A machine's name is its host's and 6 hex digits, from which its host is
// known again; an id of any other shape names none.
func TestNameFor(t *testing.T) {
	name, err := provider.NameFor("sb-3")
	if err != nil || !regexp.MustCompile(`^sb-3-[0-9a-f]{6}$`).MatchString(name) || provider.MadeFor(name) != "sb-3" {
		t.Errorf("named %q, %v, for %q", name, err, provider.MadeFor(name))
	}
	for id, host := range map[string]string{"sb3-3fa9c2": "sb3", "sb-3fa9c2-000000": "sb-3fa9c2", "scratch": "", "sb3-3fa9c": "", "sb3-3FA9C2": "", "-3fa9c2": ""} {
		if got := provider.MadeFor(id); got != host {
			t.Errorf("%s was made for %q, want %q", id, got, host)
		}
	}
}

// Of a good list, the machines this attn made that no host names are kept,
// by id, each good list's in place of the last's; a failed one leaves
// them, and one that changes nothing isn't told.
func TestKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		held := running
		held.Ours = true
		left := provider.Machine{ID: "sb3-3fa9c2", State: model.MachineRunning, Ours: true}
		older := provider.Machine{ID: "a-0a1b2c", State: model.MachineAsleep, Ours: true}
		theirs := provider.Machine{ID: "scratch", State: model.MachineRunning}
		fake := fakeWith(held, left, theirs, older)
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake}, 0)
		w.run(t)
		if got := w.keeps("fake"); !slices.Equal(got, []string{"a-0a1b2c asleep", "sb3-3fa9c2 running"}) || w.tells() != 1 {
			t.Errorf("kept %q, told %d times", got, w.tells())
		}
		after(5 * time.Minute)
		if w.tells() != 1 {
			t.Errorf("the same list told %d times", w.tells())
		}
		fake.Set([]provider.Machine{held}, map[provider.Verb]providertest.Fault{provider.VerbList: {Err: &provider.Error{Type: provider.Transient, Why: "down"}}})
		after(5 * time.Minute)
		if got := w.keeps("fake"); len(got) != 2 {
			t.Errorf("a failed list left %q", got)
		}
		left.State = model.MachineAsleep
		fake.Set([]provider.Machine{held, left}, nil)
		after(time.Minute)
		if got := w.keeps("fake"); !slices.Equal(got, []string{"sb3-3fa9c2 asleep"}) {
			t.Errorf("the next good list left %q", got)
		}
	})
}

// A provider no host names is asked nothing, its Info neither, while attn
// has no mark of it; one marked is listed within a minute, then every five,
// backing off as any other. The mark stays while a machine of attn's is
// there, and through an empty list asked within 15 minutes of it; a later
// one takes it away, and the provider is asked nothing again. A mark that
// can't be taken away is tried again at the next list.
func TestAProviderWithNoHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith()
		w := newWatching([]config.Host{{Name: "box", SSH: "dev@box"}}, provider.Registry{"fake": fake}, 0)
		w.run(t)
		after(3 * time.Hour)
		if asked := fake.Asked(); len(asked) != 0 {
			t.Fatalf("with no host and no mark, asked %q", asked)
		}
		after(30 * time.Second)
		w.marks.mark("fake")
		after(30 * time.Second)
		if asked := fake.Asked(); !slices.Equal(asked, []provider.Verb{provider.VerbInfo, provider.VerbList}) {
			t.Errorf("within a minute of the mark, asked %q", asked)
		}
		after(4*time.Minute + 59*time.Second)
		if lists(fake) != 1 {
			t.Errorf("before five minutes, %d lists", lists(fake))
		}
		after(time.Second)
		fake.Set([]provider.Machine{{ID: "sb3-3fa9c2", State: model.MachineRunning, Ours: true}}, nil)
		after(5 * time.Minute)
		if lists(fake) != 3 || !slices.Equal(w.keeps("fake"), []string{"sb3-3fa9c2 running"}) {
			t.Errorf("made: %d lists, kept %q", lists(fake), w.keeps("fake"))
		}
		fake.Set(nil, map[provider.Verb]providertest.Fault{provider.VerbList: {Err: &provider.Error{Type: provider.Transient, Why: "down"}}})
		after(5 * time.Minute)
		after(time.Minute)
		if lists(fake) != 5 {
			t.Errorf("after a failure, %d lists, want the backoff's", lists(fake))
		}
		w.marks.mark("fake") // its age anew: an empty list isn't late enough yet
		fake.Set(nil, nil)
		w.marks.fail(nil, errors.New("read-only file system"))
		after(12 * time.Minute)
		if w.marks.tries() != 0 || len(w.keeps("fake")) != 0 {
			t.Errorf("within 15 minutes of the mark: %d taken away, kept %q", w.marks.tries(), w.keeps("fake"))
		}
		after(8 * time.Minute)
		if w.marks.tries() == 0 || strings.Count(w.logs.String(), "read-only file system") != w.marks.tries() {
			t.Errorf("a mark that can't go: tried %d times\n%s", w.marks.tries(), w.logs)
		}
		w.marks.fail(nil, nil)
		after(5 * time.Minute)
		if _, marked, _ := w.marks.At("fake"); marked {
			t.Error("the mark stays after a list long after it names nothing of attn's")
		}
		n := len(fake.Asked())
		after(3 * time.Hour)
		if got := len(fake.Asked()); got != n {
			t.Errorf("with the mark gone, asked %d more times", got-n)
		}
	})
}

// A mark made while a provider's hosts are all well lists it within a
// minute, not at the next five; one it can't read is said once, and lists
// nothing.
func TestANewMarkLists(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith(running)
		other := fakeWith()
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake, "other": other}, 0)
		w.run(t)
		after(90 * time.Second)
		w.marks.mark("fake")
		after(30 * time.Second)
		if lists(fake) != 2 {
			t.Errorf("%d lists within a minute of the mark, want one more", lists(fake))
		}
		after(4 * time.Minute)
		if lists(fake) != 2 {
			t.Errorf("%d lists: one mark listed twice", lists(fake))
		}
		w.marks.fail(errors.New("permission denied"), nil)
		after(10 * time.Minute)
		if len(other.Asked()) != 0 || strings.Count(w.logs.String(), "provider=other err=\"permission denied\"") != 1 {
			t.Errorf("a mark it can't read: asked %q\n%s", other.Asked(), w.logs)
		}
	})
}
