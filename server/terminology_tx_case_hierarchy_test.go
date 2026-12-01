package server_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// Hierarchy operations key on the stored codes, so a request in another case must still
// resolve in a case-insensitive code system, and an unknown code reports no version.
func TestTxConformance_HierarchyIgnoresCaseOnlyWhenCodeSystemDoes(t *testing.T) {
	_, base := newTxConformanceTestServer(t)

	codeSystem := func(id string, caseSensitive bool) map[string]any {
		return map[string]any{
			"resourceType":     "CodeSystem",
			"url":              "http://example.org/CodeSystem/" + id,
			"version":          "0.1.0",
			"status":           "active",
			"caseSensitive":    caseSensitive,
			"content":          "complete",
			"hierarchyMeaning": "is-a",
			"concept": []map[string]any{
				{"code": "Alpha", "concept": []map[string]any{{"code": "Beta"}}},
				{"code": "Gamma"},
			},
		}
	}
	insensitive, sensitive := codeSystem("ci", false), codeSystem("cs", true)

	subsumes := func(cs map[string]any, codeA, codeB string) (int, string) {
		t.Helper()
		status, out := postTxJSON(t, base+"/CodeSystem/$subsumes", map[string]any{
			"resourceType": "Parameters",
			"parameter": []map[string]any{
				{"name": "system", "valueUri": cs["url"]},
				{"name": "codeA", "valueCode": codeA},
				{"name": "codeB", "valueCode": codeB},
				{"name": "tx-resource", "resource": cs},
			},
		})
		outcome, _ := findParamValue(out, "outcome")
		code, _ := outcome["valueCode"].(string)
		return status, code
	}
	for _, tc := range []struct{ codeA, codeB, want string }{
		{"alpha", "Beta", "subsumes"},
		{"Beta", "alpha", "subsumed-by"},
		{"ALPHA", "beta", "subsumes"},
		{"alpha", "ALPHA", "equivalent"},
		{"gamma", "beta", "not-subsumed"},
	} {
		status, got := subsumes(insensitive, tc.codeA, tc.codeB)
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, tc.want, got, "%s vs %s", tc.codeA, tc.codeB)
	}
	status, _ := subsumes(sensitive, "alpha", "Beta")
	require.Equal(t, http.StatusBadRequest, status)

	validate := func(cs map[string]any, include map[string]any, code string) map[string]any {
		t.Helper()
		include["system"] = cs["url"]
		valueSet := map[string]any{
			"resourceType": "ValueSet",
			"url":          "http://example.org/ValueSet/case",
			"status":       "active",
			"compose":      map[string]any{"include": []map[string]any{include}},
		}
		status, out := postTxJSON(t, base+"/ValueSet/$validate-code", map[string]any{
			"resourceType": "Parameters",
			"parameter": []map[string]any{
				{"name": "url", "valueUri": valueSet["url"]},
				{"name": "coding", "valueCoding": map[string]any{"system": cs["url"], "code": code}},
				{"name": "tx-resource", "resource": cs},
				{"name": "tx-resource", "resource": valueSet},
			},
		})
		require.Equal(t, http.StatusOK, status)
		return out
	}
	isA := func(value string) map[string]any {
		return map[string]any{"filter": []map[string]any{{"property": "concept", "op": "is-a", "value": value}}}
	}
	result := func(out map[string]any) bool {
		t.Helper()
		p, ok := findParamValue(out, "result")
		require.True(t, ok)
		return p["valueBoolean"].(bool)
	}

	require.True(t, result(validate(insensitive, isA("alpha"), "Beta")))
	require.False(t, result(validate(insensitive, isA("alpha"), "Gamma")))

	unknown := validate(sensitive, map[string]any{"concept": []map[string]any{{"code": "Alpha"}, {"code": "Beta"}}}, "alpha")
	require.False(t, result(unknown))
	_, hasVersion := findParamValue(unknown, "version")
	require.False(t, hasVersion)
}
