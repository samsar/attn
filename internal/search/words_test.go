package search_test

import (
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/search/searchtest"
	"github.com/samsar/attn/internal/words"
)

// What the index finds is what words holds, which marks its lines and finds in a
// transcript what the index doesn't have.
func TestTheIndexAgreesWithWords(t *testing.T) {
	texts := []string{
		"Fix the token refresh", "retoken", "le café du coin", "cafe\u0301 noir", "see internal/search/line.go", "internal and search",
		"one\ntwo", "42 files, 1234", "漢字 and more", "naïve İstanbul STRASSE straße", "a_b-c.d", "½ of it", "K2 and x\u0301y", "O'Neil's",
	}
	queries := []string{
		"token", "TOK refresh", "café", "cafe", "noir cafe", "internal/search", "internal/search/li", "search internal", "one/two", "4", "12", "漢", "naive", "istanbul",
		"strasse", "straße", "a_b", "b-c", "½", "k2", "xy", "neil", "o'neil", "zebra", "the refresh zebra",
	}
	ix := searchtest.New(t)
	for i, text := range texts {
		ix.Say(searchtest.Session(i+1), "/w", time.Unix(1791858000, 0), text)
	}
	ix.Update()
	for _, query := range queries {
		found, err := ix.Find(t.Context(), query, 0)
		if err != nil {
			t.Fatal(err)
		}
		q := words.Parse(query)
		for i, text := range texts {
			indexed := slices.ContainsFunc(found.Conversations, func(c model.FoundConversation) bool { return c.SessionID == searchtest.Session(i+1) })
			if holds := q.All(q.Held(text)); holds != indexed {
				t.Errorf("%q in %q: the index says %v, words %v", query, text, indexed, holds)
			}
		}
	}
}
