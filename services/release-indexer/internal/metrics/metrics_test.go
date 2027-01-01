package metrics

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"

	"github.com/wyvernzora/kura/services/release-indexer/internal/store"
	"github.com/wyvernzora/kura/services/release-indexer/pkg/api"
)

func TestHTTPWrapRecordsRouteAndStatus(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := newHTTP(reg, "testapp", map[string]string{"/known": "/known", "/api/releases/v1/": "/api/releases/v1/{infohash}"})
	handler := m.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/known", http.NoBody))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/releases/v1/0123456789abcdef0123456789abcdef01234567/magnet", http.NoBody))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/random/123", http.NoBody))

	got := testutil.ToFloat64(m.requests.WithLabelValues(http.MethodPost, "/known", "202"))
	if got != 1 {
		t.Fatalf("known route count = %v, want 1", got)
	}
	got = testutil.ToFloat64(m.requests.WithLabelValues(http.MethodGet, "/api/releases/v1/{infohash}/magnet", "202"))
	if got != 1 {
		t.Fatalf("magnet route count = %v, want 1", got)
	}
	got = testutil.ToFloat64(m.requests.WithLabelValues(http.MethodGet, "other", "202"))
	if got != 1 {
		t.Fatalf("other route count = %v, want 1", got)
	}

	if _, err := reg.Gather(); err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
}

func TestRouteLabelsContractDocument(t *testing.T) {
	const path = "/api/releases/v1/openapi.json"
	if got := New("test", "test", fakeQueueStats{}).HTTP.Route(path); got != path {
		t.Errorf("Route(%s) = %s, want its own label", path, got)
	}
}

func TestConstructorsUseIndependentRegistries(t *testing.T) {
	q := fakeQueueStats{}
	_ = New("v", "c", q)
	_ = New("v", "c", q)
}

func TestSubmitConfidenceRecordsMatchedAndSuppressed(t *testing.T) {
	m := New("v", "c", fakeQueueStats{})

	matched := 0.94
	suppressed := 0.73
	unmatched := 0.51
	m.Submit("matched", "ok", &matched)
	m.Submit("suppressed", "ok", &suppressed)
	m.Submit("unmatched", "ok", &unmatched)
	m.Submit("matched", "error", &matched)

	assertHistogram(t, m.submitConfidence.WithLabelValues("matched"), 1, matched)
	assertHistogram(t, m.submitConfidence.WithLabelValues("suppressed"), 1, suppressed)
}

func TestQueueStatsErrorDoesNotFailScrape(t *testing.T) {
	m := New("v", "c", fakeQueueStats{err: errors.New("boom")})
	rec := httptest.NewRecorder()

	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))
	resp := rec.Result()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/metrics status = %d, want 200", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read /metrics: %v", err)
	}
	if !strings.Contains(string(body), "kura_indexer_queue_stats_scrape_ok 0") {
		t.Fatalf("/metrics missing queue scrape failure gauge:\n%s", body)
	}
}

func TestMetricsPrecreatesIngestPostCounters(t *testing.T) {
	m := New("v", "c", fakeQueueStats{})
	rec := httptest.NewRecorder()

	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))
	body, err := io.ReadAll(rec.Result().Body)
	if err != nil {
		t.Fatalf("read /metrics: %v", err)
	}
	text := string(body)
	for _, source := range api.Sources() {
		for _, result := range []string{"new", "updated", "duplicate", "conflict", "skipped", "error"} {
			want := `kura_indexer_ingest_posts_total{result="` + result + `",source="` + source + `"} 0`
			if !strings.Contains(text, want) {
				t.Fatalf("/metrics missing %q:\n%s", want, text)
			}
		}
	}
}

func TestCatalogStatsScrape(t *testing.T) {
	m := New("v", "c", fakeQueueStats{
		catalog: store.CatalogStats{RawPosts: 7, Infohashes: 3, Refs: 2},
	})
	rec := httptest.NewRecorder()

	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))
	body, err := io.ReadAll(rec.Result().Body)
	if err != nil {
		t.Fatalf("read /metrics: %v", err)
	}
	text := string(body)
	for _, want := range []string{
		"kura_indexer_catalog_raw_posts 7",
		"kura_indexer_catalog_infohashes 3",
		"kura_indexer_catalog_refs 2",
		"kura_indexer_catalog_stats_scrape_ok 1",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("/metrics missing %q:\n%s", want, text)
		}
	}
}

type fakeQueueStats struct {
	err     error
	catalog store.CatalogStats
}

func (f fakeQueueStats) QueueStats(context.Context) (store.QueueStats, error) {
	return store.QueueStats{Available: 1}, f.err
}

func (f fakeQueueStats) CatalogStats(context.Context) (store.CatalogStats, error) {
	return f.catalog, f.err
}

func assertHistogram(t *testing.T, metric prometheus.Observer, count uint64, sum float64) {
	t.Helper()
	var pb dto.Metric
	if err := metric.(prometheus.Metric).Write(&pb); err != nil {
		t.Fatalf("write histogram: %v", err)
	}
	h := pb.GetHistogram()
	if h.GetSampleCount() != count || h.GetSampleSum() != sum {
		t.Fatalf("histogram = count %d sum %v, want count %d sum %v", h.GetSampleCount(), h.GetSampleSum(), count, sum)
	}
}

func TestUnmatchedReasonNormalizesFreeText(t *testing.T) {
	m := New("v", "c", fakeQueueStats{})
	m.UnmatchedReason("unmatched", "no_candidate")
	m.UnmatchedReason("unmatched", "  Parse_Failure ")
	m.UnmatchedReason("unmatched", "the moon was in the wrong phase")
	m.UnmatchedReason("unmatched", "")
	m.UnmatchedReason("matched", "no_candidate") // wrong status: ignored

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))
	body := rec.Body.String()
	for _, want := range []string{
		`kura_indexer_submit_unmatched_reasons_total{reason="no_candidate"} 1`,
		`kura_indexer_submit_unmatched_reasons_total{reason="parse_failure"} 1`,
		`kura_indexer_submit_unmatched_reasons_total{reason="other"} 1`,
		`kura_indexer_submit_unmatched_reasons_total{reason="none"} 1`,
		`kura_indexer_submit_unmatched_reasons_total{reason="ambiguous"} 0`,
		`kura_indexer_submit_unmatched_reasons_total{reason="low_confidence"} 0`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("scrape missing %q", want)
		}
	}
}

func TestSourceCrawlSuccessStampsGauge(t *testing.T) {
	m := New("v", "c", fakeQueueStats{})
	m.SourceCrawlSuccess("dmhy")

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))
	body := rec.Body.String()
	if strings.Contains(body, `kura_indexer_source_last_success_timestamp_seconds{source="nyaa"}`) {
		t.Errorf("nyaa gauge should be absent before its first success (disabled sources must export nothing)")
	}
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, `kura_indexer_source_last_success_timestamp_seconds{source="dmhy"} `) {
			if strings.HasSuffix(line, " 0") {
				t.Errorf("dmhy gauge not stamped: %s", line)
			}
			return
		}
	}
	t.Errorf("dmhy gauge missing from scrape")
}
