package jobs_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wyvernzora/kura/services/library-manager/internal/domain/refs"
	"github.com/wyvernzora/kura/services/library-manager/internal/jobs"
	"github.com/wyvernzora/kura/services/library-manager/internal/progress"
)

func mustSeries(t *testing.T, name string) refs.Series {
	t.Helper()
	s, err := refs.ParseSeries(name)
	if err != nil {
		t.Fatalf("ParseSeries(%q): %v", name, err)
	}
	return s
}

func newTestRegistry(t *testing.T, cfg jobs.Config) *jobs.Registry {
	t.Helper()
	r := jobs.NewRegistry(context.Background(), cfg, nil)
	t.Cleanup(func() { r.Shutdown(2 * time.Second) })
	return r
}

func TestSubmit_NewJobIsTrackedAndStartsRunning(t *testing.T) {
	r := newTestRegistry(t, jobs.Config{})
	started := make(chan struct{})
	finish := make(chan struct{})
	j := jobs.Submit(r, context.Background(), jobs.KindScan, mustSeries(t, "show-a"), nil, func(ctx context.Context) (int, error) {
		close(started)
		<-finish
		return 42, nil
	})
	<-started
	if !j.IsTracked() {
		t.Fatalf("Submit job must be tracked")
	}
	if j.ID() == "" {
		t.Fatalf("Submit job must have non-empty ID")
	}
	if j.Kind() != "scan" {
		t.Fatalf("Submit job Kind = %q, want %q", j.Kind(), "scan")
	}
	if j.Series() != mustSeries(t, "show-a") {
		t.Fatalf("Submit job Series = %q, want %q", j.Series(), "show-a")
	}
	if got := j.State(); got != jobs.StatusRunning {
		t.Fatalf("State = %v, want Running", got)
	}
	close(finish)
	v, err := j.Wait(context.Background())
	if err != nil {
		t.Fatalf("Wait err = %v", err)
	}
	if v != 42 {
		t.Fatalf("Wait value = %d, want 42", v)
	}
	if got := j.State(); got != jobs.StatusSucceeded {
		t.Fatalf("post-Wait state = %v, want Succeeded", got)
	}
}

func TestSubmit_FailedTerminalCarriesError(t *testing.T) {
	r := newTestRegistry(t, jobs.Config{})
	want := errors.New("boom")
	j := jobs.Submit(r, context.Background(), jobs.KindScan, mustSeries(t, "show-b"), nil, func(ctx context.Context) (int, error) {
		return 0, want
	})
	_, err := j.Wait(context.Background())
	if !errors.Is(err, want) {
		t.Fatalf("Wait err = %v, want %v", err, want)
	}
	if got := j.State(); got != jobs.StatusFailed {
		t.Fatalf("State = %v, want Failed", got)
	}
}

func TestSubmit_SameKindDeDupesReturnsExistingJob(t *testing.T) {
	r := newTestRegistry(t, jobs.Config{})
	finish := make(chan struct{})
	var spawned int32
	first := jobs.Submit(r, context.Background(), jobs.KindScan, mustSeries(t, "show-c"), nil, func(ctx context.Context) (int, error) {
		atomic.AddInt32(&spawned, 1)
		<-finish
		return 7, nil
	})
	second := jobs.Submit(r, context.Background(), jobs.KindScan, mustSeries(t, "show-c"), nil, func(ctx context.Context) (int, error) {
		atomic.AddInt32(&spawned, 1)
		return 99, nil
	})
	if first != second {
		t.Fatalf("expected pointer equality on dedupe; first=%p second=%p", first, second)
	}
	close(finish)
	v, err := first.Wait(context.Background())
	if err != nil {
		t.Fatalf("Wait err = %v", err)
	}
	if v != 7 {
		t.Fatalf("Wait value = %d, want 7 (first goroutine's value)", v)
	}
	if n := atomic.LoadInt32(&spawned); n != 1 {
		t.Fatalf("expected exactly one goroutine to spawn; got %d", n)
	}
}

