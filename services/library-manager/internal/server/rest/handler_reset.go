package rest

import (
	"fmt"
	"net/http"

	"github.com/oklog/ulid/v2"

	"github.com/wyvernzora/kura/services/library-manager/internal/domain/refs"
	"github.com/wyvernzora/kura/services/library-manager/internal/workflow"
	"github.com/wyvernzora/kura/services/library-manager/pkg/api"
)

func (s *Server) handleReset(w http.ResponseWriter, r *http.Request) {
	ref, err := s.resolveRefPath(r.PathValue("ref"))
	if err != nil {
		writeError(w, err)
		return
	}
	var req api.ResetRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeError(w, err)
		return
	}
	in := workflow.ResetInput{Ref: ref, All: req.All}
	if req.Episode != "" {
		ep, perr := refs.ParseEpisodeMarker(req.Episode)
		if perr != nil {
			writeError(w, &validationError{msg: fmt.Sprintf("episode: %v", perr)})
			return
		}
		in.Episode = ep
	}
	for _, raw := range req.TrashIds {
		id, perr := ulid.Parse(raw)
		if perr != nil {
			writeError(w, &validationError{msg: fmt.Sprintf("trashIds[%q]: %v", raw, perr)})
			return
		}
		in.TrashIDs = append(in.TrashIDs, id)
	}
	for _, raw := range req.ExtraIds {
		id, perr := ulid.Parse(raw)
		if perr != nil {
			writeError(w, &validationError{msg: fmt.Sprintf("extraIds[%q]: %v", raw, perr)})
			return
		}
		in.ExtraIDs = append(in.ExtraIDs, id)
	}
	result, werr := workflow.Reset(r.Context(), s.deps.Workflow, in)
	if werr != nil {
		writeError(w, werr)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
