//go:build e2e

package e2e_test

import (
	"slices"
	"testing"
)

// testResolveWithoutDeletedSeries searches a title for which the fake TVDB
// finds a deleted series first and the live product series second.
func testResolveWithoutDeletedSeries(t *testing.T) {
	stack := startProductStack(t)
	session := connectMCP(t, stack.gatewayURL)

	resolved := callTool(t, session, "resolve_series", map[string]any{
		"terms": []any{"Deleted Candidate Fixture"},
	})
	candidates, ok := resolved["candidates"].([]any)
	if !ok {
		t.Fatalf("resolve_series = %#v, want a candidates array", resolved)
	}
	var refs []string
	for _, candidate := range candidates {
		refs = append(refs, stringField(t, candidate.(map[string]any), "ref"))
	}
	if want := []string{productRef}; !slices.Equal(refs, want) {
		t.Fatalf("candidate refs = %v, want %v", refs, want)
	}
}
