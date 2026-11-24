package client

import (
	"context"
	"net/http"

	"github.com/samsar/attn/internal/model"
)

// AskedStar records that this client asked for a star, as it shows the ask
// or opens the repository, and returns the ask as first made. Asking again
// changes nothing.
func (c *Client) AskedStar(ctx context.Context) (model.Ask, error) {
	var a model.Ask
	err := c.call(ctx, c.http, requestTimeout, http.MethodPost, "/v1/asks/star", nil, nil, &a)
	return a, err
}
