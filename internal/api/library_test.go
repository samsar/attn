package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/library"
	"github.com/samsar/attn/internal/model"
)

const rulePath = "/v1/library/rule/scope"

func writing(match string) http.Header {
	h := http.Header{"Content-Type": {"application/json"}}
	if match != "" {
		h.Set("If-Match", match)
	}
	return h
}

func itemOf(t *testing.T, rec *httptest.ResponseRecorder) model.LibraryText {
	t.Helper()
	var it model.LibraryText
	if err := json.Unmarshal(rec.Body.Bytes(), &it); err != nil {
		t.Fatalf("%d %s: %v", rec.Code, rec.Body, err)
	}
	return it
}

// An item is added, read, written over the version read and no other, found by
// a word, and removed, its file kept.
func TestLibrary(t *testing.T) {
	f := newFixture(t, nil)
	list := func(query string) model.Library {
		t.Helper()
		rec := f.do(t, http.MethodGet, "/v1/library"+query, nil)
		var l model.Library
		if err := json.Unmarshal(rec.Body.Bytes(), &l); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("GET /v1/library%s: %d %s", query, rec.Code, rec.Body)
		}
		return l
	}
	if l := list(""); l.Items == nil || len(l.Items) != 0 || l.Dir == "" {
		t.Errorf("empty: %+v", l)
	}

	rec := f.send(t, http.MethodPut, rulePath, writing(""), `{"text":"# Scope\n\nOne thing."}`)
	made := itemOf(t, rec)
	if rec.Code != http.StatusCreated || made.Title != "Scope" || rec.Header().Get("ETag") != `"`+made.Version+`"` {
		t.Fatalf("a new one: %d %s", rec.Code, rec.Body)
	}
	if rec := f.send(t, http.MethodPut, rulePath, writing(""), `{"text":"other"}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "library-exists") {
		t.Errorf("a new one over it: %d %s", rec.Code, rec.Body)
	}
	read := f.do(t, http.MethodGet, rulePath, nil)
	if it := itemOf(t, read); it.Text != "# Scope\n\nOne thing." || it.Version != made.Version || read.Header().Get("ETag") != rec.Header().Get("ETag") {
		t.Errorf("read: %+v", it)
	}

	etag := read.Header().Get("ETag")
	if rec := f.send(t, http.MethodPut, rulePath, writing(etag), `{"text":"# Scope\n\nTwo."}`); rec.Code != http.StatusOK {
		t.Errorf("over the version read: %d %s", rec.Code, rec.Body)
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		if rec := f.send(t, method, rulePath, writing(etag), `{"text":"three"}`); rec.Code != http.StatusPreconditionFailed || !strings.Contains(rec.Body.String(), "the rule scope changed since it was read") {
			t.Errorf("%s at an older version: %d %s", method, rec.Code, rec.Body)
		}
	}

	if l := list("?search=TWO"); len(l.Items) != 1 || l.Search != "TWO" {
		t.Errorf("found: %+v", l)
	}
	if l := list("?search=nonesuch"); len(l.Items) != 0 {
		t.Errorf("found: %+v", l)
	}

	rec = f.do(t, http.MethodDelete, rulePath, nil)
	var gone model.LibraryRemoved
	if err := json.Unmarshal(rec.Body.Bytes(), &gone); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("removed: %d %s", rec.Code, rec.Body)
	}
	if b, err := os.ReadFile(gone.Path); err != nil || string(b) != "# Scope\n\nTwo." {
		t.Errorf("its file: %q, %v", b, err)
	}
	if rec := f.do(t, http.MethodGet, rulePath, nil); rec.Code != http.StatusNotFound {
		t.Errorf("read after: %d %s", rec.Code, rec.Body)
	}
	if log := f.log.String(); strings.Contains(log, "scope") {
		t.Errorf("the log names an item: %s", log)
	}
}

func TestLibraryRefuses(t *testing.T) {
	f := newFixture(t, nil)
	long, err := json.Marshal(model.LibraryWrite{Text: strings.Repeat("a", library.MaxBytes+1)})
	if err != nil {
		t.Fatal(err)
	}
	escaped, err := json.Marshal(model.LibraryWrite{Text: strings.Repeat("\x01", library.MaxBytes)})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, method, path, match, body string
		code                            int
	}{
		{"no such kind", http.MethodGet, "/v1/library/skill/scope", "", "", http.StatusBadRequest},
		{"a way out", http.MethodGet, "/v1/library/rule/..%2F..%2Fconfig", "", "", http.StatusBadRequest},
		{"a way out, written", http.MethodPut, "/v1/library/rule/..%2Fscope", "", `{"text":"x"}`, http.StatusBadRequest},
		{"a way out, removed", http.MethodDelete, "/v1/library/..%2Frule/scope", "", "", http.StatusBadRequest},
		{"none", http.MethodDelete, rulePath, "", "", http.StatusNotFound},
		{"no body", http.MethodPut, rulePath, "", "", http.StatusBadRequest},
		{"another field", http.MethodPut, rulePath, "", `{"text":"x","kind":"note"}`, http.StatusBadRequest},
		{"a version unquoted", http.MethodPut, rulePath, "abc", `{"text":"x"}`, http.StatusBadRequest},
		{"any version", http.MethodDelete, rulePath, "*", "", http.StatusBadRequest},
		{"a version of none", http.MethodPut, rulePath, `"abc"`, `{"text":"x"}`, http.StatusPreconditionFailed},
		{"too long", http.MethodPut, rulePath, "", string(long), http.StatusConflict},
		{"a body past any item's", http.MethodPut, rulePath, "", `{"text":"` + strings.Repeat("a", maxLibraryBody) + `"}`, http.StatusBadRequest},
		{"as long as an item can be, escaped", http.MethodPut, "/v1/library/note/odd", "", string(escaped), http.StatusCreated},
	} {
		if rec := f.send(t, c.method, c.path, writing(c.match), c.body); rec.Code != c.code {
			t.Errorf("%s: %d, want %d: %.300s", c.name, rec.Code, c.code, rec.Body)
		}
	}
}

// libraryExchanges are requests of the library, for the contract test: each
// answer the spec documents, with every field.
func libraryExchanges(t *testing.T) []exchange {
	t.Helper()
	f := newFixture(t, nil)
	var out []exchange
	keep := func(method, path, match string, code int, body string) {
		t.Helper()
		rec := f.send(t, method, path, writing(match), body)
		if rec.Code != code {
			t.Errorf("%s %s: %d, want %d: %s", method, path, rec.Code, code, rec.Body)
		}
		if strings.Count(path, "/") > 2 {
			path = libraryRoute
		}
		out = append(out, exchange{method, path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()})
	}
	keep(http.MethodGet, "/v1/library", "", http.StatusOK, "")
	keep(http.MethodPut, rulePath, "", http.StatusCreated, `{"text":"# Scope\n\nOne thing."}`)
	keep(http.MethodPut, rulePath, "", http.StatusConflict, `{"text":"x"}`)
	keep(http.MethodPut, rulePath, `"0"`, http.StatusPreconditionFailed, `{"text":"x"}`)
	keep(http.MethodPut, rulePath, "0", http.StatusBadRequest, `{"text":"x"}`)
	it, err := f.srv.opts.Library.Read(model.LibraryRule, "scope")
	if err != nil {
		t.Fatal(err)
	}
	keep(http.MethodPut, rulePath, quoted(it.Version), http.StatusOK, `{"text":"# Scope\n\nTwo things."}`)
	dir := f.srv.opts.Library.Dir()
	if err := os.WriteFile(filepath.Join(dir, "rules", "long.md"), make([]byte, library.MaxBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("rules", filepath.Join(dir, "notes")); err != nil {
		t.Fatal(err)
	}
	keep(http.MethodGet, "/v1/library?search=rule", "", http.StatusOK, "")
	keep(http.MethodGet, rulePath, "", http.StatusOK, "")
	keep(http.MethodGet, "/v1/library/rule/long", "", http.StatusConflict, "")
	keep(http.MethodGet, "/v1/library/rule/none", "", http.StatusNotFound, "")
	keep(http.MethodGet, "/v1/library/rule/a.b", "", http.StatusBadRequest, "")
	keep(http.MethodDelete, "/v1/library/rule/a.b", "", http.StatusBadRequest, "")
	keep(http.MethodDelete, "/v1/library/rule/none", "", http.StatusNotFound, "")
	keep(http.MethodDelete, "/v1/library/note/x", "", http.StatusConflict, "")
	keep(http.MethodDelete, rulePath, `"0"`, http.StatusPreconditionFailed, "")
	keep(http.MethodDelete, rulePath, "", http.StatusOK, "")
	return out
}
