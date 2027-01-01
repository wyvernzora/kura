package rest

import (
	"fmt"
	"net/http"

	"github.com/wyvernzora/kura/services/library-manager/internal/domain/refs"
	"github.com/wyvernzora/kura/services/library-manager/internal/workflow"
	"github.com/wyvernzora/kura/services/library-manager/pkg/api"
)

func (s *Server) handleAdd(w http.ResponseWriter, r *http.Request) {
	var req api.AddRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeError(w, err)
		return
	}
	meta, err := refs.ParseMetadata(req.Ref)
	if err != nil {
		writeError(w, &validationError{msg: fmt.Sprintf("ref: %v (expected provider:id)", err)})
		return
	}
	in := workflow.AddInput{Metadata: meta, Ordering: req.Ordering}
	if req.Directory != "" {
		directory, perr := refs.ParseSeries(req.Directory)
		if perr != nil {
			writeError(w, &validationError{msg: fmt.Sprintf("directory: %v", perr)})
			return
		}
		in.Ref = directory
	}
	result, werr := workflow.Add(r.Context(), s.deps.Workflow, in)
	if werr != nil {
		writeError(w, werr)
		return
	}
	writeJSON(w, http.StatusCreated, result)
}

func (s *Server) handleImport(w http.ResponseWriter, r *http.Request) {
	var req api.ImportRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.Directory == "" {
		writeError(w, &validationError{msg: "directory is required"})
		return
	}
	directory, err := refs.ParseSeries(req.Directory)
	if err != nil {
		writeError(w, &validationError{msg: fmt.Sprintf("directory: %v", err)})
		return
	}
	meta, err := refs.ParseMetadata(req.Ref)
	if err != nil {
		writeError(w, &validationError{msg: fmt.Sprintf("ref: %v (expected provider:id)", err)})
		return
	}
	result, werr := workflow.Import(r.Context(), s.deps.Workflow, workflow.ImportInput{
		Metadata: meta,
		Ref:      directory,
		Force:    req.Force,
		Ordering: req.Ordering,
	})
	if werr != nil {
		writeError(w, werr)
		return
	}
	writeJSON(w, http.StatusCreated, result)
}
