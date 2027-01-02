//go:build conformance

package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/wyvernzora/kura/services/release-indexer/internal/rest"
	"github.com/wyvernzora/kura/services/release-indexer/internal/store"
	"github.com/wyvernzora/kura/services/release-indexer/pkg/api"
)

// claimedFixture returns a store holding one release, claimed for 60 seconds.
func claimedFixture(t *testing.T) (store.Store, *fakeClock, store.ClaimedRelease) {
	t.Helper()
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 6, 24, 12, 0, 0, 0, time.UTC)}
	st := newConformanceStoreWithClock(t, clock)
	seedRelease(t, ctx, st, apiIH1, "one-verdict", clock.now)
	return st, clock, claimOne(t, ctx, st, 60)
}

func verdict(token int64, status string) store.SubmitParams {
	p := store.SubmitParams{Infohash: apiIH1, ClaimToken: token, Status: status, Reason: "verdict " + status}
	if status == "matched" {
		p.Ref = "tvdb:123"
		p.Confidence = ptr(0.9)
	}
	return p
}

func mustSubmit(t *testing.T, ctx context.Context, st store.Store, token int64, status string) {
	t.Helper()
	if err := st.Submit(ctx, verdict(token, status)); err != nil {
		t.Fatalf("Submit %s: %v", status, err)
	}
}

// assertStale submits a verdict that must be refused and change nothing.
func assertStale(t *testing.T, ctx context.Context, st store.Store, token int64, status, when string) {
	t.Helper()
	want := string(mustJSON(t, mustGetRelease(t, ctx, st, apiIH1)))
	if err := st.Submit(ctx, verdict(token, status)); !errors.Is(err, store.ErrStaleLease) {
		t.Errorf("Submit %s %s: err = %v, want stale lease", status, when, err)
	}
	if got := string(mustJSON(t, mustGetRelease(t, ctx, st, apiIH1))); got != want {
		t.Errorf("Submit %s %s changed the release:\n got %s\nwant %s", status, when, got, want)
	}
}

func TestOneVerdict_UnmatchedConsumesTheClaim(t *testing.T) {
	for _, second := range []string{"unmatched", "matched", "suppressed"} {
		t.Run("then "+second, func(t *testing.T) {
			ctx := context.Background()
			st, clock, claimed := claimedFixture(t)
			mustSubmit(t, ctx, st, claimed.ClaimToken, "unmatched")
			got := mustGetRelease(t, ctx, st, apiIH1)
			if got.MatchStatus != "unmatched" || got.AttemptCount != 1 || len(got.MatchEvents) != 1 {
				t.Fatalf("after the first verdict = %s, %d attempts, %d events; want unmatched, 1, 1",
					got.MatchStatus, got.AttemptCount, len(got.MatchEvents))
			}

			clock.Advance(time.Second)
			assertStale(t, ctx, st, claimed.ClaimToken, second, "as the second verdict of one claim")
		})
	}
}

func TestOneVerdict_UnmatchedKeepsTheCooldown(t *testing.T) {
	ctx := context.Background()
	st, clock, first := claimedFixture(t)
	mustSubmit(t, ctx, st, first.ClaimToken, "unmatched")

	clock.Advance(59 * time.Second)
	res, err := st.Claim(ctx, store.ClaimParams{LeaseSeconds: 60})
	if err != nil || len(res.Items) != 0 {
		t.Fatalf("Claim one second before the lease ends = %d items, err %v; want none", len(res.Items), err)
	}
	qs, err := st.QueueStats(ctx)
	if err != nil || qs.Leased != 1 || qs.Available != 0 {
		t.Fatalf("QueueStats in cooldown = %+v, err %v; want leased=1 available=0", qs, err)
	}

	clock.Advance(time.Second)
	second := claimOne(t, ctx, st, 60)
	if second.ClaimToken != first.ClaimToken+1 || second.AttemptCount != 1 {
		t.Fatalf("second claim = token %d, %d attempts; want token %d, 1 attempt",
			second.ClaimToken, second.AttemptCount, first.ClaimToken+1)
	}

	clock.Advance(60 * time.Second)
	assertStale(t, ctx, st, second.ClaimToken, "matched", "with an unused claim after its lease ended")
	third := claimOne(t, ctx, st, 60)
	mustSubmit(t, ctx, st, third.ClaimToken, "suppressed")
	assertStale(t, ctx, st, third.ClaimToken, "suppressed", "after suppressed")
}

func TestOneVerdict_ParallelSubmitsAcceptExactlyOne(t *testing.T) {
	st, _, claimed := claimedFixture(t) // may start the database first
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Hold the row lock until every submit waits for it, so that they overlap.
	dsn, err := dsnForDatabase(sharedPGDSN, fmt.Sprintf("kura_test_%d", dbCounter.Load()))
	if err != nil {
		t.Fatalf("derive DSN: %v", err)
	}
	holder, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer holder.Close(ctx)
	if _, err := holder.Exec(ctx, `BEGIN; SELECT 1 FROM releases FOR UPDATE`); err != nil {
		t.Fatalf("lock the release: %v", err)
	}

	errs := make([]error, 4) // pgxpool opens at least four connections.
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { errs[i] = st.Submit(ctx, verdict(claimed.ClaimToken, "unmatched")) })
	}
	for blocked := 0; blocked < len(errs); time.Sleep(10 * time.Millisecond) {
		if err := holder.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE NOT granted`).Scan(&blocked); err != nil {
			t.Fatalf("%d of %d submits wait for the lock: %v", blocked, len(errs), err)
		}
	}
	if _, err := holder.Exec(ctx, `ROLLBACK`); err != nil {
		t.Fatalf("unlock the release: %v", err)
	}
	wg.Wait()

	accepted := 0
	for _, err := range errs {
		switch {
		case err == nil:
			accepted++
		case !errors.Is(err, store.ErrStaleLease):
			t.Errorf("parallel Submit err = %v, want stale lease", err)
		}
	}
	got := mustGetRelease(t, ctx, st, apiIH1)
	if accepted != 1 || got.MatchStatus != "unmatched" || got.AttemptCount != 1 || len(got.MatchEvents) != 1 {
		t.Fatalf("parallel submits: %d accepted, status %s, %d attempts, %d events; want 1, unmatched, 1, 1",
			accepted, got.MatchStatus, got.AttemptCount, len(got.MatchEvents))
	}
}

func TestOneVerdict_RESTReuseIsAStaleLeaseConflict(t *testing.T) {
	st, _, claimed := claimedFixture(t)
	handler := rest.New(st)
	submit := func() *httptest.ResponseRecorder {
		body := mustJSON(t, map[string]any{
			"infohash": apiIH1, "claimToken": claimed.ClaimToken, "status": "unmatched",
		})
		req := httptest.NewRequest(http.MethodPost, "/api/releases/v1/queue/submit", strings.NewReader(string(body)))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	if rec := submit(); rec.Code != http.StatusOK {
		t.Fatalf("first submit = %d, want 200; response %s", rec.Code, rec.Body.String())
	}
	rec := submit()
	if rec.Code != http.StatusConflict {
		t.Fatalf("second submit = %d, want 409; response %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Kind    string `json:"kind"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error response %s: %v", rec.Body.String(), err)
	}
	if body.Kind != api.KindStaleLease || body.Message == "" {
		t.Fatalf("error response = %s, want kind %s and a message", rec.Body.String(), api.KindStaleLease)
	}
}
