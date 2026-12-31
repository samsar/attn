package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"github.com/samsar/attn/internal/model"
)

// Library is your rules, workflows and notes: those holding each word of search,
// all of them for "".
func (c *Client) Library(ctx context.Context, search string) (model.Library, error) {
	v := url.Values{}
	if search != "" {
		v.Set("search", search)
	}
	var l model.Library
	err := c.get(ctx, requestTimeout, withQuery("/v1/library", v), &l)
	return l, err
}

// LibraryItem is one item, with its text.
func (c *Client) LibraryItem(ctx context.Context, kind, name string) (model.LibraryText, error) {
	var it model.LibraryText
	err := c.get(ctx, requestTimeout, libraryPath(kind, name), &it)
	return it, err
}

// WriteLibraryItem keeps text as an item: over version, or, for "", as a new
// one. It is refused, writing nothing, once the item isn't version any more
// (model.ProblemLibraryChanged), or where a new one has the name of another
// (model.ProblemLibraryExists).
func (c *Client) WriteLibraryItem(ctx context.Context, kind, name, text, version string) (model.LibraryItem, error) {
	body, err := json.Marshal(model.LibraryWrite{Text: text})
	if err != nil {
		return model.LibraryItem{}, fmt.Errorf("encode the item: %w", err)
	}
	h := atVersion(version)
	h.Set("Content-Type", "application/json")
	var it model.LibraryItem
	err = c.call(ctx, c.http, requestTimeout, http.MethodPut, libraryPath(kind, name), body, h, &it)
	return it, err
}

// RemoveLibraryItem moves an item's file to the library's folder of removed ones,
// and says where: only while it is version, where one is given.
func (c *Client) RemoveLibraryItem(ctx context.Context, kind, name, version string) (model.LibraryRemoved, error) {
	var r model.LibraryRemoved
	err := c.call(ctx, c.http, requestTimeout, http.MethodDelete, libraryPath(kind, name), nil, atVersion(version), &r)
	return r, err
}

func libraryPath(kind, name string) string {
	return "/v1/library/" + url.PathEscape(kind) + "/" + url.PathEscape(name)
}

// atVersion is the header that names the version read; none for "".
func atVersion(version string) http.Header {
	h := http.Header{}
	if version != "" {
		h.Set("If-Match", `"`+version+`"`)
	}
	return h
}
