package rest

import (
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"

	"github.com/wyvernzora/kura/services/library-manager/internal/errkind"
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

// openAPIMissingError answers when the binary was built without the document.
type openAPIMissingError struct{}

func (*openAPIMissingError) Error() string {
	return "this build has no OpenAPI contract; run `make gen-openapi` and rebuild"
}
func (*openAPIMissingError) Kind() string         { return errkind.KindServerNotReady }
func (*openAPIMissingError) Category() string     { return errkind.CategoryInternalError }
func (*openAPIMissingError) Data() map[string]any { return nil }

func (s *Server) readOpenAPI() (json.RawMessage, error) {
	document, err := fs.ReadFile(s.openAPI, openAPIDocument)
	if err != nil || len(document) == 0 {
		return nil, &openAPIMissingError{}
	}
	return document, nil
}

// warnMissingOpenAPI logs when the contract route cannot be served.
func (s *Server) warnMissingOpenAPI() {
	if s.deps.Logger == nil {
		return
	}
	if _, err := s.readOpenAPI(); err != nil {
		s.deps.Logger.Warn("OpenAPI contract unavailable", "err", err)
	}
}

func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	document, err := s.readOpenAPI()
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSONWithETag(w, r, http.StatusOK, document)
}
