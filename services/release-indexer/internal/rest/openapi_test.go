package rest

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/wyvernzora/kura/services/release-indexer/internal/cursor"
	"github.com/wyvernzora/kura/services/release-indexer/internal/rest/openapi"
	"github.com/wyvernzora/kura/services/release-indexer/internal/store"
)

const contractInfohash = "0123456789abcdef0123456789abcdef01234567"

// contractStore answers with every nullable field both set and null. err, when
// set, fails every call.
type contractStore struct {
	fakeStore
	err error
}

func (s *contractStore) ListReleases(_ context.Context, q store.ReleaseQuery) (store.ReleasePage, error) {
	if s.err != nil {
		return store.ReleasePage{}, s.err
	}
	if q.Ref != "" {
		if err := cursor.ValidateRef(q.Ref); err != nil {
			return store.ReleasePage{}, err
		}
	}
	binding := cursor.Binding{Ref: q.Ref, Path: cursor.PathCatalog, Statuses: q.Statuses, MaxConfidence: q.MaxConfidence}
	published := time.Date(2026, time.June, 24, 12, 0, 0, 0, time.UTC)
	if q.Cursor != "" {
		if _, err := cursor.Decode(q.Cursor, binding); err != nil {
			return store.ReleasePage{}, cursor.ErrInvalidCursor
		}
		return store.ReleasePage{Releases: []store.ReleaseItem{{
			Infohash: contractInfohash, Title: "unscored", PublishedAt: published, Sources: []string{}, MatchStatus: "exhausted",
		}}}, nil
	}
	next, err := cursor.Encode(cursor.Cursor{Binding: binding, Key: published, Infohash: contractInfohash})
	size, confidence := int64(1), 0.5
	return store.ReleasePage{NextCursor: next, Releases: []store.ReleaseItem{{
		Infohash: contractInfohash, Ref: "tvdb:1", Title: "scored", SizeBytes: &size, PublishedAt: published,
		Confidence: &confidence, Sources: []string{"dmhy"}, MatchStatus: "matched",
	}}}, err
}

func (s *contractStore) Claim(ctx context.Context, p store.ClaimParams) (store.ClaimResult, error) {
	if s.err != nil {
		return store.ClaimResult{}, s.err
	}
	result, err := s.fakeStore.Claim(ctx, p)
	link, ref, reason, noReason := "https://example.com/1", "tvdb:1", "other language", ""
	at := time.Date(2026, time.June, 24, 12, 0, 0, 0, time.UTC)
	result.Items[0].RawItems = []store.RawItemDetail{
		{ID: 1, Source: "dmhy", SourceID: "1", Title: "linked", URL: &link, PublishedAt: at},
		{ID: 2, Source: "nyaa", SourceID: "2", Title: "unlinked", PublishedAt: at},
	}
	result.Items[0].Precedents = []store.Precedent{
		{Infohash: contractInfohash, Title: "matched", MatchStatus: "matched", Ref: &ref, Similarity: 0.5, PublishedAt: at},
		{Infohash: contractInfohash, Title: "matched without a reason", MatchStatus: "matched", Ref: &ref, Reason: &noReason, Similarity: 0.5, PublishedAt: at},
		{Infohash: contractInfohash, Title: "suppressed", MatchStatus: "suppressed", Reason: &reason, Similarity: 1, PublishedAt: at},
	}
	return result, err
}

func (s *contractStore) Submit(ctx context.Context, p store.SubmitParams) error {
	if s.err != nil {
		return s.err
	}
	if p.Status == "matched" {
		if err := cursor.ValidateRef(p.Ref); err != nil {
			return err
		}
	}
	return s.fakeStore.Submit(ctx, p)
}

// closeObjects forbids undocumented properties in every object schema that
// does not declare itself a free-form map.
func closeObjects(node any) {
	switch node := node.(type) {
	case map[string]any:
		if node["type"] == "object" && node["additionalProperties"] == nil {
			node["additionalProperties"] = false
		}
		for _, child := range node {
			closeObjects(child)
		}
	case []any:
		for _, child := range node {
			closeObjects(child)
		}
	}
}

