package workflow_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/wyvernzora/kura/services/library-manager/internal/domain/selector"
	"github.com/wyvernzora/kura/services/library-manager/internal/jobs"
	"github.com/wyvernzora/kura/services/library-manager/internal/provider"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/seriesfile"
	"github.com/wyvernzora/kura/services/library-manager/internal/workflow"
)

// TestScan_AlwaysReturnsTrackedJob is the per-workflow IsTracked
// invariant test. Long workflows MUST always go through jobs.Submit;
// any code path that returns a pre-resolved Job from Scan is a bug
// per design/async-job.md § 11.10. The MCP long-tool handler relies
// on this invariant to construct a JobHandle unconditionally.
func TestScan_AlwaysReturnsTrackedJob(t *testing.T) {
	deps, ref := seedSeries(t)
	deps.Jobs = jobs.NewRegistry(context.Background(), jobs.Config{}, nil)
	t.Cleanup(func() { deps.Jobs.Shutdown(0) })

	j := workflow.Scan(context.Background(), deps, workflow.ScanInput{Ref: ref})
	if !j.IsTracked() {
		t.Fatalf("Scan must always return a tracked job; got IsTracked=false")
	}
	if j.ID() == "" {
		t.Fatalf("tracked job must have non-empty ID")
	}
	if j.Kind() != string(jobs.KindScan) {
		t.Fatalf("Job.Kind = %q, want %q", j.Kind(), jobs.KindScan)
	}
	// Don't Wait — fn would call deps.Provider() which is nil. The
	// invariant is about Submit being called regardless of input
	// validity.
}

// A subtitle staged as trash must not become a companion of the episode beside
// it: the apply would move it away and leave a record of a missing file.
func TestScan_SkipsCompanionStagedAsTrash(t *testing.T) {
	f := newApplyFixture(t)
	f.deps.Provider = func() (provider.Source, error) { return stubSource{}, nil }
	f.installE1()
	stem := filepath.Join("Season 1", "Show A - S01E01 (WebRip UnknownResolution)")
	for _, lang := range []string{"de", "en", "fr"} {
		if err := os.WriteFile(filepath.Join(f.series, stem+"."+lang+".srt"), []byte(lang), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.stage(workflow.StageInput{Trash: []workflow.TrashStageItem{{
		Path:       selector.Path{Scheme: selector.Series, Relative: filepath.ToSlash(stem) + ".en.srt"},
		Companions: []selector.Path{{Scheme: selector.Series, Relative: filepath.ToSlash(stem) + ".fr.srt"}},
	}}})

	if _, err := workflow.Scan(context.Background(), f.deps, workflow.ScanInput{Ref: f.ref}).Wait(context.Background()); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	model, err := seriesfile.Load(f.deps.LibRoot, f.ref)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range model.Episodes[f.e1].Active.Companions {
		got = append(got, filepath.Base(c.Path))
	}
	want := []string{filepath.Base(stem) + ".de.srt", filepath.Base(stem) + ".srt"}
	if !slices.Equal(got, want) {
		t.Fatalf("companions = %q, want %q", got, want)
	}
}
