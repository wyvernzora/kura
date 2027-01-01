package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wyvernzora/kura/services/library-manager/internal/domain/refs"
	"github.com/wyvernzora/kura/services/library-manager/internal/provider"
	"github.com/wyvernzora/kura/services/library-manager/internal/textnorm"
	"github.com/wyvernzora/kura/services/library-manager/internal/workflow"
)

// posterSource is a fake provider.Source whose Search returns two
// candidates (so Resolve treats the result as ambiguous and runs the
// enrichment fetch) and whose GetSeries returns a per-id poster.
type posterSource struct{}

func (posterSource) Key() string { return "tvdb" }

func (posterSource) Search(context.Context, textnorm.NFCString, provider.SearchOptions) ([]provider.SearchResult, error) {
	return []provider.SearchResult{
		{SeriesSummary: provider.SeriesSummary{MetadataRef: mustMeta("tvdb:1"), PreferredTitle: textnorm.NFC("One")}},
		{SeriesSummary: provider.SeriesSummary{MetadataRef: mustMeta("tvdb:2"), PreferredTitle: textnorm.NFC("Two")}},
	}, nil
}

func (posterSource) GetSeries(_ context.Context, id, _ string) (provider.Series, error) {
	return provider.Series{
		SeriesSummary: provider.SeriesSummary{MetadataRef: mustMeta("tvdb:" + id)},
		Poster: provider.Artwork{
			URL:          "https://art/" + id + ".jpg",
			ThumbnailURL: "https://art/" + id + "-thumb.jpg",
		},
	}, nil
}

func (p posterSource) GetSeriesSummary(ctx context.Context, id string) (provider.SeriesSummary, error) {
	series, err := p.GetSeries(ctx, id, "")
	if err != nil {
		return provider.SeriesSummary{}, err
	}
	summary := series.SeriesSummary
	summary.Poster = series.Poster
	return summary, nil
}

// countingSource records which detail call resolve enrichment makes.
// GetSeries walks the provider's full paginated episode spine; using it
// to fetch genres for a 50-candidate list cost hundreds of upstream
// requests and made TVDB search take tens of seconds.
type countingSource struct {
	seriesCalls  atomic.Int32
	summaryCalls atomic.Int32
}

func (*countingSource) Key() string { return "tvdb" }

func (*countingSource) Search(context.Context, textnorm.NFCString, provider.SearchOptions) ([]provider.SearchResult, error) {
	return []provider.SearchResult{
		{SeriesSummary: provider.SeriesSummary{MetadataRef: mustMeta("tvdb:1"), PreferredTitle: textnorm.NFC("One")}},
		{SeriesSummary: provider.SeriesSummary{MetadataRef: mustMeta("tvdb:2"), PreferredTitle: textnorm.NFC("Two")}},
	}, nil
}

func (c *countingSource) GetSeries(context.Context, string, string) (provider.Series, error) {
	c.seriesCalls.Add(1)
	return provider.Series{}, nil
}

func (c *countingSource) GetSeriesSummary(_ context.Context, id string) (provider.SeriesSummary, error) {
	c.summaryCalls.Add(1)
	return provider.SeriesSummary{MetadataRef: mustMeta("tvdb:" + id), Genres: []string{"Anime"}}, nil
}

func TestResolveEnrichesWithoutEpisodeSpine(t *testing.T) {
	source := &countingSource{}
	deps := workflow.Deps{
		Provider: workflow.NewProviderFactory(func() (provider.Source, error) { return source, nil }),
	}
	out, err := workflow.Resolve(context.Background(), deps, workflow.ResolveInput{Terms: []string{"query"}})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(out.Candidates) != 2 {
		t.Fatalf("len(candidates) = %d, want 2", len(out.Candidates))
	}
	if got := source.seriesCalls.Load(); got != 0 {
		t.Fatalf("GetSeries calls = %d, want 0 (enrichment must not fetch episodes)", got)
	}
	if got := source.summaryCalls.Load(); got != 2 {
		t.Fatalf("GetSeriesSummary calls = %d, want 2", got)
	}
	for _, c := range out.Candidates {
		if len(c.Genres) != 1 || c.Genres[0] != "Anime" {
			t.Fatalf("candidate %s genres = %#v, want enriched", c.Ref, c.Genres)
		}
	}
}