// contract checks exchanges against the OpenAPI document, with every object
// schema closed so that an undocumented response field fails.
type contract struct {
	operations map[string]documentedOperation
	seen       map[string]bool
}

type documentedOperation struct {
	*openapi3.Operation
	method, path string
}

// loadContract bundles the contract from its sources, so that it does not
// depend on generated files.
func loadContract(t *testing.T) *contract {
	t.Helper()
	raw, err := openapi.Bundle("openapi/openapi.yaml", false)
	if err != nil {
		t.Fatal(err)
	}
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	closeObjects(generic)
	if raw, err = json.Marshal(generic); err != nil {
		t.Fatal(err)
	}
	doc, err := openapi3.NewLoader().LoadFromData(raw)
	if err != nil {
		t.Fatal(err)
	}
	c := &contract{operations: map[string]documentedOperation{}, seen: map[string]bool{}}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			c.operations[op.OperationID] = documentedOperation{method: method, path: path, Operation: op}
		}
	}
	return c
}

func serve(h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, strings.NewReader(body)))
	return rec
}

// call sends one request for the named operation and checks it and its
// response against the contract. It returns the decoded response body.
func (c *contract) call(t *testing.T, h http.Handler, id string, want int, query, body string) map[string]any {
	t.Helper()
	op, ok := c.operations[id]
	if !ok {
		t.Fatalf("operation %s is not documented", id)
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	for name := range values {
		if op.Parameters.GetByInAndName(openapi3.ParameterInQuery, name) == nil {
			t.Fatalf("%s does not document query parameter %q", id, name)
		}
	}
	if body != "" && want < http.StatusBadRequest {
		var value any
		if err := json.Unmarshal([]byte(body), &value); err != nil {
			t.Fatal(err)
		}
		schema := op.RequestBody.Value.Content.Get("application/json").Schema.Value
		if err := schema.VisitJSON(value, openapi3.VisitAsRequest()); err != nil {
			t.Fatalf("%s accepted a request the contract rejects: %v", id, err)
		}
	}

	rec := serve(h, op.method, op.path+"?"+query, body)
	if rec.Code != want {
		t.Fatalf("%s %s = %d, want %d, body=%s", id, query, rec.Code, want, rec.Body.String())
	}
	documented := op.Responses.Status(rec.Code)
	if documented == nil {
		t.Fatalf("%s does not document status %d", id, rec.Code)
	}
	c.seen[fmt.Sprintf("%s %d", id, rec.Code)] = true
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("%s %d: Content-Type = %q", id, rec.Code, got)
	}
	var value map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &value); err != nil {
		t.Fatalf("%s %d: %v", id, rec.Code, err)
	}
	schema := documented.Value.Content.Get("application/json").Schema.Value
	if err := schema.VisitJSON(value, openapi3.VisitAsResponse(), openapi3.EnableFormatValidation(), openapi3.MultiErrors()); err != nil {
		t.Errorf("%s %d violates the contract: %v\nbody: %s", id, rec.Code, err, rec.Body.String())
	}
	return value
}

