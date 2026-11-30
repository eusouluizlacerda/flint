package server_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/flint-fhir/flint/server"
	"github.com/flint-fhir/flint/store/sqlite"
)

func newTxConformanceTestServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	st := sqlite.New(nil, sqlite.WithDSN(":memory:"))

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.New(st, logger)
	server.RegisterDefaultResourceTypes(srv)

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, ts.URL + "/fhir/r4/demo"
}

func postTxJSON(t *testing.T, url string, payload any) (int, map[string]any) {
	t.Helper()
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	resp, err := http.Post(url, "application/fhir+json", bytes.NewReader(body))
	require.NoError(t, err)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func findParamValue(params map[string]any, name string) (map[string]any, bool) {
	list, _ := params["parameter"].([]any)
	for _, item := range list {
		if pm, ok := item.(map[string]any); ok && pm["name"] == name {
			return pm, true
		}
	}
	return nil, false
}

func TestTxConformance_MetadataAndVersions(t *testing.T) {
	_, base := newTxConformanceTestServer(t)

	// 1. GET /metadata?mode=terminology
	resp, err := http.Get(base + "/metadata?mode=terminology")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var tc map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&tc))
	assert.Equal(t, "TerminologyCapabilities", tc["resourceType"])

	// 2. GET /$versions
	respVer, err := http.Get(base + "/$versions")
	require.NoError(t, err)
	defer respVer.Body.Close()
	require.Equal(t, http.StatusOK, respVer.StatusCode)
	var vp map[string]any
	require.NoError(t, json.NewDecoder(respVer.Body).Decode(&vp))
	assert.Equal(t, "Parameters", vp["resourceType"])
	defVer, ok := findParamValue(vp, "default")
	require.True(t, ok)
	assert.Equal(t, "4.0", defVer["valueCode"])

	// 3. CapabilityStatement lists terminology operations
	respCap, err := http.Get(base + "/metadata")
	require.NoError(t, err)
	defer respCap.Body.Close()
	require.Equal(t, http.StatusOK, respCap.StatusCode)
	capBytes, err := io.ReadAll(respCap.Body)
	require.NoError(t, err)
	assert.Contains(t, string(capBytes), "batch-validate-code")
	assert.Contains(t, string(capBytes), "closure")
}

