package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PNU-IoT-Term/Backend/internal/api"
	"github.com/PNU-IoT-Term/Backend/internal/auth"
	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

// fakeReader satisfies api.Reader. Every method of the interface must exist,
// even the ones a given test does not exercise.
type fakeReader struct {
	doc    domain.Document
	metas  []domain.Metadata
	tags   []domain.Tag
	err    error
	called bool
	gotID  int64
	gotSel domain.TagSelector
}

func (f *fakeReader) Get(_ context.Context, id int64) (domain.Document, error) {
	f.called = true
	f.gotID = id
	return f.doc, f.err
}

func (f *fakeReader) List(_ context.Context, sel domain.TagSelector) ([]domain.Metadata, error) {
	f.called = true
	f.gotSel = sel
	return f.metas, f.err
}

func (f *fakeReader) ListTags(context.Context) ([]domain.Tag, error) {
	f.called = true
	return f.tags, f.err
}

func TestGetDocument(t *testing.T) {
	stored := domain.Document{
		Metadata: domain.Metadata{ID: 42, Title: "DB timeout", Tags: []domain.Tag{"db"}},
		Content:  "# root cause",
	}
	secret := "dial tcp 10.0.0.1: connection refused"

	tests := []struct {
		name     string
		id       string
		storeErr error
		wantCode int
	}{
		{name: "found returns 200 with document", id: "42", wantCode: http.StatusOK},
		{name: "non-numeric id returns 400", id: "abc", wantCode: http.StatusBadRequest},
		{name: "zero id returns 400", id: "0", wantCode: http.StatusBadRequest},
		{name: "negative id returns 400", id: "-1", wantCode: http.StatusBadRequest},
		{name: "wrapped ErrNotFound returns 404", id: "42", storeErr: fmt.Errorf("get document 42: %w", domain.ErrNotFound), wantCode: http.StatusNotFound},
		{name: "unknown store error returns 500", id: "42", storeErr: errors.New(secret), wantCode: http.StatusInternalServerError},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
			rd := &fakeReader{doc: stored, err: tc.storeErr}

			req := httptest.NewRequest(http.MethodGet, "/api/v1/documents/"+tc.id, nil)
			// The handler is called directly (no ServeMux), so set the {id} wildcard by hand.
			req.SetPathValue("id", tc.id)
			rec := httptest.NewRecorder()

			api.GetDocument(rd, logger).ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Fatalf("Content-Type = %q, want %q", ct, "application/json")
			}

			switch tc.wantCode {
			case http.StatusOK:
				if rd.gotID != 42 {
					t.Fatalf("store got id %d, want 42", rd.gotID)
				}
				var got domain.Document
				if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
					t.Fatalf("decode body: %v", err)
				}
				if got.ID != stored.ID || got.Content != stored.Content {
					t.Fatalf("body = %+v, want %+v", got, stored)
				}
			case http.StatusInternalServerError:
				if strings.Contains(rec.Body.String(), secret) {
					t.Fatalf("500 body leaks internal error: %s", rec.Body)
				}
				if !strings.Contains(logBuf.String(), secret) {
					t.Fatalf("internal error not logged; log = %q", logBuf.String())
				}
				fallthrough
			default:
				var body struct {
					Error string `json:"error"`
				}
				if err := json.NewDecoder(rec.Body).Decode(&body); err != nil || body.Error == "" {
					t.Fatalf(`error body must be {"error":"..."}; got %q (decode err: %v)`, rec.Body, err)
				}
			}
		})
	}
}

