package client

import (
	"net/http"
	"time"
)

// SetResponseHeaderTimeout shortens c's response-header timeout for tests.
func SetResponseHeaderTimeout(c *Client, d time.Duration) {
	c.http.Transport.(*http.Transport).ResponseHeaderTimeout = d
}
