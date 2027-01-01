package api

import (
	"github.com/wyvernzora/kura/services/library-manager/internal/coord"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/refs"
)

// ReconcileApply is workflow.ApplyReconcile's response. Populated on
// both success and failure: AppliedSteps + AppliedStepIDs reflect what
// the apply actually moved (may be < TotalSteps on partial failure),
// FailedStep is non-nil when a per-step execution failure aborted the
// run. Pre-flight failures (snapshot stale, claim contention) leave
// FailedStep nil — those did not touch any step.
//
// On partial failure, series.json reflects the pre-apply model — staged
// records remain staged, active records remain active, no trash drain.
// Operator's recovery path is `kura reconcile recover` + `kura scan`.
type ReconcileApply struct {
	Series         refs.Series          `json:"series"`
	AppliedSteps   int                  `json:"appliedSteps"`
	TotalSteps     int                  `json:"totalSteps"`
	AppliedStepIDs []string             `json:"appliedStepIds,omitempty"`
	FailedStep     *FailedReconcileStep `json:"failedStep,omitempty"`
}

// FailedReconcileStep names the step whose execution failed during
// apply. Path / From / To are scheme-tagged selectors
// (`series:<rel>` for in-library moves, `inbox:<rel>` for inbox
// sources).
type FailedReconcileStep struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	OwnerKind  string `json:"ownerKind"`
	From       string `json:"from,omitempty"`
	To         string `json:"to,omitempty"`
	Path       string `json:"path,omitempty"`
	ErrMessage string `json:"error"`
}

// RecoverReconcile is workflow.RecoverReconcile's response. Cleared is
// true when an in_progress claim was actually removed; PriorHolder
// identifies who was holding it.
type RecoverReconcile struct {
	Directory   refs.Series   `json:"directory"`
	Cleared     bool          `json:"cleared"`
	PriorHolder *coord.Holder `json:"priorHolder,omitempty"`
}