func TestListDocuments(t *testing.T) {
	metas := []domain.Metadata{{ID: 1, Title: "DB timeout", Tags: []domain.Tag{"db", "timeout"}}}

	tests := []struct {
		name       string
		query      string
		metas      []domain.Metadata
		storeErr   error
		wantCode   int
		wantSel    []domain.Tag // tags the store must receive; nil means empty selector
		wantBody   string       // exact body (newline trimmed); "" skips the check
		wantCalled bool
	}{
		{name: "no filter lists all", query: "", metas: metas, wantCode: http.StatusOK, wantCalled: true},
		{name: "tags filter is normalized", query: "?tags=Timeout,DB", metas: metas, wantCode: http.StatusOK, wantSel: []domain.Tag{"db", "timeout"}, wantCalled: true},
		{name: "invalid tags filter returns 400 without store call", query: "?tags=db,,timeout", wantCode: http.StatusBadRequest},
		{name: "repeated tags params are merged", query: "?tags=Timeout&tags=db", metas: metas, wantCode: http.StatusOK, wantSel: []domain.Tag{"db", "timeout"}, wantCalled: true},
		{name: "repeated and comma-separated tags are merged", query: "?tags=db,api&tags=timeout", metas: metas, wantCode: http.StatusOK, wantSel: []domain.Tag{"api", "db", "timeout"}, wantCalled: true},
		{name: "empty repeated tags param returns 400 without store call", query: "?tags=db&tags=", wantCode: http.StatusBadRequest},
		{name: "nil result encodes as empty array", query: "", metas: nil, wantCode: http.StatusOK, wantBody: "[]", wantCalled: true},
		{name: "store error returns 500", query: "", storeErr: errors.New("boom"), wantCode: http.StatusInternalServerError, wantCalled: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rd := &fakeReader{metas: tc.metas, err: tc.storeErr}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/documents"+tc.query, nil)
			rec := httptest.NewRecorder()

			api.ListDocuments(rd, testLogger()).ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Fatalf("Content-Type = %q, want %q", ct, "application/json")
			}
			if rd.called != tc.wantCalled {
				t.Fatalf("store called = %v, want %v", rd.called, tc.wantCalled)
			}
			if tc.wantCalled && !slices.Equal(rd.gotSel.Tags(), tc.wantSel) {
				t.Fatalf("store got selector %v, want %v", rd.gotSel.Tags(), tc.wantSel)
			}
			if tc.wantBody != "" {
				if got := strings.TrimSpace(rec.Body.String()); got != tc.wantBody {
					t.Fatalf("body = %s, want %s", got, tc.wantBody)
				}
			}
			if tc.wantCode == http.StatusOK && tc.metas != nil {
				var got []domain.Metadata
				if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
					t.Fatalf("decode body: %v", err)
				}
				if len(got) != len(tc.metas) || got[0].ID != tc.metas[0].ID {
					t.Fatalf("body = %+v, want %+v", got, tc.metas)
				}
			}
		})
	}
}

func TestListTags(t *testing.T) {
	tests := []struct {
		name     string
		tags     []domain.Tag
		storeErr error
		wantCode int
		wantBody string
	}{
		{name: "returns tags", tags: []domain.Tag{"db", "k8s"}, wantCode: http.StatusOK, wantBody: `["db","k8s"]`},
		{name: "nil result encodes as empty array", tags: nil, wantCode: http.StatusOK, wantBody: "[]"},
		{name: "store error returns 500", storeErr: errors.New("boom"), wantCode: http.StatusInternalServerError},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rd := &fakeReader{tags: tc.tags, err: tc.storeErr}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/tags", nil)
			rec := httptest.NewRecorder()

			api.ListTags(rd, testLogger()).ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Fatalf("Content-Type = %q, want %q", ct, "application/json")
			}
			if tc.wantBody != "" {
				if got := strings.TrimSpace(rec.Body.String()); got != tc.wantBody {
					t.Fatalf("body = %s, want %s", got, tc.wantBody)
				}
			}
		})
	}
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

// fakeWriter satisfies api.Writer. Create assigns ID 99 like a real store would.
type fakeWriter struct {
	err    error
	called bool
	gotID  int64
	gotDoc domain.Document
}

func (f *fakeWriter) Create(_ context.Context, doc domain.Document) (domain.Document, error) {
	f.called = true
	f.gotDoc = doc
	doc.ID = 99
	return doc, f.err
}

func (f *fakeWriter) Update(_ context.Context, id int64, doc domain.Document) (domain.Document, error) {
	f.called = true
	f.gotID = id
	f.gotDoc = doc
	doc.ID = id
	return doc, f.err
}