func TestSubmit_DifferentInputReturnsBusyAndNeverRuns(t *testing.T) {
	type input struct{ Items []string }
	r := newTestRegistry(t, jobs.Config{})
	finish := make(chan struct{})
	first := jobs.Submit(r, context.Background(), jobs.KindStage, mustSeries(t, "show-c2"), input{Items: []string{"a"}}, func(ctx context.Context) (int, error) {
		<-finish
		return 7, nil
	})
	second := jobs.Submit(r, context.Background(), jobs.KindStage, mustSeries(t, "show-c2"), input{Items: []string{"b"}}, func(ctx context.Context) (int, error) {
		t.Error("rejected submission must not run")
		return 0, nil
	})
	close(finish)
	if second.IsTracked() {
		t.Error("rejected submission must return an untracked job")
	}
	_, err := second.Wait(context.Background())
	var busy *jobs.JobBusyError
	if !errors.As(err, &busy) {
		t.Fatalf("Wait err = %v, want *JobBusyError", err)
	}
	if busy.Existing.JobID != first.ID() || busy.Existing.Kind != jobs.KindStage {
		t.Fatalf("BusyError.Existing = %+v, want stage job %s", busy.Existing, first.ID())
	}
	// Shutdown waits for every spawned goroutine, so a wrongly started
	// job would have reported itself by now.
	if stuck := r.Shutdown(2 * time.Second); stuck != 0 {
		t.Fatalf("stuck jobs = %d", stuck)
	}
}

func TestSubmit_CrossKindReturnsBusyFailed(t *testing.T) {
	r := newTestRegistry(t, jobs.Config{})
	finish := make(chan struct{})
	first := jobs.Submit(r, context.Background(), jobs.KindScan, mustSeries(t, "show-d"), nil, func(ctx context.Context) (int, error) {
		<-finish
		return 1, nil
	})
	second := jobs.Submit(r, context.Background(), jobs.KindReconcileApply, mustSeries(t, "show-d"), nil, func(ctx context.Context) (int, error) {
		t.Fatal("cross-kind submission must not spawn a goroutine")
		return 0, nil
	})
	if second.IsTracked() {
		t.Fatalf("cross-kind submission must return untracked Failed job")
	}
	_, err := second.Wait(context.Background())
	var busy *jobs.JobBusyError
	if !errors.As(err, &busy) {
		t.Fatalf("Wait err = %v, want *JobBusyError", err)
	}
	if busy.Existing.Kind != jobs.KindScan {
		t.Fatalf("BusyError.Existing.Kind = %q, want %q", busy.Existing.Kind, jobs.KindScan)
	}
	if busy.Existing.JobID != first.ID() {
		t.Fatalf("BusyError.Existing.JobID = %q, want %q", busy.Existing.JobID, first.ID())
	}
	close(finish)
	first.Wait(context.Background())
}

func TestSubmit_AfterTerminalAllowsResubmission(t *testing.T) {
	r := newTestRegistry(t, jobs.Config{})
	first := jobs.Submit(r, context.Background(), jobs.KindScan, mustSeries(t, "show-e"), nil, func(ctx context.Context) (int, error) {
		return 1, nil
	})
	first.Wait(context.Background())
	// First terminal; bySeries entry should be cleared. Second submission spawns fresh.
	second := jobs.Submit(r, context.Background(), jobs.KindScan, mustSeries(t, "show-e"), nil, func(ctx context.Context) (int, error) {
		return 2, nil
	})
	if first.ID() == second.ID() {
		t.Fatalf("expected fresh ID after first terminal; got same %q", first.ID())
	}
	v, err := second.Wait(context.Background())
	if err != nil || v != 2 {
		t.Fatalf("second.Wait = (%d, %v); want (2, nil)", v, err)
	}
}

func TestSubmit_TimeoutTerminatesWithJobTimeoutError(t *testing.T) {
	r := newTestRegistry(t, jobs.Config{JobTimeout: 50 * time.Millisecond})
	j := jobs.Submit(r, context.Background(), jobs.KindScan, mustSeries(t, "show-f"), nil, func(ctx context.Context) (int, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	})
	_, err := j.Wait(context.Background())
	var timeout *jobs.JobTimeoutError
	if !errors.As(err, &timeout) {
		t.Fatalf("Wait err = %v, want *JobTimeoutError", err)
	}
	if timeout.JobKind != jobs.KindScan {
		t.Fatalf("Timeout.JobKind = %q, want %q", timeout.JobKind, jobs.KindScan)
	}
	if timeout.Elapsed < 40*time.Millisecond {
		t.Fatalf("Timeout.Elapsed = %v, want >= 40ms", timeout.Elapsed)
	}
}

