package jobs

import (
	"fmt"
	"time"

	"github.com/wyvernzora/kura/services/library-manager/internal/domain/refs"
)

// JobKind labels what a job is doing. Each kind binds to one workflow
// result type T; the binding is enforced by convention and tested via
// per-workflow IsTracked-invariant tests.
type JobKind string

const (
	KindScan           JobKind = "scan"
	KindScanAll        JobKind = "scan_all"
	KindStage          JobKind = "stage"
	KindReconcileApply JobKind = "reconcile_apply"
	KindReindex        JobKind = "reindex"
)

// JobNotFoundError indicates a Get lookup hit no entry. Either the ID
// was never valid or its terminal state was evicted past retention.
type JobNotFoundError struct {
	JobID string
}

func (e *JobNotFoundError) Error() string {
	return fmt.Sprintf("job not found: %s", e.JobID)
}

// JobTimeoutError indicates the configured per-job deadline fired
// before the workflow returned.
type JobTimeoutError struct {
	JobID   string
	JobKind JobKind
	Elapsed time.Duration
}

func (e *JobTimeoutError) Error() string {
	return fmt.Sprintf("job %s (%s) timed out after %s", e.JobID, e.JobKind, e.Elapsed)
}

// JobBusyError indicates a submission was rejected because a job of a
// different kind, or of the same kind with different input, is already
// running for the same series. A zero Series means the library as a whole.
// Existing carries the running job's identity so the caller can
// surface it.
type JobBusyError struct {
	Series   refs.Series
	Existing BusyHandle
}

// BusyHandle is a slim view of an existing tracked job, attached to
// JobBusyError so callers can surface the live job to clients.
type BusyHandle struct {
	JobID     string
	Kind      JobKind
	Series    refs.Series
	StartedAt time.Time
}

func (e *JobBusyError) Error() string {
	scope := "library"
	if !e.Series.IsZero() {
		scope = "series " + e.Series.String()
	}
	return fmt.Sprintf("%s busy: %s job %s already running", scope, e.Existing.Kind, e.Existing.JobID)
}
