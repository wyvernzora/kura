package rest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wyvernzora/kura/services/release-indexer/pkg/api"
	"github.com/wyvernzora/kura/services/release-indexer/pkg/crawl"
)

type fakeChunkCrawler struct {
	pageSize int
	cursor   string
	lookback time.Duration
	result   crawl.CrawlResponse
	err      error
}

func (f *fakeChunkCrawler) CrawlChunk(_ context.Context, pageSize int, cursor string, lookback time.Duration) (crawl.CrawlResponse, error) {
	f.pageSize = pageSize
	f.cursor = cursor
	f.lookback = lookback
	return f.result, f.err
}

func crawlRequest(t *testing.T, h *Handler, source, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/releases/v1/sources/"+source+"/crawl", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestCrawlEndpointForwardsParametersAndIngests(t *testing.T) {
	const magnet = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"
	crawler := &fakeChunkCrawler{result: crawl.CrawlResponse{Posts: []api.RawPost{
		{Source: api.SourceNyaa, SourceID: "1", Magnet: magnet},
		{Source: api.SourceNyaa, SourceID: "2", Magnet: magnet},
	}}}
	st := &fakeStore{}
	h := New(st)
	h.RegisterCrawler(api.SourceNyaa, crawler)

	cursor := crawl.FormatCursor(api.SourceNyaa, 2, 10)
	rec := crawlRequest(t, h, api.SourceNyaa,
		`{"pageSize":3,"cursor":"`+cursor+`","lookback":"30d"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if crawler.pageSize != 3 || crawler.cursor != cursor || crawler.lookback != 30*24*time.Hour {
		t.Fatalf("crawl call = size %d cursor %q lookback %s", crawler.pageSize, crawler.cursor, crawler.lookback)
	}
	if len(st.ingest) != 2 {
		t.Fatalf("ingested = %d, want 2", len(st.ingest))
	}
}

func TestCrawlEndpointDefaultsPageSize(t *testing.T) {
	crawler := &fakeChunkCrawler{}
	h := New(&fakeStore{})
	h.RegisterCrawler(api.SourceNyaa, crawler)

	rec := crawlRequest(t, h, api.SourceNyaa, `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if crawler.pageSize != 200 {
		t.Fatalf("pageSize = %d, want default 200", crawler.pageSize)
	}
}