func TestSubmit_ProgressCapturedOnJob(t *testing.T) {
	r := newTestRegistry(t, jobs.Config{})
	j := jobs.Submit(r, context.Background(), jobs.KindScan, mustSeries(t, "show-g"), nil, func(ctx context.Context) (int, error) {
		progress.Update(ctx, "scan", "midway", 5, 10)
		return 1, nil
	})
	j.Wait(context.Background())

	got := j.LatestProgress()
	if got == nil {
		t.Fatalf("Job.LatestProgress() == nil; want captured event")
	}
	if got.Stage != "scan" || got.Current != 5 || got.Total != 10 {
		t.Fatalf("Job.LatestProgress() = %+v; want stage=scan current=5 total=10", got)
	}

	view, err := r.Get(j.ID())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	vGot := view.Progress()
	if vGot == nil || vGot.Stage != "scan" || vGot.Current != 5 {
		t.Fatalf("UntypedJob.Progress() = %+v; want captured event", vGot)
	}
}

func TestSubmit_ProgressForwardedToCallerReporter(t *testing.T) {
	// Capture + relay contract: a reporter installed on the *caller's*
	// ctx (the one passed to Submit) receives every job-goroutine
	// emission, alongside the per-job capture for polling. The
	// registry's parent ctx is independent — Shutdown lifecycle, not a
	// reporter source.
	r := jobs.NewRegistry(context.Background(), jobs.Config{}, nil)
	t.Cleanup(func() { r.Shutdown(2 * time.Second) })

	var seen int32
	callerCtx := progress.With(context.Background(), func(_ context.Context, _ progress.Event) {
		atomic.AddInt32(&seen, 1)
	})

	j := jobs.Submit(r, callerCtx, jobs.KindScan, mustSeries(t, "show-i"), nil, func(ctx context.Context) (int, error) {
		progress.Update(ctx, "scan", "midway", 1, 1)
		return 0, nil
	})
	j.Wait(context.Background())

	if got := atomic.LoadInt32(&seen); got == 0 {
		t.Fatal("caller reporter saw 0 events; relay should forward job-goroutine emissions")
	}
}

func TestSubmit_NoCallerReporter_NoForwarding(t *testing.T) {
	// Negative: a Submit with a bare context.Background() callerCtx
	// must not forward to any reporter. Registry parent reporter (if
	// any) is intentionally ignored after the per-call refactor.
	var registryReporterFired int32
	registryParent := progress.With(context.Background(), func(_ context.Context, _ progress.Event) {
		atomic.AddInt32(&registryReporterFired, 1)
	})
	r := jobs.NewRegistry(registryParent, jobs.Config{}, nil)
	t.Cleanup(func() { r.Shutdown(2 * time.Second) })

	j := jobs.Submit(r, context.Background(), jobs.KindScan, mustSeries(t, "show-i2"), nil, func(ctx context.Context) (int, error) {
		progress.Update(ctx, "scan", "midway", 1, 1)
		return 0, nil
	})
	j.Wait(context.Background())

	if got := atomic.LoadInt32(&registryReporterFired); got != 0 {
		t.Fatalf("registry-parent reporter fired %d times; should be ignored under per-caller contract", got)
	}
}

func TestShutdown_CancelsInFlightJobs(t *testing.T) {
	r := jobs.NewRegistry(context.Background(), jobs.Config{}, nil)
	started := make(chan struct{})
	done := make(chan struct{})
	jobs.Submit(r, context.Background(), jobs.KindScan, mustSeries(t, "show-h"), nil, func(ctx context.Context) (int, error) {
		close(started)
		<-ctx.Done()
		close(done)
		return 0, ctx.Err()
	})
	<-started
	stuck := r.Shutdown(2 * time.Second)
	if stuck != 0 {
		t.Fatalf("Shutdown reported %d stuck jobs; want 0", stuck)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatalf("goroutine did not observe cancel")
	}
}