func TestTxConformance_ExpandFeaturesAndLimits(t *testing.T) {
	_, base := newTxConformanceTestServer(t)

	// CodeSystem with inactive, notSelectable, and hierarchy + fragment + huge CS
	sampleCS := map[string]any{
		"resourceType":  "CodeSystem",
		"url":           "http://example.org/fhir/CodeSystem/tx-features",
		"version":       "1.0.0",
		"status":        "draft",
		"experimental":  true,
		"caseSensitive": false,
		"content":       "complete",
		"property": []map[string]any{
			{"code": "ns", "uri": "http://hl7.org/fhir/concept-properties#notSelectable", "type": "boolean"},
			{"code": "status", "uri": "http://hl7.org/fhir/concept-properties#status", "type": "code"},
		},
		"concept": []map[string]any{
			{
				"code":    "parentA",
				"display": "Parent A",
				"property": []map[string]any{
					{"code": "ns", "valueBoolean": true},
				},
				"concept": []map[string]any{
					{"code": "childA1", "display": "Child A1"},
					{
						"code":    "childA2",
						"display": "Child A2",
						"property": []map[string]any{
							{"code": "status", "valueCode": "retired"},
						},
					},
				},
			},
		},
	}

	// 1. compose.inactive=false, R4 _op.extension (child-of), contained ValueSet & warning-draft / warning-experimental
	status, expOut := postTxJSON(t, base+"/ValueSet/$expand", map[string]any{
		"resourceType": "Parameters",
		"parameter": []map[string]any{
			{"name": "tx-resource", "resource": sampleCS},
			{
				"name": "valueSet",
				"resource": map[string]any{
					"resourceType": "ValueSet",
					"url":          "http://example.org/fhir/ValueSet/child-of-active",
					"status":       "active",
					"contained": []map[string]any{
						{
							"resourceType": "ValueSet",
							"id":           "sub",
							"url":          "http://example.org/fhir/ValueSet/sub-ignored",
							"status":       "active",
							"compose": map[string]any{
								"inactive": false,
								"include": []map[string]any{
									{
										"system": "http://example.org/fhir/CodeSystem/tx-features",
										"filter": []map[string]any{
											{
												"property": "concept",
												"op":       "=",
												"_op": map[string]any{
													"extension": []map[string]any{
														{
															"url":       "http://hl7.org/fhir/5.0/StructureDefinition/extension-ValueSet.compose.include.filter.op",
															"valueCode": "child-of",
														},
													},
												},
												"value": "parentA",
											},
										},
									},
								},
							},
						},
					},
					"compose": map[string]any{
						"include": []map[string]any{
							{"valueSet": []string{"#sub"}},
						},
					},
				},
			},
		},
	})
	require.Equal(t, http.StatusOK, status)
	exp, _ := expOut["expansion"].(map[string]any)
	contains, _ := exp["contains"].([]any)
	require.Len(t, contains, 1, "retired childA2 excluded by compose.inactive=false")
	assert.Equal(t, "childA1", contains[0].(map[string]any)["code"])

	// 2. fragment CodeSystem sets valueset-unclosed extension
	fragCS := map[string]any{
		"resourceType": "CodeSystem",
		"url":          "http://example.org/fhir/CodeSystem/frag",
		"version":      "1.0.0",
		"status":       "active",
		"content":      "fragment",
		"concept":      []map[string]any{{"code": "f1", "display": "Frag 1"}},
	}
	status, fragOut := postTxJSON(t, base+"/ValueSet/$expand", map[string]any{
		"resourceType": "Parameters",
		"parameter": []map[string]any{
			{"name": "tx-resource", "resource": fragCS},
			{
				"name": "valueSet",
				"resource": map[string]any{
					"resourceType": "ValueSet",
					"url":          "http://example.org/fhir/ValueSet/frag-vs",
					"status":       "active",
					"compose":      map[string]any{"include": []map[string]any{{"system": "http://example.org/fhir/CodeSystem/frag"}}},
				},
			},
		},
	})
	require.Equal(t, http.StatusOK, status)
	fragExp, _ := fragOut["expansion"].(map[string]any)
	fragExts, _ := fragExp["extension"].([]any)
	require.NotEmpty(t, fragExts)
	assert.Equal(t, "http://hl7.org/fhir/StructureDefinition/valueset-unclosed", fragExts[0].(map[string]any)["url"])

	// 3. VALUESET_TOO_COSTLY when >1000 concepts and count not explicitly specified
	bigConcepts := make([]map[string]any, 0, 1005)
	for i := 0; i < 1005; i++ {
		bigConcepts = append(bigConcepts, map[string]any{"code": fmt.Sprintf("c%04d", i)})
	}
	bigCS := map[string]any{
		"resourceType": "CodeSystem",
		"url":          "http://example.org/fhir/CodeSystem/big",
		"status":       "active",
		"content":      "complete",
		"concept":      bigConcepts,
	}
	status, oo := postTxJSON(t, base+"/ValueSet/$expand", map[string]any{
		"resourceType": "Parameters",
		"parameter": []map[string]any{
			{"name": "tx-resource", "resource": bigCS},
			{
				"name": "valueSet",
				"resource": map[string]any{
					"resourceType": "ValueSet",
					"url":          "http://example.org/fhir/ValueSet/big-vs",
					"status":       "active",
					"compose":      map[string]any{"include": []map[string]any{{"system": "http://example.org/fhir/CodeSystem/big"}}},
				},
			},
		},
	})
	require.Equal(t, http.StatusUnprocessableEntity, status)
	ooBytes, _ := json.Marshal(oo)
	assert.Contains(t, string(ooBytes), "too-costly")
}