func TestOpenAPI_HandlersMatchContract(t *testing.T) {
	c := loadContract(t)
	h := New(&contractStore{})
	wantKind := func(body map[string]any, kind string) {
		t.Helper()
		if body["kind"] != kind {
			t.Errorf("error = %v, want kind %s", body, kind)
		}
	}

	const query = "ref=tvdb:1&status=matched,exhausted&maxConfidence=0.9&limit=1"
	page := c.call(t, h, "list_releases", 200, query, "")
	cursorParam := "&cursor=" + url.QueryEscape(fmt.Sprint(page["nextCursor"]))
	if last := c.call(t, h, "list_releases", 200, query+cursorParam, ""); last["nextCursor"] != nil {
		t.Errorf("last page = %v, want no nextCursor", last)
	}
	c.call(t, h, "list_releases", 200, "since=2026-06-24T12:00:00Z", "")
	c.call(t, h, "list_releases", 200, "status=", "")
	wantKind(c.call(t, h, "list_releases", 400, "ref=tvdb:2"+cursorParam, ""), "invalid_cursor")
	wantKind(c.call(t, h, "list_releases", 400, "ref=bogus", ""), "invalid_ref")
	wantKind(c.call(t, h, "list_releases", 400, "limit=-1", ""), "invalid_request")

	claimed := c.call(t, h, "claim_releases", 200, "", `{}`)
	c.call(t, h, "claim_releases", 200, "", `{"limit":5,"leaseSeconds":60}`)
	wantKind(c.call(t, h, "claim_releases", 400, "", `{"unknown":1}`), "invalid_request")

	claim := claimed["items"].([]any)[0].(map[string]any)
	submit := func(rest string) string {
		return fmt.Sprintf(`{"infohash":%q,"claimToken":%v,%s}`, claim["infohash"], claim["claimToken"], rest)
	}
	matched := submit(`"status":"matched","ref":"tvdb:1","confidence":0.9,"reason":"title"`)
	c.call(t, h, "submit_release_match", 200, "", matched)
	c.call(t, h, "submit_release_match", 200, "", submit(`"status":"unmatched"`))
	wantKind(c.call(t, h, "submit_release_match", 400, "", submit(`"status":"matched"`)), "invalid_ref")
	wantKind(c.call(t, h, "submit_release_match", 400, "", submit(`"status":"dead"`)), "invalid_request")
	wantKind(c.call(t, h, "submit_release_match", 400, "", submit(`"unknown":1`)), "invalid_request")

	oversized := strings.Repeat(" ", maxRequestBytes+1)
	c.call(t, h, "claim_releases", 413, "", oversized)
	c.call(t, h, "submit_release_match", 413, "", oversized)

	for _, tc := range []struct {
		err  error
		code int
		kind string
	}{
		{store.ErrNoSuchRelease, 404, "not_found"},
		{store.ErrStaleLease, 409, "stale_lease"},
		{store.ErrNoActiveLease, 409, "no_active_lease"},
		{errors.New("connection refused"), 500, "internal"},
	} {
		wantKind(c.call(t, New(&contractStore{err: tc.err}), "submit_release_match", tc.code, "", matched), tc.kind)
	}
	broken := New(&contractStore{err: errors.New("connection refused")})
	wantKind(c.call(t, broken, "list_releases", 500, "", ""), "internal")
	wantKind(c.call(t, broken, "claim_releases", 500, "", `{}`), "internal")

	var unseen []string
	for id, op := range c.operations {
		for status := range op.Responses.Map() {
			if key := id + " " + status; !c.seen[key] {
				unseen = append(unseen, key)
			}
		}
	}
	if len(unseen) != 0 {
		slices.Sort(unseen)
		t.Errorf("documented but not observed: %v", unseen)
	}
}

func TestOpenAPI_ServesDocument(t *testing.T) {
	h := New(&contractStore{})
	if _, err := fs.Stat(h.openAPI, "openapi/generated/.gitignore"); err != nil {
		t.Errorf("the embedded directory is not where the document is read: %v", err)
	}
	h.openAPI = fstest.MapFS{"openapi/generated/openapi.json": {Data: []byte(`{"openapi":"3.0.3"}`)}}
	rec := serve(h, http.MethodGet, "/api/releases/v1/openapi.json", "")
	if rec.Code != http.StatusOK || rec.Body.String() != `{"openapi":"3.0.3"}` {
		t.Errorf("GET openapi.json = %d %s, want the document", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("GET openapi.json: Content-Type = %q", got)
	}
}

// The embed is emptied, so that the result does not depend on whether the
// document was generated.
func TestOpenAPI_MissingDocument(t *testing.T) {
	embedded := generatedOpenAPI
	t.Cleanup(func() { generatedOpenAPI = embedded })
	generatedOpenAPI = embed.FS{}
	var logs bytes.Buffer
	h := NewWithMetricsAndLogger(&contractStore{}, nil, slog.New(slog.NewTextHandler(&logs, nil)))
	if got := logs.String(); strings.Count(got, "level=WARN") != 1 || !strings.Contains(got, "make gen-openapi") {
		t.Errorf("startup log = %q, want one warning naming the command", got)
	}
	rec := serve(h, http.MethodGet, "/api/releases/v1/openapi.json", "")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"kind":"server_not_ready"`) {
		t.Errorf("GET openapi.json = %d %s, want 503 server_not_ready", rec.Code, rec.Body.String())
	}
}
