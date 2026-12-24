package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// response writes what one response of thread used, and the thread with it.
func (s *script) response(thread, id string, used, soFar tokens) *script {
	count := func(c tokens) string {
		return fmt.Sprintf(`{"input_tokens":%d,"cached_input_tokens":%d,"cache_write_input_tokens":%d,"output_tokens":%d,"reasoning_output_tokens":%d}`, c.Input, c.CacheRead, c.CacheWrite, c.Output, c.Reasoning)
	}
	return s.line(typeUsage, fmt.Sprintf(`{"thread_id":%q,"response_id":%q,"model":"gpt-fake","usage":%s,"thread_token_usage":%s}`, thread, id, count(used), count(soFar)))
}

// subagentOf is more of the session_meta of a subagent of root that parent
// started.
func subagentOf(root, parent string) string {
	return fmt.Sprintf(`,"session_id":%q,"parent_thread_id":%q,"thread_source":"subagent","source":{"subagent":{"thread_spawn":{"parent_thread_id":%q,"depth":1}}},"agent_nickname":"Fake"`, root, parent, parent)
}

func forkOf(thread string, s *script) string {
	return fmt.Sprintf(`,"history_base":{"thread_id":%q,"end_ordinal_exclusive":%d,"end_byte_offset":%d}`, thread, s.ordinal, s.Len())
}

func total(s model.Spent) int64 { return s.Input + s.Output + s.Reasoning + s.CacheRead + s.CacheWrite }

// spent is what thread's run says it has spent.
func (w *world) spent(thread string) model.Spent {
	w.t.Helper()
	for _, r := range w.observe().Runs {
		if r.Conversation.SessionID == thread {
			return *r.Conversation.Spent
		}
	}
	w.t.Fatalf("no run of %s", shortThread(thread))
	return model.Spent{}
}

// A session has spent what each response of its own, its subagents' and its
// reviewer's used, and nothing of the thread it was forked from.
func TestSpent(t *testing.T) {
	w := newWorld(t)
	for id, name := range recorded {
		w.rollout(id, fixture(t, "rollouts-0.180.0/"+name+".jsonl"))
	}
	d := w.daemon(10)
	for _, id := range []string{turnsThread, rootThread, forkThread} {
		w.opens(d, id)
	}
	for thread, want := range map[string]int64{turnsThread: 169511 + 7539, rootThread: 166414 + 22827, forkThread: 0} {
		if got := total(w.spent(thread)); got != want {
			t.Errorf("%s spent %d, want %d", thread, got, want)
		}
	}
	if got := w.spent(turnsThread); got.Reasoning != 106 {
		t.Errorf("reasoning = %d, want the reviewer's 106", got.Reasoning)
	}
}

func TestSpentOfAForkAndARevert(t *testing.T) {
	w := newWorld(t)
	d := w.daemon(10)
	parent := begin(threadN(1), "").turn().response(threadN(1), "r1", tokens{Input: 1000, CacheRead: 600, CacheWrite: 100, Output: 50, Reasoning: 20}, tokens{Input: 1000, CacheRead: 600, CacheWrite: 100, Output: 50, Reasoning: 20})
	w.rollout(threadN(1), parent.String())
	fork := begin(threadN(2), forkOf(threadN(1), parent)).turn()
	fork.response(threadN(1), "r1", tokens{Input: 9}, tokens{Input: 9}) // not its own
	fork.response(threadN(2), "r2", tokens{Input: 10, Output: 5}, tokens{Input: 1010, CacheRead: 600, CacheWrite: 100, Output: 55, Reasoning: 20})
	fork.response(threadN(2), "r3", tokens{Input: 30, Output: 7}, tokens{Input: 1040, CacheRead: 600, CacheWrite: 100, Output: 62, Reasoning: 20})
	w.rollout(threadN(2), fork.String())
	w.opens(d, threadN(1))
	w.opens(d, threadN(2))
	if got, want := w.spent(threadN(1)), (model.Spent{Input: 300, Output: 30, Reasoning: 20, CacheRead: 600, CacheWrite: 100}); got != want {
		t.Errorf("the parent spent %+v, want %+v", got, want)
	}
	if got, want := w.spent(threadN(2)), (model.Spent{Input: 40, Output: 12}); got != want {
		t.Errorf("the fork spent %+v, want %+v", got, want)
	}

	// Reverted to before its second response, whose tokens it did spend.
	w.pass(walkEvery)
	reverted := begin(threadN(2), forkOf(threadN(2), begin(threadN(2), "").turn())).turn()
	reverted.response(threadN(2), "r4", tokens{Input: 5}, tokens{Input: 1015, CacheRead: 600, CacheWrite: 100, Output: 55, Reasoning: 20})
	w.write(strings.Replace(w.path(threadN(2)), ".jsonl", "_"+threadN(3)+".jsonl", 1), reverted.String())
	if got, want := w.spent(threadN(2)), (model.Spent{Input: 45, Output: 12}); got != want {
		t.Errorf("reverted, it spent %+v, want %+v", got, want)
	}
}