func TestTxConformance_ValidateBatchLookupTranslateClosure(t *testing.T) {
	_, base := newTxConformanceTestServer(t)

	baseCS := map[string]any{
		"resourceType":  "CodeSystem",
		"url":           "http://example.org/fhir/CodeSystem/ci",
		"version":       "1.0.0",
		"language":      "en",
		"status":        "active",
		"caseSensitive": false,
		"content":       "complete",
		"concept": []map[string]any{
			{"code": "Alpha", "display": "Alpha Display"},
			{
				"code":       "Beta",
				"display":    "Beta Display",
				"definition": "Beta definition",
				"designation": []map[string]any{
					{"language": "de", "value": "Beta Deutsch"},
				},
			},
		},
	}
	suppCS := map[string]any{
		"resourceType": "CodeSystem",
		"url":          "http://example.org/fhir/CodeSystem/ci-supp",
		"version":      "0.1.0",
		"status":       "active",
		"content":      "supplement",
		"supplements":  "http://example.org/fhir/CodeSystem/ci",
		"concept": []map[string]any{
			{
				"code": "Beta",
				"designation": []map[string]any{
					{"language": "fr", "value": "Bêta Français"},
				},
			},
		},
	}
	baseVS := map[string]any{
		"resourceType": "ValueSet",
		"url":          "http://example.org/fhir/ValueSet/ci-vs",
		"status":       "active",
		"compose": map[string]any{
			"include": []map[string]any{
				{
					"system": "http://example.org/fhir/CodeSystem/ci",
					"concept": []map[string]any{
						{
							"code": "Alpha",
							"extension": []map[string]any{
								{"url": "http://hl7.org/fhir/StructureDefinition/valueset-deprecated", "valueBoolean": true},
							},
						},
					},
				},
			},
		},
	}

	// 1. normalized-code + valueset-deprecated warning + CodeableConcept partial match
	status, valOut := postTxJSON(t, base+"/ValueSet/$validate-code", map[string]any{
		"resourceType": "Parameters",
		"parameter": []map[string]any{
			{"name": "tx-resource", "resource": baseCS},
			{"name": "tx-resource", "resource": baseVS},
			{"name": "url", "valueUri": "http://example.org/fhir/ValueSet/ci-vs"},
			{
				"name": "codeableConcept",
				"valueCodeableConcept": map[string]any{
					"coding": []map[string]any{
						{"system": "http://example.org/fhir/CodeSystem/ci", "code": "alpha"},
						{"system": "http://example.org/fhir/CodeSystem/ci", "code": "Beta"},
					},
				},
			},
		},
	})
	require.Equal(t, http.StatusOK, status)
	resP, _ := findParamValue(valOut, "result")
	assert.Equal(t, true, resP["valueBoolean"])
	normP, ok := findParamValue(valOut, "normalized-code")
	require.True(t, ok)
	assert.Equal(t, "Alpha", normP["valueCode"])

	// 2. $batch-validate-code with lenient-display-validation inheritance + per-item override
	status, batchOut := postTxJSON(t, base+"/CodeSystem/$batch-validate-code", map[string]any{
		"resourceType": "Parameters",
		"parameter": []map[string]any{
			{"name": "tx-resource", "resource": baseCS},
			{"name": "url", "valueUri": "http://example.org/fhir/CodeSystem/ci"},
			{"name": "lenient-display-validation", "valueBoolean": true},
			{
				"name": "validation",
				"resource": map[string]any{
					"resourceType": "Parameters",
					"parameter": []map[string]any{
						{"name": "code", "valueCode": "Alpha"},
						{"name": "display", "valueString": "wrong"},
						{"name": "lenient-display-validation", "valueBoolean": false},
					},
				},
			},
			{
				"name": "validation",
				"resource": map[string]any{
					"resourceType": "Parameters",
					"parameter": []map[string]any{
						{"name": "code", "valueCode": "Beta"},
						{"name": "display", "valueString": "wrong"},
					},
				},
			},
		},
	})
	require.Equal(t, http.StatusOK, status)
	vals := batchOut["parameter"].([]any)
	require.Len(t, vals, 2)
	v0 := vals[0].(map[string]any)["resource"].(map[string]any)
	v1 := vals[1].(map[string]any)["resource"].(map[string]any)
	r0, _ := findParamValue(v0, "result")
	r1, _ := findParamValue(v1, "result")
	assert.Equal(t, false, r0["valueBoolean"])
	assert.Equal(t, true, r1["valueBoolean"])

	// 3. $lookup with supplement + zxx displayLanguage warning + property filter
	status, lookOut := postTxJSON(t, base+"/CodeSystem/$lookup", map[string]any{
		"resourceType": "Parameters",
		"parameter": []map[string]any{
			{"name": "tx-resource", "resource": baseCS},
			{"name": "tx-resource", "resource": suppCS},
			{"name": "system", "valueUri": "http://example.org/fhir/CodeSystem/ci"},
			{"name": "code", "valueCode": "Beta"},
			{"name": "displayLanguage", "valueCode": "zxx"},
			{"name": "useSupplement", "valueCanonical": "http://example.org/fhir/CodeSystem/ci-supp|0.1.0"},
		},
	})
	require.Equal(t, http.StatusOK, status)
	lookBytes, _ := json.Marshal(lookOut)
	assert.Contains(t, string(lookBytes), "used-supplement")
	assert.Contains(t, string(lookBytes), "zxx")
	assert.Contains(t, string(lookBytes), "Bêta Français")

	// 4. $translate with R5 sourceCode parameter & ConceptMap unmapped/noMap
	cm := map[string]any{
		"resourceType": "ConceptMap",
		"url":          "http://example.org/fhir/ConceptMap/m1",
		"version":      "1.0.0",
		"status":       "active",
		"group": []map[string]any{
			{
				"source": "http://example.org/fhir/CodeSystem/src",
				"target": "http://example.org/fhir/CodeSystem/tgt",
				"element": []map[string]any{
					{
						"code": "s1",
						"target": []map[string]any{
							{"code": "t1", "equivalence": "equivalent"},
						},
					},
					{
						"code":   "s2",
						"target": []map[string]any{{"equivalence": "unmatched"}},
					},
				},
			},
		},
	}
	status, tr1 := postTxJSON(t, base+"/ConceptMap/$translate", map[string]any{
		"resourceType": "Parameters",
		"parameter": []map[string]any{
			{"name": "tx-resource", "resource": cm},
			{"name": "sourceSystem", "valueUri": "http://example.org/fhir/CodeSystem/src"},
			{"name": "sourceCode", "valueCode": "s1"},
			{"name": "targetSystem", "valueUri": "http://example.org/fhir/CodeSystem/tgt"},
		},
	})
	require.Equal(t, http.StatusOK, status)
	trRes1, _ := findParamValue(tr1, "result")
	assert.Equal(t, true, trRes1["valueBoolean"])
	_, hasMsg1 := findParamValue(tr1, "message")
	assert.False(t, hasMsg1, "successful $translate must omit message parameter")

	status, tr2 := postTxJSON(t, base+"/ConceptMap/$translate", map[string]any{
		"resourceType": "Parameters",
		"parameter": []map[string]any{
			{"name": "tx-resource", "resource": cm},
			{"name": "sourceSystem", "valueUri": "http://example.org/fhir/CodeSystem/src"},
			{"name": "sourceCode", "valueCode": "s2"},
			{"name": "targetSystem", "valueUri": "http://example.org/fhir/CodeSystem/tgt"},
		},
	})
	require.Equal(t, http.StatusOK, status)
	trRes2, _ := findParamValue(tr2, "result")
	assert.Equal(t, false, trRes2["valueBoolean"])
	assert.Contains(t, strings.ToLower(fmt.Sprintf("%v", tr2)), "nomap")

	// 5. $closure emits subsumes/equal only (no specializes)
	status, clOut := postTxJSON(t, base+"/$closure", map[string]any{
		"resourceType": "Parameters",
		"parameter": []map[string]any{
			{"name": "name", "valueString": "conf-closure-1"},
			{"name": "concept", "valueCoding": map[string]any{"system": "http://snomed.info/sct", "code": "73211009"}},
			{"name": "concept", "valueCoding": map[string]any{"system": "http://snomed.info/sct", "code": "44054006"}},
		},
	})
	require.Equal(t, http.StatusOK, status)
	clBytes, _ := json.Marshal(clOut)
	assert.Contains(t, string(clBytes), "subsumes")
	assert.NotContains(t, string(clBytes), "specializes")
}
