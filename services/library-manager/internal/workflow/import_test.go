package workflow_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/wyvernzora/kura/services/library-manager/internal/coord"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/refs"
	"github.com/wyvernzora/kura/services/library-manager/internal/provider"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/indexfile"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/paths"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/seriesfile"
	"github.com/wyvernzora/kura/services/library-manager/internal/workflow"
)

// fetchedSource reports each completed metadata fetch.
type fetchedSource struct {
	stubSource
	fetched func()
}

func (s fetchedSource) GetSeries(context.Context, string, string) (provider.Series, error) {
	s.fetched()
	return provider.Series{}, nil
}

func readSeriesFile(t *testing.T, deps workflow.Deps, ref refs.Series) []byte {
	t.Helper()
	data, err := os.ReadFile(paths.SeriesMetadata(deps.LibRoot, ref))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestImportForceRefusesWhileAClaimIsHeld(t *testing.T) {
	deps, ref := seedSeries(t)
	model, err := seriesfile.Load(deps.LibRoot, ref)
	if err != nil {
		t.Fatal(err)
	}
	holder := coord.NewHolder("reconcile_apply", "token")
	holder.Started = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	model.InProgress = &holder
	if err := seriesfile.SaveCAS(deps.LibRoot, model, coord.NewMutator("test")); err != nil {
		t.Fatal(err)
	}
	deps.Index = indexfile.New(deps.LibRoot, indexfile.Config{BuildOptions: indexfile.DefaultBuildOptions()})
	deps.Provider = func() (provider.Source, error) { return stubSource{}, nil }
	before := readSeriesFile(t, deps, ref)

	_, err = workflow.Import(context.Background(), deps, workflow.ImportInput{Metadata: "stub:42", Ref: ref, Force: true})
	busy, ok := errors.AsType[*coord.BusyError](err)
	if !ok || busy.Holder != holder || busy.Scope != coord.SeriesScope(ref) {
		t.Errorf("err = %v, want busy with the holder of the claim", err)
	}
	if !bytes.Equal(readSeriesFile(t, deps, ref), before) {
		t.Error("series.json was changed")
	}

	// In a corrupt file the claim blocks nothing.
	if err := os.WriteFile(paths.SeriesMetadata(deps.LibRoot, ref), before[:len(before)-3], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := workflow.Import(context.Background(), deps, workflow.ImportInput{Metadata: "stub:42", Ref: ref, Force: true}); err != nil {
		t.Errorf("import over a corrupt file: %v", err)
	}
}

// The import runs inside the lock of another workflow, and is cancelled once
// its fetch is done: it must have fetched without the lock, and must not write
// without it.
func TestImportWaitsForTheSeriesLockAfterTheFetch(t *testing.T) {
	deps, ref := seedSeries(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	deps.Index = indexfile.New(deps.LibRoot, indexfile.Config{BuildOptions: indexfile.DefaultBuildOptions()})
	deps.Provider = func() (provider.Source, error) { return fetchedSource{fetched: cancel}, nil }
	before := readSeriesFile(t, deps, ref)

	// The limit only ends a run that waits for the lock before it fetches.
	limit := time.AfterFunc(10*time.Second, func() {
		t.Error("import did not fetch while the series was locked")
		cancel()
	})
	defer limit.Stop()
	err := deps.Coordinator.WithSeries(context.Background(), ref, func() error {
		_, err := workflow.Import(ctx, deps, workflow.ImportInput{Metadata: "stub:42", Ref: ref, Force: true})
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the cancelled wait for the lock", err)
	}
	if !bytes.Equal(readSeriesFile(t, deps, ref), before) {
		t.Error("series.json was changed without the series lock")
	}
}