func (f *fakeWriter) Delete(_ context.Context, id int64) error {
	f.called = true
	f.gotID = id
	return f.err
}

const validBody = `{"title":"  DB timeout ","content":"# root cause","tags":["DB","timeout"]}`

func TestCreateDocument(t *testing.T) {
	// The handler must cap request bodies at 1 MiB; this body is 2 MiB.
	hugeBody := `{"title":"t","content":"` + strings.Repeat("x", 2<<20) + `","tags":["db"]}`

	tests := []struct {
		name       string
		body       string
		storeErr   error
		wantCode   int
		wantCalled bool
	}{
		{name: "valid body returns 201", body: validBody, wantCode: http.StatusCreated, wantCalled: true},
		{name: "empty body returns 400", body: "", wantCode: http.StatusBadRequest},
		{name: "malformed JSON returns 400", body: `{"title":`, wantCode: http.StatusBadRequest},
		{name: "unknown field returns 400", body: `{"title":"t","content":"c","tag":["db"]}`, wantCode: http.StatusBadRequest},
		{name: "missing tags fails domain validation", body: `{"title":"t","content":"c"}`, wantCode: http.StatusBadRequest},
		{name: "body over 1 MiB returns 413", body: hugeBody, wantCode: http.StatusRequestEntityTooLarge},
		{name: "store error returns 500", body: validBody, storeErr: errors.New("disk full"), wantCode: http.StatusInternalServerError, wantCalled: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wr := &fakeWriter{err: tc.storeErr}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/documents", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()

			api.CreateDocument(wr, testLogger()).ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body: %.200s)", rec.Code, tc.wantCode, rec.Body)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Fatalf("Content-Type = %q, want %q", ct, "application/json")
			}
			if wr.called != tc.wantCalled {
				t.Fatalf("store called = %v, want %v", wr.called, tc.wantCalled)
			}
			if tc.wantCode != http.StatusCreated {
				return
			}
			// Store must receive the domain-validated document, not the raw input.
			if wr.gotDoc.Title != "DB timeout" || !slices.Equal(wr.gotDoc.Tags, []domain.Tag{"db", "timeout"}) {
				t.Fatalf("store got %+v, want trimmed title and normalized tags", wr.gotDoc)
			}
			var got domain.Document
			if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			if got.ID != 99 {
				t.Fatalf("response id = %d, want 99 (the id the store assigned)", got.ID)
			}
		})
	}
}

func TestUpdateDocument(t *testing.T) {
	tests := []struct {
		name       string
		id         string
		body       string
		storeErr   error
		wantCode   int
		wantCalled bool
	}{
		{name: "valid update returns 200", id: "7", body: validBody, wantCode: http.StatusOK, wantCalled: true},
		{name: "invalid id returns 400", id: "abc", body: validBody, wantCode: http.StatusBadRequest},
		{name: "invalid body returns 400", id: "7", body: `{"title":"t","content":"c","tags":[]}`, wantCode: http.StatusBadRequest},
		{name: "missing document returns 404", id: "7", body: validBody, storeErr: fmt.Errorf("update 7: %w", domain.ErrNotFound), wantCode: http.StatusNotFound, wantCalled: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wr := &fakeWriter{err: tc.storeErr}
			req := httptest.NewRequest(http.MethodPut, "/api/v1/documents/"+tc.id, strings.NewReader(tc.body))
			req.SetPathValue("id", tc.id)
			rec := httptest.NewRecorder()

			api.UpdateDocument(wr, testLogger()).ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body)
			}
			if wr.called != tc.wantCalled {
				t.Fatalf("store called = %v, want %v", wr.called, tc.wantCalled)
			}
			if tc.wantCode == http.StatusOK && wr.gotID != 7 {
				t.Fatalf("store got id %d, want 7", wr.gotID)
			}
		})
	}
}

