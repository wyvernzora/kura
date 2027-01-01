package rest

import (
	"context"
	"net/http"

	"github.com/wyvernzora/kura/services/library-manager/internal/jobs"
	"github.com/wyvernzora/kura/services/library-manager/internal/workflow"
	"github.com/wyvernzora/kura/services/library-manager/pkg/api"
)

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	ref, err := s.resolveRefPath(r.PathValue("ref"))
	if err != nil {
		writeError(w, err)
		return
	}
	var req api.ScanRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, err)
		return
	}
	job := workflow.Scan(r.Context(), s.deps.Workflow, workflow.ScanInput{
		Ref:          ref,
		Refresh:      req.Refresh,
		MetadataOnly: req.MetadataOnly,
		Ordering:     req.Ordering,
	})
	writeSubmission(w, job)
}

func (s *Server) handleApply(w http.ResponseWriter, r *http.Request) {
	ref, err := s.resolveRefPath(r.PathValue("ref"))
	if err != nil {
		writeError(w, err)
		return
	}
	var req api.ApplyRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.Token == "" {
		writeError(w, &validationError{msg: "token is required"})
		return
	}
	job := workflow.ApplyReconcile(r.Context(), s.deps.Workflow, workflow.ApplyReconcileInput{
		Ref:   ref,
		Token: req.Token,
	})
	writeSubmission(w, job)
}

func (s *Server) handleStage(w http.ResponseWriter, r *http.Request) {
	ref, err := s.resolveRefPath(r.PathValue("ref"))
	if err != nil {
		writeError(w, err)
		return
	}
	var req api.StageRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeError(w, err)
		return
	}
	in, err := workflow.BuildStageInput(req)
	if err != nil {
		writeError(w, &validationError{msg: err.Error()})
		return
	}
	in.Ref = ref
	job := workflow.Stage(r.Context(), s.deps.Workflow, in)
	writeSubmission(w, job)
}

// writeSubmission answers every async submission. A tracked job gets the
// 202-Accepted response with status + stream URL pointers so the client
// can pick its preferred mode. An untracked job never started, so its
// error (409 busy when another job is in the way) is the response.
func writeSubmission[T any](w http.ResponseWriter, job *jobs.Job[T]) {
	if !job.IsTracked() {
		// Already terminal. The request context must not decide here: once it
		// is cancelled, Wait may return its error instead of the job's.
		_, err := job.Wait(context.Background())
		writeError(w, err)
		return
	}
	id := job.ID()
	w.Header().Set(headerJobID, id)
	writeJSON(w, http.StatusAccepted, api.JobAccepted{
		JobID:       id,
		Kind:        job.Kind(),
		StatusURL:   "/api/library/v1/jobs/" + id,
		StreamURL:   "/api/library/v1/jobs/" + id + "/stream",
		SubmittedAt: job.StartedAt(),
	})
}
