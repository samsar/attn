package client

import (
	"bytes"
	"io"
	"net/http"
)

// InProcess returns a client that hands each request to h in the caller's
// goroutine, its answer kept in memory: the daemon's own code reading its
// API through the same routes and checks as any client, without its
// socket. It sends no build, being the daemon's.
func InProcess(h http.Handler) *Client {
	hc := &http.Client{Transport: inProcess{h: h}}
	return &Client{http: hc, held: hc, userAgent: userAgent("attn")}
}

// inProcess is a RoundTripper that serves each request with h.
type inProcess struct{ h http.Handler }

func (t inProcess) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	// A handler reads a request as a server hands it over: a body, and the
	// URI the client asked for.
	in := req.Clone(req.Context())
	if in.Body == nil {
		in.Body = http.NoBody
	}
	in.RequestURI = req.URL.RequestURI()
	w := &answer{header: http.Header{}}
	t.h.ServeHTTP(w, in)
	// A handler gives up without a word once its request has ended; one that
	// answered all the same is heard, however late.
	if err := req.Context().Err(); err != nil && w.status == 0 {
		return nil, err
	}
	w.WriteHeader(http.StatusOK)
	return &http.Response{
		Status: http.StatusText(w.status), StatusCode: w.status, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: w.header, Body: io.NopCloser(bytes.NewReader(w.body.Bytes())), ContentLength: int64(w.body.Len()), Request: req,
	}, nil
}

// answer is a handler's answer, kept in memory.
type answer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *answer) Header() http.Header { return a.header }

// WriteHeader keeps the first status, as a server sends only one: 0 until
// the handler writes any of its answer.
func (a *answer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

func (a *answer) Write(b []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	return a.body.Write(b)
}
