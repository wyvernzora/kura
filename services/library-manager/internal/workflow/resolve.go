package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/wyvernzora/kura/services/library-manager/internal/domain/selector"
	"github.com/wyvernzora/kura/services/library-manager/internal/progress"
	"github.com/wyvernzora/kura/services/library-manager/internal/provider"
	"github.com/wyvernzora/kura/services/library-manager/internal/resolve"
	"github.com/wyvernzora/kura/services/library-manager/pkg/api"
)

// ResolveInput parameters for the Resolve workflow.
type ResolveInput struct {
	Terms []string
}

// Resolve runs the configured strategy chain against in.Terms and returns
// the candidate set. The workflow does not auto-pick, prompt, or error on
// ambiguity; callers inspect the candidate-list cardinality and decide.
//
// Provider-needing: invokes deps.Provider() lazily.
func Resolve(ctx context.Context, deps Deps, in ResolveInput) (api.Resolution, error) {
	progress.Start(ctx, "resolve", fmt.Sprintf("Resolving %s", strings.Join(in.Terms, " ")), 0)
	source, err := deps.Provider()
	if err != nil {
		progress.Failure(ctx, "resolve", "Failed to resolve series", 0, 0)
		return api.Resolution{}, err
	}
	resolver := resolve.New(
		resolve.NewMetadataIDStrategy(source),
		resolve.NewTextSearchStrategy(source),
	)
	res, err := resolver.Resolve(ctx, selector.ParseSelector(in.Terms))
	if err != nil {
		progress.Failure(ctx, "resolve", "Failed to resolve series", 0, 0)
		return api.Resolution{}, err
	}
	// TVDB search still returns series that TVDB has deleted, and lacks
	// genres. A parallel detail fetch finds the deleted ones and lets the
	// agent tell an anime adaptation from a live-action one. An exact ref
	// skips it: the resolver has already fetched that record.
	var enriched map[string]enrichment
	if !res.Authoritative {
		enriched = enrichCandidates(ctx, source, res.Results)
	}

	out := api.Resolution{
		Candidates: make([]api.Candidate, 0, len(res.Results)),
	}
	for _, r := range res.Results {
		genres := r.Summary.Genres
		// Poster comes from the search response (reliable, one request);
		// the enrichment fetch only supplies genres and a poster
		// fallback for the rare record with no search image.
		poster := r.Summary.Poster
		if got, ok := enriched[r.Summary.MetadataRef.String()]; ok {
			if got.missing {
				continue
			}
			genres = got.genres
			if poster.URL == "" {
				poster = provider.Artwork{URL: got.posterURL, ThumbnailURL: got.posterThumb}
			}
		}
		out.Candidates = append(out.Candidates, candidateFrom(r, genres, poster))
	}
	progress.Success(ctx, "resolve", "Resolved series", len(out.Candidates))
	return out, nil
}

// enrichment holds the per-candidate facts pulled from a detail fetch
// that the lightweight search result lacks.
type enrichment struct {
	missing     bool // the provider confirmed that the series is gone
	genres      []string
	posterURL   string
	posterThumb string
}

// candidateFrom builds a api.Candidate from a resolve.Result plus
// the resolved genres and poster.
func candidateFrom(r resolve.Result, genres []string, poster provider.Artwork) api.Candidate {
	evidence := make([]api.Evidence, 0, len(r.Evidence))
	for _, ev := range r.Evidence {
		evidence = append(evidence, api.Evidence{
			Term:        ev.Term,
			Rank:        ev.Rank,
			MatchSource: ev.MatchSource,
			Annotations: ev.Annotations,
		})
	}
	return api.Candidate{
		Ref:                r.Summary.MetadataRef,
		PreferredTitle:     r.Summary.PreferredTitle.String(),
		CanonicalTitle:     r.Summary.CanonicalTitle.String(),
		Year:               r.Summary.Year,
		FirstAired:         r.Summary.FirstAired,
		OriginalLanguage:   r.Summary.OriginalLanguage,
		OriginalCountry:    r.Summary.OriginalCountry,
		Genres:             append([]string(nil), genres...),
		PosterURL:          poster.URL,
		PosterThumbnailURL: poster.ThumbnailURL,
		Evidence:           evidence,
	}
}

// lookupBudget bounds all detail lookups of one Resolve together. It is a
// policy choice that leaves room below the gateway's 30 s request limit, not
// a measured latency.
const lookupBudget = 10 * time.Second

// enrichCandidates pulls per-candidate genres and poster art in parallel
// via source.GetSeriesSummary — one upstream request per candidate, not
// the full episode spine. ErrNotFound marks the candidate as missing. Any
// other failure, and a lookup that lookupBudget cuts off, falls back to no
// enrichment (best-effort, never breaks the resolve).
func enrichCandidates(ctx context.Context, source provider.Source, results []resolve.Result) map[string]enrichment {
	out := make(map[string]enrichment, len(results))
	var mu sync.Mutex
	ctx, cancel := context.WithTimeout(ctx, lookupBudget)
	defer cancel()
	var g errgroup.Group
	g.SetLimit(8)
	for _, r := range results {
		ref := r.Summary.MetadataRef
		g.Go(func() error {
			summary, err := source.GetSeriesSummary(ctx, ref.ID())
			missing := errors.Is(err, provider.ErrNotFound)
			if err != nil && !missing {
				return nil
			}
			mu.Lock()
			out[ref.String()] = enrichment{
				missing:     missing,
				genres:      append([]string(nil), summary.Genres...),
				posterURL:   summary.Poster.URL,
				posterThumb: summary.Poster.ThumbnailURL,
			}
			mu.Unlock()
			return nil
		})
	}
	_ = g.Wait()
	return out
}
