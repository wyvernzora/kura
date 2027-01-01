package rest

import (
	"embed"
	"io/fs"
	"log/slog"
	"net/http"

	"github.com/wyvernzora/kura/services/release-indexer/pkg/api"
)

// generatedOpenAPI holds the document that `make gen-openapi` builds from the
// YAML sources in openapi/. It is not committed, so a binary built without that
// step has an empty directory here.
//
//go:embed all:openapi/generated
var generatedOpenAPI embed.FS

// openAPIDocument holds only the operations tagged `agent`. That limits what an
// agent discovers; it is not access control, and the routes it leaves out are
// served all the same.
const openAPIDocument = "openapi/generated/openapi.json"

const openAPIMissing = "this build has no OpenAPI contract; run `make gen-openapi` and rebuild"

func (h *Handler) readOpenAPI() ([]byte, bool) {
	document, err := fs.ReadFile(h.openAPI, openAPIDocument)
	return document, err == nil && len(document) > 0
}

// warnMissingOpenAPI logs when the contract route cannot be served.
func (h *Handler) warnMissingOpenAPI() {
	if h.logger == nil {
		return
	}
	if _, ok := h.readOpenAPI(); !ok {
		h.logger.Warn("OpenAPI contract unavailable", "reason", openAPIMissing)
	}
}

func (h *Handler) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		h.log(r, slog.LevelDebug, "openapi rejected", "reason", "method_not_allowed", "method", r.Method)
		writeMethodNotAllowed(w)
		return
	}
	document, ok := h.readOpenAPI()
	if !ok {
		writeError(w, http.StatusServiceUnavailable, api.KindServerNotReady, openAPIMissing, nil)
		return
	}
	writeJSON(w, http.StatusOK, document)
}
