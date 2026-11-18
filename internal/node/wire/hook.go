package wire

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	client := &http.Client{Transport: &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://node"+prefix+"hook", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("hand the hook to the node: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return errorOf(resp.StatusCode, resp.Body)
	}
	return nil
}
