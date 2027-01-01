// Package openapi bundles the hand-written OpenAPI contract in this directory
// into one JSON document. The build writes the one the REST server embeds, and
// tests bundle the full contract. The service binary must not import it.
package openapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/getkin/kin-openapi/openapi3"
)

//go:generate go run ./generate

// agentTag marks an operation as available to agents. It limits what an agent
// discovers; it is not access control.
const agentTag = "agent"

// withheldKey marks a schema property that agents must not see. The full
// document describes it, the one for agents does not have it.
const withheldKey = "x-withheld"

// Generate writes the document the service embeds to openapi.json in dir. It
// holds only the agent operations of the document at root.
func Generate(root, dir string) error {
	document, err := Bundle(root, true)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "openapi.json"), document, 0o644)
}

// Bundle resolves the multi-file document at root into one self-contained JSON
// document. agentOnly drops every operation without the agent tag, and it does
// so first, so that components only those operations use are never pulled in. It
// also drops the properties marked as withheld.
func Bundle(root string, agentOnly bool) ([]byte, error) {
	loader := openapi3.NewLoader()
	loader.IsExternalRefsAllowed = true
	doc, err := loader.LoadFromFile(root)
	if err != nil {
		return nil, err
	}
	// A root component would silently replace an external one of its name.
	if doc.Components != nil {
		return nil, errors.New("the root document must not define components")
	}
	if agentOnly {
		keepAgentOperations(doc.Paths)
	}

	// Name each component after its key in the source file, and refuse two
	// components of one kind that share a name: one would replace the other.
	origins := map[string]string{}
	var conflict error
	doc.InternalizeRefs(context.Background(), func(_ *openapi3.T, ref openapi3.ComponentRef) string {
		name := path.Base(ref.RefPath().Fragment)
		key := ref.CollectionName() + "/" + name
		origin := ref.RefPath().String()
		if first, ok := origins[key]; ok && first != origin {
			conflict = fmt.Errorf("%s is defined at both %s and %s", key, first, origin)
		}
		origins[key] = origin
		return name
	})
	if conflict != nil {
		return nil, conflict
	}
	if agentOnly {
		dropWithheldProperties(doc.Components.Schemas)
	}
	if err := doc.Validate(context.Background()); err != nil {
		return nil, err
	}
	return json.Marshal(doc)
}

func keepAgentOperations(paths *openapi3.Paths) {
	for path, item := range paths.Map() {
		for method, op := range item.Operations() {
			if !slices.Contains(op.Tags, agentTag) {
				item.SetOperation(method, nil)
			}
		}
		if len(item.Operations()) == 0 {
			paths.Delete(path)
		}
	}
}

// dropWithheldProperties handles the properties of named schemas, which is
// where every request body of the contract has them.
func dropWithheldProperties(schemas openapi3.Schemas) {
	for _, schema := range schemas {
		maps.DeleteFunc(schema.Value.Properties, func(_ string, property *openapi3.SchemaRef) bool {
			return property.Value.Extensions[withheldKey] == true
		})
	}
}