func mustMeta(s string) refs.Metadata {
	m, err := refs.ParseMetadata(s)
	if err != nil {
		panic(err)
	}
	return m
}

// searchPosterSource returns candidates whose search summaries already
// carry a poster, and whose per-candidate detail fetch always fails —
// mimicking TVDB rate-limiting the extended endpoint under concurrency.
type searchPosterSource struct{}

func (searchPosterSource) Key() string { return "tvdb" }

func (searchPosterSource) Search(context.Context, textnorm.NFCString, provider.SearchOptions) ([]provider.SearchResult, error) {
	return []provider.SearchResult{
		{SeriesSummary: provider.SeriesSummary{
			MetadataRef:    mustMeta("tvdb:1"),
			PreferredTitle: textnorm.NFC("One"),
			Poster:         provider.Artwork{URL: "https://search/1.jpg", ThumbnailURL: "https://search/1-t.jpg"},
		}},
		{SeriesSummary: provider.SeriesSummary{
			MetadataRef:    mustMeta("tvdb:2"),
			PreferredTitle: textnorm.NFC("Two"),
			Poster:         provider.Artwork{URL: "https://search/2.jpg", ThumbnailURL: "https://search/2-t.jpg"},
		}},
	}, nil
}

func (searchPosterSource) GetSeries(context.Context, string, string) (provider.Series, error) {
	return provider.Series{}, errors.New("rate limited")
}

func (searchPosterSource) GetSeriesSummary(context.Context, string) (provider.SeriesSummary, error) {
	return provider.SeriesSummary{}, errors.New("rate limited")
}

// TestResolveUsesSearchPosterWhenEnrichmentFails is the regression for
// candidates rendering a placeholder poster: the search poster must
// survive even when the enrichment detail fetch errors out.
func TestResolveUsesSearchPosterWhenEnrichmentFails(t *testing.T) {
	deps := workflow.Deps{
		Provider: workflow.NewProviderFactory(func() (provider.Source, error) {
			return searchPosterSource{}, nil
		}),
	}
	res, err := workflow.Resolve(context.Background(), deps, workflow.ResolveInput{Terms: []string{"anything"}})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(res.Candidates) != 2 {
		t.Fatalf("candidates = %d, want 2", len(res.Candidates))
	}
	for _, c := range res.Candidates {
		id := c.Ref.ID()
		if want := "https://search/" + id + ".jpg"; c.PosterURL != want {
			t.Errorf("ref %s posterUrl = %q, want %q", c.Ref, c.PosterURL, want)
		}
		if want := "https://search/" + id + "-t.jpg"; c.PosterThumbnailURL != want {
			t.Errorf("ref %s posterThumbnailUrl = %q, want %q", c.Ref, c.PosterThumbnailURL, want)
		}
	}
}

// TestResolveSurfacesCandidatePosters guards the enrichment fallback:
// when the search summary has no poster, the poster fetched during
// enrichment carries through to the response candidates.
func TestResolveSurfacesCandidatePosters(t *testing.T) {
	deps := workflow.Deps{
		Provider: workflow.NewProviderFactory(func() (provider.Source, error) {
			return posterSource{}, nil
		}),
	}
	res, err := workflow.Resolve(context.Background(), deps, workflow.ResolveInput{Terms: []string{"anything"}})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(res.Candidates) != 2 {
		t.Fatalf("candidates = %d, want 2", len(res.Candidates))
	}
	for _, c := range res.Candidates {
		id := c.Ref.ID()
		if want := "https://art/" + id + ".jpg"; c.PosterURL != want {
			t.Errorf("ref %s posterUrl = %q, want %q", c.Ref, c.PosterURL, want)
		}
		if want := "https://art/" + id + "-thumb.jpg"; c.PosterThumbnailURL != want {
			t.Errorf("ref %s posterThumbnailUrl = %q, want %q", c.Ref, c.PosterThumbnailURL, want)
		}
	}
}

