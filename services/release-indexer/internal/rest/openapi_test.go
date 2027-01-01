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
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/wyvernzora/kura/services/release-indexer/internal/cursor"
	"github.com/wyvernzora/kura/services/release-indexer/internal/rest/openapi"
	"github.com/wyvernzora/kura/services/release-indexer/internal/store"
	"github.com/wyvernzora/kura/services/release-indexer/pkg/api"
	"github.com/wyvernzora/kura/services/release-indexer/pkg/crawl"
)

const contractInfohash = "0123456789abcdef0123456789abcdef01234567"

// deadInfohash is a release with nothing else recorded, and brokenInfohash one
// whose row cannot be read.
const (
	deadInfohash   = "89abcdef0123456789abcdef0123456789abcdef"
	brokenInfohash = "ffffffffffffffffffffffffffffffffffffffff"
)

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
	if p.Limit == 5 {
		return store.ClaimResult{}, nil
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

func (s *contractStore) SetStatus(context.Context, store.SetStatusParams) error { return s.err }

func (s *contractStore) IngestN(context.Context, store.IngestParams) (store.IngestOutcome, error) {
	return store.IngestOutcome{New: true}, s.err
}

func (s *contractStore) QueueStats(context.Context) (store.QueueStats, error) {
	return store.QueueStats{Available: 1, Leased: 2, Unmatched: 3, Matched: 4, Suppressed: 5, Exhausted: 6}, s.err
}

func (s *contractStore) ResolveMagnets(_ context.Context, infohashes []string) (map[string]string, error) {
	if slices.Equal(infohashes, []string{contractInfohash}) {
		return map[string]string{contractInfohash: "magnet:?xt=urn:btih:" + contractInfohash}, s.err
	}
	return nil, s.err
}

func (s *contractStore) GetRelease(_ context.Context, infohash string) (store.ReleaseDetail, error) {
	at := time.Date(2026, time.June, 24, 12, 0, 0, 0, time.UTC)
	release := store.ReleaseDetail{Infohash: infohash, Title: "title", PublishedAt: at, MatchStatus: "dead", CreatedAt: at, UpdatedAt: at}
	switch {
	case s.err != nil:
		return store.ReleaseDetail{}, s.err
	case infohash == deadInfohash:
		return release, nil
	case infohash == brokenInfohash:
		return store.ReleaseDetail{}, errors.New("connection refused")
	case infohash != contractInfohash:
		return store.ReleaseDetail{}, store.ErrNoSuchRelease
	}
	magnet, size, ref, confidence, link, reason := "magnet:?", int64(5), "tvdb:1", 0.5, "https://example.com/1", "title"
	release.Magnet, release.SizeBytes, release.Ref, release.Confidence = &magnet, &size, &ref, &confidence
	release.Sources, release.MatchStatus, release.FirstMatchedAt, release.AttemptCount = []string{"dmhy"}, "matched", &at, 1
	release.RawItems = []store.RawItemDetail{
		{ID: 2, Source: "dmhy", SourceID: "1", Title: "linked", URL: &link, PublishedAt: at, IngestedAt: at},
		{ID: 3, Source: "nyaa", SourceID: "2", Title: "unlinked", PublishedAt: at, IngestedAt: at},
	}
	release.MatchEvents = []store.MatchEventDetail{
		{ID: 4, Status: "unmatched", CreatedAt: at},
		{ID: 5, Status: "matched", Ref: &ref, Confidence: &confidence, Reason: &reason, CreatedAt: at},
	}
	return release, nil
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

var pathParameter = regexp.MustCompile(`\\\{[^/]+\\\}`)

// call sends one request for the named operation and checks it and its
// response against the contract. It returns the decoded response body.
func (c *contract) call(t *testing.T, h http.Handler, id string, want int, target, body string) map[string]any {
	t.Helper()
	op, ok := c.operations[id]
	if !ok {
		t.Fatalf("operation %s is not documented", id)
	}
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	route := pathParameter.ReplaceAllString(regexp.QuoteMeta(op.path), `[^/]+`)
	if !regexp.MustCompile("^" + route + "$").MatchString(parsed.Path) {
		t.Fatalf("%s is not at %s", id, parsed.Path)
	}
	for name := range parsed.Query() {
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

	rec := serve(h, op.method, target, body)
	if rec.Code != want {
		t.Fatalf("%s %s = %d, want %d, body=%s", op.method, target, rec.Code, want, rec.Body.String())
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

// exchange is one request and a part of the answer it has to get.
type exchange struct {
	id           string
	status       int
	target, body string
	want         string
}

// checkExchanges sends one request after the other.
func (c *contract) checkExchanges(t *testing.T, h http.Handler, exchanges []exchange) {
	t.Helper()
	for _, exchange := range exchanges {
		got, err := json.Marshal(c.call(t, h, exchange.id, exchange.status, exchange.target, exchange.body))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(got), exchange.want) {
			t.Errorf("%s %s %s = %s, want %s", exchange.id, exchange.target, exchange.body, got, exchange.want)
		}
	}
}

func TestOpenAPI_HandlersMatchContract(t *testing.T) {
	c := loadContract(t)
	h := New(&contractStore{})
	const (
		list, claim, submit = "/api/releases/v1", "/api/releases/v1/queue/claim", "/api/releases/v1/queue/submit"
		stats, ingest       = "/api/releases/v1/queue/stats", "/api/releases/v1/ingest"
		release, dead       = list + "/" + contractInfohash, list + "/" + deadInfohash
		badRequest          = `"kind":"invalid_request"`
		badInfohash         = badRequest + `,"message":"invalid infohash"`
		verdict             = `{"infohash":"` + contractInfohash + `","claimToken":1,"status":`
		matched             = verdict + `"matched","ref":"tvdb:1","confidence":0.9,"reason":"title"}`
		posts               = `{"posts":[{"title":"a","magnet":"magnet:?xt=urn:btih:` + contractInfohash + `","source":"dmhy","sourceId":"1","url":"https://example.com/1","publishedAt":"2026-06-24T12:00:00Z","sizeBytes":5},{"title":"v2","magnet":"magnet:?xt=urn:btmh:1","source":"dmhy","sourceId":"2","publishedAt":"2026-06-24T12:00:00Z"}]}`
		filters             = "&status=matched,exhausted&maxConfidence=0.9&limit=1"
	)
	page := c.call(t, h, "list_releases", 200, list+"?ref=tvdb:1"+filters, "")
	next := filters + "&cursor=" + url.QueryEscape(fmt.Sprint(page["nextCursor"]))
	oversized := strings.Repeat(" ", maxRequestBytes+1)
	c.checkExchanges(t, h, []exchange{
		{"list_releases", 200, list + "?ref=tvdb:1" + next, "", `"matchStatus":"exhausted","publishedAt":"2026-06-24T12:00:00Z","ref":"","sizeBytes":null,"sources":[],"title":"unscored"}]}`},
		{"list_releases", 200, list + "?since=2026-06-24T12:00:00Z", "", `"items"`},
		{"list_releases", 200, list + "?status=", "", `"items"`},
		{"list_releases", 400, list + "?ref=tvdb:2" + next, "", "invalid_cursor"},
		{"list_releases", 400, list + "?ref=bogus", "", "invalid_ref"},
		{"list_releases", 400, list + "?limit=-1", "", badRequest},

		{"get_release", 200, list + "/AERUKZ4JVPG66AJDIVTYTK6N54ASGRLH", "", `{"attemptCount":1,"confidence":0.5,"createdAt":"2026-06-24T12:00:00Z","firstMatchedAt":"2026-06-24T12:00:00Z","infohash":"` + contractInfohash + `","magnet":"magnet:?","matchEvents":[{"confidence":null,"createdAt":"2026-06-24T12:00:00Z","id":4,"reason":null,"ref":null,"status":"unmatched"},{"confidence":0.5,"createdAt":"2026-06-24T12:00:00Z","id":5,"reason":"title","ref":"tvdb:1","status":"matched"}],"matchStatus":"matched","publishedAt":"2026-06-24T12:00:00Z","rawItems":[{"id":2,"ingestedAt":"2026-06-24T12:00:00Z","publishedAt":"2026-06-24T12:00:00Z","source":"dmhy","sourceId":"1","title":"linked","url":"https://example.com/1"},{"id":3,"ingestedAt":"2026-06-24T12:00:00Z","publishedAt":"2026-06-24T12:00:00Z","source":"nyaa","sourceId":"2","title":"unlinked","url":null}],"ref":"tvdb:1","sizeBytes":5,"sources":["dmhy"],"title":"title","updatedAt":"2026-06-24T12:00:00Z"}`},
		{"get_release", 200, dead, "", `{"attemptCount":0,"confidence":null,"createdAt":"2026-06-24T12:00:00Z","firstMatchedAt":null,"infohash":"` + deadInfohash + `","magnet":null,"matchEvents":[],"matchStatus":"dead","publishedAt":"2026-06-24T12:00:00Z","rawItems":[],"ref":null,"sizeBytes":null,"sources":[],"title":"title","updatedAt":"2026-06-24T12:00:00Z"}`},
		{"get_release", 400, list + "/oops", "", badInfohash},
		{"get_release", 404, list + "/" + strings.Repeat("a", 40), "", "not_found"},
		{"get_magnet", 200, list + "/" + strings.ToUpper(contractInfohash) + "/magnet", "", `{"infohash":"` + contractInfohash + `","magnet":"magnet:?xt=urn:btih:` + contractInfohash + `"}`},
		{"get_magnet", 400, list + "/oops/magnet", "", badInfohash},
		{"get_magnet", 404, list + "/" + strings.Repeat("a", 40) + "/magnet", "", "not_found"},
		// Not 404: the consumer would drop a release that exists.
		{"get_magnet", 500, list + "/" + brokenInfohash + "/magnet", "", `"kind":"internal"`},
		{"get_magnet", 409, dead + "/magnet", "", `"matchStatus":"dead"},"kind":"not_matched"`},

		{"set_release_status", 200, release + "/status", `{"status":"matched","ref":"tvdb:1","reason":"title"}`, `{"ok":true}`},
		{"set_release_status", 400, list + "/oops/status", `{"status":"dead"}`, badInfohash},
		{"set_release_status", 400, release + "/status", `{"status":"exhausted"}`, badRequest},
		{"set_release_status", 400, release + "/status", `{"status":"dead","unknown":1}`, badRequest},
		{"set_release_status", 413, release + "/status", oversized, badRequest},

		{"ingest_releases", 200, ingest, posts, `{"batch":{"conflict":0,"duplicate":0,"new":1,"skipped":1,"updated":0},"queue":{"available":1,"exhausted":6,"leased":2}}`},
		{"ingest_releases", 400, ingest, `{"posts":[{"source":"dmhy"}]}`, `"data":{"index":0},` + badRequest},
		{"ingest_releases", 400, ingest, `{"posts":[` + strings.Repeat("{},", maxBatchPosts) + `{}]}`, "batch_too_large"},
		{"ingest_releases", 413, ingest, oversized, badRequest},

		{"get_queue_stats", 200, stats, "", `{"available":1,"dead":0,"exhausted":6,"leased":2,"matched":4,"suppressed":5,"unmatched":3}`},
		{"claim_releases", 200, claim, `{}`, `"claimToken":1,`},
		{"claim_releases", 200, claim, `{"limit":5,"leaseSeconds":60}`, `{"items":[]}`},
		{"claim_releases", 400, claim, `{"unknown":1}`, badRequest},
		{"claim_releases", 413, claim, oversized, badRequest},
		{"submit_release_match", 200, submit, matched, `{"ok":true}`},
		{"submit_release_match", 200, submit, verdict + `"unmatched"}`, `{"ok":true}`},
		{"submit_release_match", 400, submit, verdict + `"matched"}`, "invalid_ref"},
		{"submit_release_match", 400, submit, verdict + `"dead"}`, badRequest},
		{"submit_release_match", 400, submit, verdict + `"defer"}`, badRequest},
		{"submit_release_match", 400, submit, verdict + `"matched","unknown":1}`, badRequest},
		{"submit_release_match", 413, submit, oversized, badRequest},
	})
	checkCrawlExchanges(t, c)

	for _, tc := range []struct {
		err  error
		id   string
		code int
		kind string
	}{
		{store.ErrNoSuchRelease, "submit_release_match", 404, "not_found"},
		{store.ErrStaleLease, "submit_release_match", 409, "stale_lease"},
		{store.ErrNoActiveLease, "submit_release_match", 409, "no_active_lease"},
		{store.ErrNoSuchRelease, "set_release_status", 404, "not_found"},
		{fmt.Errorf("unmatched -> dead: %w", store.ErrInvalidTransition), "set_release_status", 409, `invalid_transition","message":"unmatched -\u003e dead: indexer: invalid status transition`},
		{store.ErrRefRequired, "set_release_status", 400, "invalid_request"},
		{store.ErrRefForbidden, "set_release_status", 400, "invalid_request"},
		{cursor.ErrInvalidRef, "set_release_status", 400, "invalid_ref"},
	} {
		target, body := submit, matched
		if tc.id == "set_release_status" {
			target, body = release+"/status", `{"status":"dead"}`
		}
		c.checkExchanges(t, New(&contractStore{err: tc.err}), []exchange{{tc.id, tc.code, target, body, `"kind":"` + tc.kind + `"`}})
	}
	const internal = `"kind":"internal","message":"internal error"`
	c.checkExchanges(t, New(&contractStore{err: errors.New("connection refused")}), []exchange{
		{"list_releases", 500, list, "", internal},
		{"get_release", 500, release, "", internal},
		{"get_magnet", 500, release + "/magnet", "", internal},
		{"set_release_status", 500, release + "/status", `{"status":"dead"}`, internal},
		{"ingest_releases", 500, ingest, posts, `"kind":"internal","message":"ingest failed"`},
		{"ingest_releases", 500, ingest, `{"posts":[]}`, "queue stats failed"},
		{"get_queue_stats", 500, stats, "", internal},
		{"claim_releases", 500, claim, `{}`, internal},
		{"submit_release_match", 500, submit, matched, internal},
	})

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

func checkCrawlExchanges(t *testing.T, c *contract) {
	t.Helper()
	const nyaa = "/api/releases/v1/sources/nyaa/crawl"
	older, newer := time.Date(2026, time.June, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, time.June, 2, 0, 0, 0, 0, time.UTC)
	post := api.RawPost{Source: "nyaa", SourceID: "1", Magnet: contractInfohash}
	chunk := crawl.CrawlResponse{Posts: []api.RawPost{post, post, post}, NextCursor: "next", HasMore: true, StopReason: "page_budget", PagesFetched: 2}
	chunk.Posts[0].PublishedAt, chunk.Posts[1].PublishedAt = newer, older
	crawling := func(err error, crawler fakeChunkCrawler) *Handler {
		h := New(&contractStore{err: err})
		h.RegisterCrawler("nyaa", &crawler)
		return h
	}
	c.checkExchanges(t, crawling(nil, fakeChunkCrawler{result: chunk}), []exchange{
		{"crawl_source", 200, nyaa, `{"pageSize":3,"cursor":"` + crawl.FormatCursor("nyaa", 2, 10) + `","lookback":"2w12h"}`, `{"batch":{"conflict":0,"duplicate":0,"new":3,"skipped":0,"updated":0},"hasMore":true,"newestPublishedAt":"2026-06-02T00:00:00Z","nextCursor":"next","oldestPublishedAt":"2026-06-01T00:00:00Z","pagesFetched":2,"posts":3,"queue":{"available":1,"exhausted":6,"leased":2},"source":"nyaa","stopReason":"page_budget"}`},
		{"crawl_source", 400, nyaa, `{"pageSize":-1}`, "pageSize"},
		{"crawl_source", 400, nyaa, `{"pageSize":201}`, "pageSize"},
		{"crawl_source", 400, nyaa, `{"cursor":"nope"}`, `"kind":"invalid_request","message":"nyaa: malformed cursor`},
		{"crawl_source", 400, nyaa, `{"cursor":"` + crawl.FormatCursor("dmhy", 1, 0) + `"}`, "cursor was minted"},
		{"crawl_source", 400, nyaa, `{"lookback":"forever"}`, `"lookback":"forever"`},
		{"crawl_source", 400, nyaa, `{`, `"kind":"invalid_request"`},
		{"crawl_source", 404, "/api/releases/v1/sources/dmhy/crawl", `{}`, `"data":{"known":["dmhy","nyaa"],"source":"dmhy"},"kind":"not_found"`},
		{"crawl_source", 413, nyaa, strings.Repeat(" ", maxRequestBytes+1), `"kind":"invalid_request"`},
	})
	for _, reason := range []string{crawl.StopLookbackBoundary, crawl.StopArchiveFloor} {
		last := fakeChunkCrawler{result: crawl.CrawlResponse{StopReason: reason}}
		c.checkExchanges(t, crawling(nil, last), []exchange{{"crawl_source", 200, nyaa, `{"pageSize":0}`, `"hasMore":false,"pagesFetched":0,"posts":0,"queue":{"available":1,"exhausted":6,"leased":2},"source":"nyaa","stopReason":"` + reason + `"}`}})
	}
	c.checkExchanges(t, crawling(errors.New("connection refused"), fakeChunkCrawler{result: chunk}), []exchange{{"crawl_source", 500, nyaa, `{}`, `"kind":"internal","message":"ingest failed"`}})
	c.checkExchanges(t, crawling(nil, fakeChunkCrawler{err: errors.New("timeout")}), []exchange{{"crawl_source", 502, nyaa, `{}`, `"kind":"upstream_error"`}})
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
