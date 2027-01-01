package rest

import (
	"net/http"
	"time"

	"github.com/wyvernzora/kura/services/library-manager/pkg/api"
)

func (s *Server) handleLibrary(w http.ResponseWriter, r *http.Request) {
	count := 0
	if s.deps.Workflow.Index != nil {
		count = s.deps.Workflow.Index.Len()
	}
	writeJSON(w, http.StatusOK, api.LibraryResponse{
		LibraryRoot: s.deps.Workflow.LibRoot,
		SeriesCount: count,
		StartedAt:   s.startedAt,
		UptimeMs:    time.Since(s.startedAt).Milliseconds(),
	})
}