func TestDeleteDocument(t *testing.T) {
	tests := []struct {
		name       string
		id         string
		storeErr   error
		wantCode   int
		wantCalled bool
	}{
		{name: "existing document returns 204", id: "7", wantCode: http.StatusNoContent, wantCalled: true},
		{name: "invalid id returns 400", id: "0", wantCode: http.StatusBadRequest},
		{name: "missing document returns 404", id: "7", storeErr: fmt.Errorf("delete 7: %w", domain.ErrNotFound), wantCode: http.StatusNotFound, wantCalled: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wr := &fakeWriter{err: tc.storeErr}
			req := httptest.NewRequest(http.MethodDelete, "/api/v1/documents/"+tc.id, nil)
			req.SetPathValue("id", tc.id)
			rec := httptest.NewRecorder()

			api.DeleteDocument(wr, testLogger()).ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body)
			}
			if wr.called != tc.wantCalled {
				t.Fatalf("store called = %v, want %v", wr.called, tc.wantCalled)
			}
			if tc.wantCode == http.StatusNoContent {
				if wr.gotID != 7 {
					t.Fatalf("store got id %d, want 7", wr.gotID)
				}
				if rec.Body.Len() != 0 {
					t.Fatalf("204 body must be empty, got %q", rec.Body)
				}
			}
		})
	}
}

// fakeStore satisfies api.Store by embedding the three fakes.
// Embedding promotes each fake's methods, so fakeStore has all seven.
type fakeStore struct {
	*fakeReader
	*fakeWriter
	*fakePinger
}

// TestRegister checks the route table: methods, paths, real {id} extraction and which routes need a login.
func TestRegister(t *testing.T) {
	jwtCodec, err := auth.NewHS256([]byte("0123456789abcdef0123456789abcdef"), time.Hour)
	if err != nil {
		t.Fatalf("NewHS256 failed: %v", err)
	}
	token, err := jwtCodec.Sign(1, domain.RoleMember)
	if err != nil {
		t.Fatalf("Sign failed: %v", err)
	}
	authH := api.NewAuthHandler(newFakeUserStore(), jwtCodec, nil, nil)

	tests := []struct {
		method   string
		path     string
		body     string
		wantCode int
	}{
		{http.MethodGet, "/readyz", "", http.StatusOK},
		{http.MethodGet, "/api/v1/documents", "", http.StatusOK},
		{http.MethodGet, "/api/v1/documents?tags=db", "", http.StatusOK},
		{http.MethodPost, "/api/v1/documents", validBody, http.StatusCreated},
		{http.MethodGet, "/api/v1/documents/42", "", http.StatusOK},
		{http.MethodPut, "/api/v1/documents/42", validBody, http.StatusOK},
		{http.MethodDelete, "/api/v1/documents/42", "", http.StatusNoContent},
		{http.MethodGet, "/api/v1/tags", "", http.StatusOK},
		{http.MethodPatch, "/api/v1/documents/42", "", http.StatusMethodNotAllowed},
		{http.MethodDelete, "/api/v1/documents", "", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/v1/unknown", "", http.StatusNotFound},
	}

	for _, tc := range tests {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			rd := &fakeReader{doc: domain.Document{Metadata: domain.Metadata{ID: 42}}}
			wr := &fakeWriter{}
			mux := http.NewServeMux()
			api.Register(mux, fakeStore{rd, wr, &fakePinger{}}, authH, testLogger())

			// Without a token every document operation is rejected before it reaches the store.
			if strings.HasPrefix(tc.path, "/api/v1/documents") && tc.wantCode < 400 {
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
				if rec.Code != http.StatusUnauthorized || rd.called || wr.called {
					t.Fatalf("without token: status = %d, store called = %v, want 401 and no call", rec.Code, rd.called || wr.called)
				}
			}

			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.AddCookie(&http.Cookie{Name: api.AuthCookieName, Value: token})
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body)
			}
			// Through a real ServeMux the {id} wildcard must reach the store.
			if strings.HasSuffix(tc.path, "/42") && tc.wantCode < 400 && rd.gotID != 42 && wr.gotID != 42 {
				t.Fatalf("store did not receive id 42 (reader %d, writer %d)", rd.gotID, wr.gotID)
			}
		})
	}
}
