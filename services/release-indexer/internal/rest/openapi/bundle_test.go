package openapi

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/wyvernzora/kura/services/release-indexer/internal/infohash"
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

// The contract also has the operations of the matcher and the operator.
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
	want := []string{"get_magnet", "get_release", "list_releases"}
	if got := slices.Sorted(maps.Keys(operations(doc))); !slices.Equal(got, want) {
		t.Errorf("operations = %v, want %v", got, want)
	}
}

// A client puts the infohash into the path, where an empty one or the name of
// a fixed route would select another operation.
func TestBundle_ShapesPathParameters(t *testing.T) {
	const (
		hex    = "4b7e3a050b355055f3cd149c5e68d9ea4576b692"
		base32 = "JN7DUBILGVIFL46NCSOF42GZ5JCXNNUS"
	)
	accepted := []string{
		hex, strings.ToUpper(hex), base32, strings.ToLower(base32), " " + base32 + " ",
		"urn:btih:" + base32, "magnet:?xt=urn:btih:" + hex + "&dn=Show",
	}
	for _, value := range accepted {
		if got, err := infohash.NormalizeInfohash(value); err != nil || got != hex {
			t.Errorf("the service reads %q as %q, %v", value, got, err)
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
	for _, id := range []string{"get_release", "get_magnet"} {
		schema := operations(doc)[id].Parameters.GetByInAndName(openapi3.ParameterInPath, "infohash").Schema.Value
		for _, value := range accepted {
			if err := schema.VisitJSON(value); err != nil {
				t.Errorf("%s refuses %q: %v", id, value, err)
			}
		}
		for _, value := range []string{"", "openapi.json", "ingest", "queue", "sources"} {
			if schema.VisitJSON(value) == nil {
				t.Errorf("%s accepts %q", id, value)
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