// lookupSource finds ids in search order without genres. The detail fetch of
// an id takes its entry in delays, unless its context ends first. Then it
// fails with its entry in errs, or else supplies genres.
type lookupSource struct {
	ids          []string
	errs         map[string]error
	delays       map[string]time.Duration
	summaryCalls atomic.Int32
}

func (*lookupSource) Key() string { return "tvdb" }

func (s *lookupSource) Search(context.Context, textnorm.NFCString, provider.SearchOptions) ([]provider.SearchResult, error) {
	var out []provider.SearchResult
	for _, id := range s.ids {
		out = append(out, provider.SearchResult{SeriesSummary: provider.SeriesSummary{MetadataRef: mustMeta("tvdb:" + id)}})
	}
	return out, nil
}

func (*lookupSource) GetSeries(_ context.Context, id, _ string) (provider.Series, error) {
	return provider.Series{SeriesSummary: provider.SeriesSummary{
		MetadataRef: mustMeta("tvdb:" + id),
		Genres:      []string{"Anime"},
	}}, nil
}

func (s *lookupSource) GetSeriesSummary(ctx context.Context, id string) (provider.SeriesSummary, error) {
	s.summaryCalls.Add(1)
	select {
	case <-time.After(s.delays[id]):
	case <-ctx.Done():
		return provider.SeriesSummary{}, ctx.Err()
	}
	if err := s.errs[id]; err != nil {
		return provider.SeriesSummary{}, fmt.Errorf("lookup %s: %w", id, err)
	}
	series, err := s.GetSeries(ctx, id, "")
	return series.SeriesSummary, err
}

