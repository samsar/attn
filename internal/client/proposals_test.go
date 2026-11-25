package client_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// The proposal calls send their route, query and body, and read their
// answers.
func TestProposalCalls(t *testing.T) {
	var got []string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		got = append(got, r.Method+" "+r.URL.RequestURI()+" "+string(b))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"proposals":[{"id":"p-1"}],"proposal":{"id":"p-1","state":"accepted"}}`))
	})
	c := client.InProcess(h)
	ctx := t.Context()
	list, err := c.Proposals(ctx, model.ProposalsQuery{State: model.ProposalsOpen, Agent: "a-1", Limit: 20})
	if err != nil || len(list.Proposals) != 1 {
		t.Fatalf("Proposals = %+v, %v", list, err)
	}
	if _, err := c.Propose(ctx, model.ProposeRequest{Agent: "a-1", Kind: model.ProposalStatus, Status: &model.StatusChange{Action: model.ActionDone}, Why: "merged"}); err != nil {
		t.Fatal(err)
	}
	// An empty list of decisions is sent as one: it clears them.
	if _, err := c.Propose(ctx, model.ProposeRequest{Agent: "a-1", Kind: model.ProposalField, Field: model.FieldDecisions, Items: []string{}, Why: "moot"}); err != nil {
		t.Fatal(err)
	}
	if a, err := c.AcceptProposal(ctx, "p-1", model.AcceptRequest{Process: model.ProcessKeep}); err != nil || a.Proposal.State != model.ProposalAccepted {
		t.Fatalf("AcceptProposal = %+v, %v", a, err)
	}
	if _, err := c.DeclineProposal(ctx, "p-1"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET /v1/proposals?agent=a-1&limit=20&state=open ",
		`POST /v1/proposals {"agent":"a-1","kind":"status","status":{"action":"done"},"why":"merged"}`,
		`POST /v1/proposals {"agent":"a-1","kind":"field","field":"decisions","items":[],"why":"moot"}`,
		`POST /v1/proposals/p-1/accept {"process":"keep"}`,
		"POST /v1/proposals/p-1/decline ",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("requests:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
