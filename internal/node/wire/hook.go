package wire

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"

	"github.com/samsar/attn/internal/model"
)

// Hook hands e to the node serving socket, as attn hook does on a host,
// where a node and no daemon serves the home: POST /node/v0/hook over
// HTTP/1.1. Any answer but 202 is an error, as is none before ctx ends.
func Hook(ctx context.Context, socket string, e model.HookEvent) error {
	body, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode the hook event: %w", err)
	}
	return post(ctx, socket, "hook", bytes.NewReader(body), http.StatusAccepted)
}

// SignedIn tells the node serving socket that a sign-in there ended, so it
// asks its harnesses again whether they are signed in, as attn node
// sign-in does once Claude's login exits.
func SignedIn(ctx context.Context, socket string) error {
	return post(ctx, socket, "sign-in", http.NoBody, http.StatusNoContent)
}

// post posts body to call on the node serving socket, over HTTP/1.1 on a
// connection of its own; any answer but want is an error.
func post(ctx context.Context, socket, call string, body io.Reader, want int) error {
	client := &http.Client{Transport: &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://node"+prefix+call, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("reach the node: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		return errorOf(resp.StatusCode, resp.Body)
	}
	return nil
}