// What a session spent is read again as its files change, and is as it was
// while one can't be read.
func TestSpentGoesOn(t *testing.T) {
	w := newWorld(t)
	d := w.daemon(10)
	w.opens(d, threadN(1))
	w.rollout(threadN(1), begin(threadN(1), "").turn().response(threadN(1), "r1", tokens{Input: 100}, tokens{Input: 100}).String())
	if got := total(w.spent(threadN(1))); got != 100 {
		t.Errorf("spent %d", got)
	}
	w.pass(walkEvery)
	child := begin(threadN(2), subagentOf(threadN(1), threadN(1))).turn().response(threadN(2), "r2", tokens{Input: 10}, tokens{Input: 10})
	w.rollout(threadN(2), child.String())
	if got := total(w.spent(threadN(1))); got != 110 {
		t.Errorf("with a subagent, spent %d", got)
	}
	w.rollout(threadN(2), child.response(threadN(2), "r3", tokens{Input: 5}, tokens{Input: 15}).String())
	if got := total(w.spent(threadN(1))); got != 115 {
		t.Errorf("as it went on, spent %d", got)
	}
	if err := os.Chmod(w.path(threadN(2)), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(w.path(threadN(2)), at(1), at(1)); err != nil {
		t.Fatal(err)
	}
	if got := total(w.spent(threadN(1))); got != 115 {
		t.Errorf("unreadable, spent %d", got)
	}
	if log := w.log.String(); strings.Contains(log, w.dir) || strings.Contains(log, threadN(2)) {
		t.Errorf("the log names a file or a thread: %s", log)
	}
}

// A family is the subagents, at any depth, and reviewers of one conversation:
// neither another's nor a fork's.
func TestFamily(t *testing.T) {
	h := newHome(t)
	old := "a1b00000-0000-4000-9000-000000000001" // a random id, from an older Codex
	h.rollout(old, begin(old, "").String())
	h.rollout(threadN(1), begin(threadN(1), "").String())
	h.packed(threadN(2), begin(threadN(2), subagentOf(threadN(1), threadN(1))).String())
	h.rollout(threadN(3), begin(threadN(3), subagentOf(threadN(1), threadN(2))).String())
	h.rollout(threadN(4), begin(threadN(4), fmt.Sprintf(`,"session_id":%q,"thread_source":"guardian_review"`, threadN(1))).String())
	h.rollout(threadN(5), begin(threadN(5), forkOf(threadN(1), begin(threadN(1), ""))).String())
	h.rollout(threadN(6), begin(threadN(6), subagentOf(threadN(5), threadN(5))).String())
	h.rollout(threadN(7), begin(threadN(7), subagentOf(old, old)).String())
	h.write(h.path(threadN(8))+packedExt, "not zstd")
	h.rollout(threadN(9), "")
	all, err := h.read.rollouts()
	if err != nil {
		t.Fatal(err)
	}
	for root, want := range map[string][]string{
		threadN(1): {"t2 of t1", "t3 of t2", "t4 of t"}, threadN(5): {"t6 of t5"}, old: {"t7 of t1"}, threadN(6): nil,
	} {
		family, gone, err := h.read.family(t.Context(), all, root)
		if err != nil || gone {
			t.Fatal(gone, err)
		}
		var got []string
		for _, k := range family {
			parent := "t"
			if k.parent != "" {
				parent = shortThread(k.parent)
			}
			got = append(got, shortThread(k.thread)+" of "+parent)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", root, got, want)
		}
	}
	if o, err := h.read.origin(all.byID[threadN(3)]); err != nil || !o.kind.subagent || o.nickname != "Fake" || !o.began.Equal(at(0)) {
		t.Errorf("origin = %+v, %v", o, err)
	}

	// One that can't be read may be anybody's: the rest are told, and that.
	h.read.origins = map[string]origin{}
	if err := os.Chmod(h.path(threadN(3)), 0); err != nil {
		t.Fatal(err)
	}
	family, gone, err := h.read.family(t.Context(), all, threadN(1))
	if len(family) != 2 || gone || err == nil || strings.Contains(err.Error(), h.dir) || !strings.HasPrefix(err.Error(), "1 of Codex's transcripts can't be read") {
		t.Errorf("%d, %v, %v", len(family), gone, err)
	}
	h.remove(h.path(threadN(3)))
	if family, gone, err = h.read.family(t.Context(), all, threadN(1)); len(family) != 2 || !gone || err != nil {
		t.Errorf("one gone: %d, %v, %v", len(family), gone, err)
	}
}

// What a thread had before a rollout's first response is read once, unless its
// beginning can't be, and nothing is once the time for it is over.
func TestUsedSince(t *testing.T) {
	h := newHome(t)
	s := begin(threadN(1), "").response(threadN(1), "r1", tokens{Input: 5}, tokens{Input: 105})
	h.packed(threadN(1), s.String())
	all, err := h.read.rollouts()
	if err != nil {
		t.Fatal(err)
	}
	f := all.byID[threadN(1)]
	over, cancel := context.WithCancel(t.Context())
	cancel()
	last := usedIn{Input: 1}
	if got := f.usedSince(over, last); got.Input != 1 || got.file != nil {
		t.Errorf("with no time left, read %+v", got)
	}
	if _, err := openPartWithin(over, f); !errors.Is(err, context.Canceled) {
		t.Errorf("unpacked with no time left: %v", err)
	}
	read := f.usedSince(t.Context(), last)
	if read.Input != 5 || read.before == nil || read.before.Input != 100 {
		t.Fatalf("read %+v, before %+v", read.tokens, read.before)
	}
	read.before.Input = 90 // as no read of the file would have it
	h.packed(threadN(1), s.response(threadN(1), "r2", tokens{Input: 5}, tokens{Input: 110}).String())
	if got := f.usedSince(t.Context(), read); got.Input != 20 {
		t.Errorf("read its beginning again: %+v", got.tokens)
	}
}

// A last response too far back to read is as it was.
func TestSpentOfALongTurn(t *testing.T) {
	h := newHome(t)
	s := begin(threadN(1), "").response(threadN(1), "r1", tokens{Input: 100}, tokens{Input: 100})
	h.rollout(threadN(1), s.String())
	all, err := h.read.rollouts()
	if err != nil {
		t.Fatal(err)
	}
	f := all.byID[threadN(1)]
	read := f.usedSince(t.Context(), usedIn{})
	for s.Len() < scanBytes+maxLine {
		s.line("compacted", fmt.Sprintf(`{"message":%q}`, strings.Repeat("x", maxLine/2)))
	}
	h.rollout(threadN(1), s.String())
	if later := f.usedSince(t.Context(), read); read.Input != 100 || later.Input != 100 || later.file.Size() == read.file.Size() {
		t.Errorf("read %+v, then %+v", read.tokens, later.tokens)
	}
}
