package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/chief"
)

// A secret in an agent's transcript reaches your own session as it is, and
// the chief without it, in the text and in the structured answer alike; attn's docs
// reach the chief as they are.
func TestChiefReadsNoSecrets(t *testing.T) {
	secret := "ghp_" + "0123456789abcdefghijklmnopqrstuvwxyz"
	f := fixture()
	f.text = &fakeTranscript{session: "s1", size: 10, records: numbered(
		prompt("use "+secret+" to push"), reply("Pushed.\nAPI_KEY="+secret), toolCall("Bash", "git push https://me:"+secret+"@example.com/r"),
	)}
	cat, err := NewCatalog(t.Context(), f, chiefOf{f, &fakeMemory{}, &fakeProposals{}, &fakeTasks{}},
		Options{Version: "v0.4.0-test", Now: func() time.Time { return now }, Scrub: chief.ScrubRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cat.Close(); err != nil {
			t.Error(err)
		}
	}()
	answer := func(actor, tool, args string) string {
		b, err := cat.Call(t.Context(), actor, tool, json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const read = `{"id":"a-0000000000a1"}`
	if got := answer("", "agent_text", read); strings.Count(got, secret) != 6 {
		t.Errorf("your own session reads it changed: %s", got)
	}
	got := answer(Chief, "agent_text", read)
	if strings.Contains(got, secret) || strings.Count(got, "[removed]") < 6 || !strings.Contains(got, "to push") {
		t.Errorf("the chief reads %s", got)
	}
	var res struct {
		StructuredContent textOut `json:"structuredContent"`
	}
	if err := json.Unmarshal([]byte(got), &res); err != nil || len(res.StructuredContent.Records) != 3 {
		t.Errorf("its structured answer: %+v, %v", res, err)
	}
	// A budget that cuts the start off a record leaves nothing of a secret in it.
	key := "-----BEGIN RSA PRIVATE " + "KEY-----\n" + strings.Repeat("MIIEpAIBAAKCAQEA0123\n", 40) + "-----END RSA PRIVATE " + "KEY-----"
	for _, c := range []struct{ text, budget string }{{"mine is\n" + key, "300"}, {"use " + secret + " to push", "44"}} {
		f.text = &fakeTranscript{session: "s1", size: 10, records: numbered(prompt(c.text))}
		if got := answer(Chief, "agent_text", `{"id":"a-0000000000a1","budget":`+c.budget+`}`); strings.Contains(got, "MIIEp") || strings.Contains(got, secret[10:]) {
			t.Errorf("cut to %s, the chief reads %s", c.budget, got)
		}
	}
	for _, tool := range ownWords {
		if yours, its := answer("", tool, "{}"), answer(Chief, tool, "{}"); yours != its {
			t.Errorf("%s reads otherwise to the chief", tool)
		}
	}
}
