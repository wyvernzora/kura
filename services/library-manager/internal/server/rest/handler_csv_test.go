package rest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"cloud.google.com/go/civil"

	"github.com/wyvernzora/kura/services/library-manager/internal/coord"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/media"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/refs"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/series"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/paths"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/seriesfile"
	"github.com/wyvernzora/kura/services/library-manager/pkg/api"
)

// seedSeries persists model the way a workflow would: series.json first, then
// the index snapshot.
func seedSeries(t *testing.T, srv *Server, model *series.Series) {
	t.Helper()
	if err := seriesfile.SaveCAS(srv.deps.Workflow.LibRoot, model, coord.NewMutator("seed")); err != nil {
		t.Fatalf("SaveCAS: %v", err)
	}
	if err := srv.deps.Workflow.Index.SaveModel(context.Background(), model, coord.NewMutator("seed")); err != nil {
		t.Fatalf("SaveModel: %v", err)
	}
}

func mustSeriesRef(t *testing.T, name string) refs.Series {
	t.Helper()
	ref, err := refs.ParseSeries(name)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func mustEpisodeRef(t *testing.T, marker string) refs.Episode {
	t.Helper()
	ref, err := refs.ParseEpisodeMarker(marker)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func mustResolution(t *testing.T, raw string) media.Resolution {
	t.Helper()
	resolution, err := media.ParseResolution(raw)
	if err != nil {
		t.Fatal(err)
	}
	return resolution
}

// seedCSVSeries writes one incomplete series whose episodes differ on every
// show filter axis, and one complete series for the list filter.
func seedCSVSeries(t *testing.T, srv *Server) {
	t.Helper()
	aired := civil.Date{Year: 2020, Month: time.January, Day: 1}
	record := func(ref refs.Series, file string, source media.Source, resolution string) *media.Record {
		return &media.Record{
			Path:       filepath.Join(paths.SeriesDir(srv.deps.Workflow.LibRoot, ref), "Season 1", file),
			Source:     source,
			Resolution: mustResolution(t, resolution),
			Size:       1,
			MTime:      time.Unix(1, 0).UTC(),
		}
	}
	mixed := mustSeriesRef(t, "Mixed")
	seedSeries(t, srv, &series.Series{
		Ref:      mixed,
		Metadata: "tvdb:1",
		Episodes: map[refs.Episode]series.Episode{
			mustEpisodeRef(t, "S01E01"): {AirDate: aired, Active: record(mixed, "1.mkv", media.SourceWebRip, "1920x1080")},
			mustEpisodeRef(t, "S01E02"): {AirDate: aired, Active: record(mixed, "2.mkv", media.SourceBluRay, "1280x720")},
			mustEpisodeRef(t, "S01E03"): {AirDate: aired, Active: record(mixed, "3.mkv", media.SourceHDTV, "854x480")},
			mustEpisodeRef(t, "S01E04"): {AirDate: aired},
			mustEpisodeRef(t, "S01E05"): {AirDate: civil.Date{Year: 2099, Month: time.January, Day: 1}},
		},
	})
	done := mustSeriesRef(t, "Done")
	seedSeries(t, srv, &series.Series{
		Ref:      done,
		Metadata: "tvdb:2",
		Episodes: map[refs.Episode]series.Episode{
			mustEpisodeRef(t, "S01E01"): {AirDate: aired, Active: record(done, "1.mkv", media.SourceWebRip, "1920x1080")},
		},
	})
}

func TestHandleShow_FiltersAcceptCommaSeparatedValues(t *testing.T) {
	srv := newTestServer(t)
	seedCSVSeries(t, srv)
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"status=missing,pending&status=present", []string{"S01E0001", "S01E0002", "S01E0003", "S01E0004", "S01E0005"}},
		{"source=WebRip,BluRay&source=HDTV", []string{"S01E0001", "S01E0002", "S01E0003"}},
		{"resolution=1080p,720p&resolution=480p", []string{"S01E0001", "S01E0002", "S01E0003"}},
		{"status=", nil},
		{"source=WebRip,%20BluRay", []string{"S01E0001"}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/library/v1/series/tvdb:1?"+tc.query, http.NoBody))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
			}
			var show api.Show
			if err := json.Unmarshal(rec.Body.Bytes(), &show); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, season := range show.Seasons {
				for _, episode := range season.Episodes {
					got = append(got, episode.Episode.String())
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("episodes = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestHandleList_StatusAcceptsCommaSeparatedValues(t *testing.T) {
	srv := newTestServer(t)
	seedCSVSeries(t, srv)
	for _, tc := range []struct {
		query string
		code  int
		want  []string
	}{
		{"status=error,untracked&status=complete", http.StatusOK, []string{"tvdb:2"}},
		{"status=complete,bogus", http.StatusBadRequest, nil},
		{"status=complete,", http.StatusBadRequest, nil},
		{"status=", http.StatusBadRequest, nil},
	} {
		t.Run(tc.query, func(t *testing.T) {
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/library/v1/series?"+tc.query, http.NoBody))
			if rec.Code != tc.code {
				t.Fatalf("status = %d, want %d, body=%s", rec.Code, tc.code, rec.Body.String())
			}
			var list api.ListResult
			if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, row := range list.Items {
				got = append(got, row.Ref.String())
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("rows = %v, want %v", got, tc.want)
			}
		})
	}
}