// TestResolveDropsOnlyMissingCandidates is the regression for search hits
// that the provider has deleted: only a confirmed not-found drops a
// candidate, every other lookup failure keeps it without genres.
func TestResolveDropsOnlyMissingCandidates(t *testing.T) {
	for _, tc := range []struct {
		name      string
		term      string
		ids       []string
		errs      map[string]error
		want      []string
		wantCalls int32
	}{
		{"one of several missing", "query", []string{"3", "1", "2"}, map[string]error{"1": provider.ErrNotFound}, []string{"tvdb:3", "tvdb:2"}, 3},
		{"all missing", "query", []string{"1", "2"}, map[string]error{"1": provider.ErrNotFound, "2": provider.ErrNotFound}, nil, 2},
		{"lone live", "query", []string{"1"}, nil, []string{"tvdb:1"}, 1},
		{"lone missing", "query", []string{"1"}, map[string]error{"1": provider.ErrNotFound}, nil, 1},
		{"several transient", "query", []string{"3", "1", "2"}, map[string]error{"3": provider.ErrUnavailable, "1": provider.ErrUnauthorized, "2": context.DeadlineExceeded}, []string{"tvdb:3", "tvdb:1", "tvdb:2"}, 3},
		{"lone unavailable", "query", []string{"1"}, map[string]error{"1": provider.ErrUnavailable}, []string{"tvdb:1"}, 1},
		{"lone unauthorized", "query", []string{"1"}, map[string]error{"1": provider.ErrUnauthorized}, []string{"tvdb:1"}, 1},
		{"lone timeout", "query", []string{"1"}, map[string]error{"1": context.DeadlineExceeded}, []string{"tvdb:1"}, 1},
		{"exact id", "tvdb:1", nil, nil, []string{"tvdb:1"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &lookupSource{ids: tc.ids, errs: tc.errs}
			deps := workflow.Deps{
				Provider: workflow.NewProviderFactory(func() (provider.Source, error) { return source, nil }),
			}
			out, err := workflow.Resolve(context.Background(), deps, workflow.ResolveInput{Terms: []string{tc.term}})
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			var got []string
			for _, c := range out.Candidates {
				got = append(got, c.Ref.String())
				if enriched, want := len(c.Genres) > 0, tc.errs[c.Ref.ID()] == nil; enriched != want {
					t.Errorf("candidate %s has genres = %t, want %t", c.Ref, enriched, want)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("candidates = %v, want %v", got, tc.want)
			}
			if calls := source.summaryCalls.Load(); calls != tc.wantCalls {
				t.Errorf("GetSeriesSummary calls = %d, want %d", calls, tc.wantCalls)
			}
			if len(tc.want) == 0 {
				body, err := json.Marshal(out)
				if err != nil {
					t.Fatalf("Marshal: %v", err)
				}
				if string(body) != `{"candidates":[]}` {
					t.Errorf("body = %s, want an empty candidates array", body)
				}
			}
		})
	}
}

// stalledSource blocks each detail fetch until its context ends.
type stalledSource struct {
	lookupSource
	entered  chan struct{}
	returned atomic.Int32
}

func (s *stalledSource) GetSeriesSummary(ctx context.Context, _ string) (provider.SeriesSummary, error) {
	s.entered <- struct{}{}
	<-ctx.Done()
	s.returned.Add(1)
	return provider.SeriesSummary{}, ctx.Err()
}

func TestResolveKeepsCandidatesWhenCancelledDuringLookup(t *testing.T) {
	source := &stalledSource{lookupSource: lookupSource{ids: []string{"1", "2"}}, entered: make(chan struct{}, 2)}
	deps := workflow.Deps{
		Provider: workflow.NewProviderFactory(func() (provider.Source, error) { return source, nil }),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-source.entered
		<-source.entered
		cancel()
	}()

	done := make(chan struct{})
	var candidates int
	var err error
	go func() {
		defer close(done)
		out, resolveErr := workflow.Resolve(ctx, deps, workflow.ResolveInput{Terms: []string{"query"}})
		candidates, err = len(out.Candidates), resolveErr
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Resolve did not return after its context was cancelled")
	}
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if candidates != 2 {
		t.Errorf("candidates = %d, want 2", candidates)
	}
	if got := source.returned.Load(); got != 2 {
		t.Errorf("finished lookups = %d, want 2", got)
	}
}

// TestResolveBoundsLookupPhase runs in virtual time. A stalled lookup takes
// 30 s, as long as the default TVDB HTTP client allows.
func TestResolveBoundsLookupPhase(t *testing.T) {
	const stall = 30 * time.Second
	mixed := &lookupSource{
		ids:    []string{"live", "failed", "deleted"},
		errs:   map[string]error{"failed": provider.ErrUnavailable, "deleted": provider.ErrNotFound},
		delays: map[string]time.Duration{"deleted": time.Second},
	}
	mixedWant := []string{"tvdb:live [Anime]", "tvdb:failed []"}
	// More than one batch of workers, in descending order.
	for i := 30; i > 20; i-- {
		id := fmt.Sprintf("stalled%d", i)
		mixed.ids = append(mixed.ids, id)
		mixed.delays[id] = stall
		mixedWant = append(mixedWant, "tvdb:"+id+" []")
	}
	lone := func() *lookupSource {
		return &lookupSource{ids: []string{"1"}, delays: map[string]time.Duration{"1": stall}}
	}

	for _, tc := range []struct {
		name          string
		source        *lookupSource
		callerTimeout time.Duration
		want          []string
		wantElapsed   time.Duration
	}{
		{"lone stalled", lone(), time.Minute, []string{"tvdb:1 []"}, 10 * time.Second},
		{"shorter caller deadline", lone(), 3 * time.Second, []string{"tvdb:1 []"}, 3 * time.Second},
		{"mixed", mixed, time.Minute, mixedWant, 10 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				deps := workflow.Deps{
					Provider: workflow.NewProviderFactory(func() (provider.Source, error) { return tc.source, nil }),
				}
				ctx, cancel := context.WithTimeout(t.Context(), tc.callerTimeout)
				defer cancel()
				start := time.Now()
				out, err := workflow.Resolve(ctx, deps, workflow.ResolveInput{Terms: []string{"query"}})
				if err != nil {
					t.Fatalf("Resolve: %v", err)
				}
				if elapsed := time.Since(start); elapsed != tc.wantElapsed {
					t.Errorf("elapsed = %s, want %s", elapsed, tc.wantElapsed)
				}
				var got []string
				for _, c := range out.Candidates {
					got = append(got, fmt.Sprintf("%s %v", c.Ref, c.Genres))
				}
				if !slices.Equal(got, tc.want) {
					t.Errorf("candidates = %v, want %v", got, tc.want)
				}
			})
		})
	}
}
