package rest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wyvernzora/kura/services/release-indexer/internal/store"
)

type fakeStore struct {
	claim         store.ClaimParams
	submit        store.SubmitParams
	ingest        []store.IngestParams
	ingestOutcome store.IngestOutcome
	queueStats    store.QueueStats
	queueStatsErr error
	releaseQuery  store.ReleaseQuery
	releasePage   store.ReleasePage
	setStatus     store.SetStatusParams
}

func (f *fakeStore) Ping(context.Context) error { return nil }
func (f *fakeStore) IngestN(_ context.Context, p store.IngestParams) (store.IngestOutcome, error) {
	f.ingest = append(f.ingest, p)
	return f.ingestOutcome, nil
}
func (f *fakeStore) Claim(_ context.Context, p store.ClaimParams) (store.ClaimResult, error) {
	f.claim = p
	return store.ClaimResult{
		Items: []store.ClaimedRelease{{
			Infohash:     "0123456789abcdef0123456789abcdef01234567",
			ClaimToken:   1,
			AttemptCount: 1,
			LeaseExpires: time.Unix(1, 0).UTC(),
		}},
	}, nil
}
func (f *fakeStore) Submit(_ context.Context, p store.SubmitParams) error {
	f.submit = p
	return nil
}
func (f *fakeStore) SetStatus(_ context.Context, p store.SetStatusParams) error {
	f.setStatus = p
	return nil
}
func (f *fakeStore) QueueStats(context.Context) (store.QueueStats, error) {
	return f.queueStats, f.queueStatsErr
}
func (f *fakeStore) CatalogStats(context.Context) (store.CatalogStats, error) {
	return store.CatalogStats{}, nil
}
func (f *fakeStore) ListReleases(_ context.Context, q store.ReleaseQuery) (store.ReleasePage, error) {
	f.releaseQuery = q
	return f.releasePage, nil
}
func (f *fakeStore) GetRelease(context.Context, string) (store.ReleaseDetail, error) {
	return store.ReleaseDetail{}, store.ErrNoSuchRelease
}
func (f *fakeStore) ResolveMagnets(context.Context, []string) (map[string]string, error) {
	return map[string]string{}, nil
}
func (f *fakeStore) Close() error { return nil }

func TestClaimRejectsInvalidJSON(t *testing.T) {
	st := &fakeStore{}
	for _, body := range []string{"", "{"} {
		req := httptest.NewRequest(http.MethodPost, "/api/releases/v1/queue/claim", strings.NewReader(body))
		rec := httptest.NewRecorder()

		New(st).ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %q: status = %d, want %d; response %s", body, rec.Code, http.StatusBadRequest, rec.Body.String())
		}
	}
}

func TestSubmitPreservesSuppressedConfidence(t *testing.T) {
	st := &fakeStore{}
	req := httptest.NewRequest(http.MethodPost, "/api/releases/v1/queue/submit", strings.NewReader(`{
		"infohash":"0123456789abcdef0123456789abcdef01234567",
		"claimToken":1,
		"status":"suppressed",
		"confidence":0.73
	}`))
	rec := httptest.NewRecorder()

	New(st).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; response %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if st.submit.Confidence == nil || *st.submit.Confidence != 0.73 {
		t.Fatalf("confidence = %v, want 0.73", st.submit.Confidence)
	}
}

func TestSetStatusRoutesToStore(t *testing.T) {
	st := &fakeStore{}
	req := httptest.NewRequest(http.MethodPut,
		"/api/releases/v1/0123456789ABCDEF0123456789abcdef01234567/status",
		strings.NewReader(`{"status":"dead","reason":"stalled at 0%"}`))
	rec := httptest.NewRecorder()

	New(st).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; response %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	// The path infohash is normalized before it reaches the store, so an
	// uppercase caller cannot write a row key the rest of the service
	// would never match.
	if st.setStatus.Infohash != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("infohash = %q, want the lowercased form", st.setStatus.Infohash)
	}
	if st.setStatus.Status != "dead" || st.setStatus.Reason != "stalled at 0%" {
		t.Fatalf("params = %+v, want dead with the reason preserved", st.setStatus)
	}
}

// Requeue is the other operator row: exhausted back to unmatched, no ref.
func TestSetStatusForwardsRequeue(t *testing.T) {
	st := &fakeStore{}
	req := httptest.NewRequest(http.MethodPut,
		"/api/releases/v1/0123456789abcdef0123456789abcdef01234567/status",
		strings.NewReader(`{"status":"unmatched","reason":"new source posting"}`))
	rec := httptest.NewRecorder()

	New(st).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; response %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if st.setStatus.Status != "unmatched" || st.setStatus.Ref != "" {
		t.Fatalf("params = %+v, want unmatched with no ref", st.setStatus)
	}
}

func TestSetStatusRejectsNonPut(t *testing.T) {
	rec := httptest.NewRecorder()
	New(&fakeStore{}).ServeHTTP(rec, httptest.NewRequest(http.MethodPost,
		"/api/releases/v1/0123456789abcdef0123456789abcdef01234567/status",
		strings.NewReader(`{"status":"dead"}`)))

	if rec.Code != http.StatusMethodNotAllowed || !strings.Contains(rec.Body.String(), `"kind":"method_not_allowed"`) {
		t.Fatalf("status = %d, want %d; response %s", rec.Code, http.StatusMethodNotAllowed, rec.Body.String())
	}
}
