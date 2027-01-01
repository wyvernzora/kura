package openapi

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/wyvernzora/kura/services/library-manager/internal/domain/refs"
)

func operations(doc *openapi3.T) map[string]*openapi3.Operation {
	out := map[string]*openapi3.Operation{}
	for _, item := range doc.Paths.Map() {
		for _, op := range item.Operations() {
			out[op.OperationID] = op
		}
	}
	return out
}

func TestGenerate_AgentOperations(t *testing.T) {
	dir := t.TempDir()
	if err := Generate("openapi.yaml", dir); err != nil {
		t.Fatal(err)
	}
	// Loading fails if the written file refers to another one.
	doc, err := openapi3.NewLoader().LoadFromFile(filepath.Join(dir, "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"add_series", "apply_series_reconcile", "get_job", "get_series", "import_series", "list_inbox", "list_series",
		"plan_series_reconcile", "reset_series_staging", "resolve_series", "scan_series", "stage_series_media",
		"update_series_tags",
	}
	if got := slices.Sorted(maps.Keys(operations(doc))); !slices.Equal(got, want) {
		t.Errorf("operations = %v, want %v", got, want)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, withheld := range []string{"force", withheldKey} {
		if strings.Contains(string(raw), withheld) {
			t.Errorf("the document for agents contains %q", withheld)
		}
	}
	// Where a caller finds the skipped files when its client cut the result.
	if description := operations(doc)["get_job"].Description; !strings.Contains(description, "statusUrl") {
		t.Errorf("get_job does not say where the whole job is: %s", description)
	}
}

// A client puts these values into the path, where an empty one or the name of
// a fixed route would select another operation.
func TestBundle_ShapesPathParameters(t *testing.T) {
	values := map[string]struct{ accepted, refused []string }{
		"ref": {
			accepted: []string{"tvdb:370070", "anidb:1", "other:a:b", " tvdb:370070 ", "tvdb:\n1"},
			refused:  []string{"", ":", ":1", "tvdb:", "import", "resolve"},
		},
		"jobId": {
			accepted: []string{"01JZ0000000000000000000000"},
			refused:  []string{""},
		},
	}
	for _, ref := range values["ref"].accepted {
		if _, err := refs.ParseMetadata(ref); err != nil {
			t.Errorf("the service does not accept %q: %v", ref, err)
		}
	}
	raw, err := Bundle("openapi.yaml", true)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := openapi3.NewLoader().LoadFromData(raw)
	if err != nil {
		t.Fatal(err)
	}
	for id, op := range operations(doc) {
		for _, parameter := range op.Parameters {
			if parameter.Value.In != openapi3.ParameterInPath {
				continue
			}
			name, schema := parameter.Value.Name, parameter.Value.Schema.Value
			if len(values[name].accepted) == 0 {
				t.Errorf("%s: no values to check %s with", id, name)
			}
			for _, value := range values[name].accepted {
				if err := schema.VisitJSON(value); err != nil {
					t.Errorf("%s refuses %s %q: %v", id, name, value, err)
				}
			}
			for _, value := range values[name].refused {
				if schema.VisitJSON(value) == nil {
					t.Errorf("%s accepts %s %q", id, name, value)
				}
			}
		}
	}
}

// The rules the clients that turn operations into tools depend on.
func TestBundle_FollowsClientRules(t *testing.T) {
	raw, err := Bundle("openapi.yaml", false)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := openapi3.NewLoader().LoadFromData(raw)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Servers != nil {
		t.Error("document has servers")
	}
	for id, op := range operations(doc) {
		if op.Responses.Default() != nil {
			t.Errorf("%s has a default response", id)
		}
		if op.Summary != "" || op.Description == "" {
			t.Errorf("%s must have a description and no summary", id)
		}
		for _, parameter := range op.Parameters {
			if parameter.Value.In == openapi3.ParameterInQuery && parameter.Value.Schema.Value.Type.Includes(openapi3.TypeArray) {
				t.Errorf("%s: query parameter %s is an array", id, parameter.Value.Name)
			}
		}
		if op.RequestBody != nil {
			open := op.RequestBody.Value.Content.Get("application/json").Schema.Value.AdditionalProperties.Has
			if open == nil || *open {
				t.Errorf("%s: request body accepts fields the server rejects", id)
			}
		}
	}
}
