package server_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func putJSONResource(t *testing.T, url string, payload map[string]any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPut, url, bytes.NewReader(raw))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/fhir+json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Contains(t, []int{http.StatusOK, http.StatusCreated}, resp.StatusCode, "PUT %s body: %s", url, string(body))
}

func getJSONMap(t *testing.T, url string) map[string]any {
	t.Helper()
	resp, err := http.Get(url)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, "GET %s body: %s", url, string(body))
	var out map[string]any
	require.NoError(t, json.Unmarshal(body, &out))
	return out
}

func TestPatientSummary_AUPSProfileAndDefaultIPSParity(t *testing.T) {
	_, base := newTxConformanceTestServer(t)

	putJSONResource(t, base+"/Organization/org-au-test", map[string]any{
		"resourceType": "Organization",
		"id":           "org-au-test",
		"name":         "Sydney Health Clinic",
	})
	putJSONResource(t, base+"/Practitioner/prac-au-test", map[string]any{
		"resourceType": "Practitioner",
		"id":           "prac-au-test",
		"name":         []any{map[string]any{"family": "Nguyen", "given": []any{"Linh"}}},
	})
	putJSONResource(t, base+"/Patient/pat-au-test", map[string]any{
		"resourceType":         "Patient",
		"id":                   "pat-au-test",
		"name":                 []any{map[string]any{"family": "Citizen", "given": []any{"Pat"}}},
		"gender":               "female",
		"birthDate":            "1980-03-10",
		"generalPractitioner":  []any{map[string]any{"reference": "Practitioner/prac-au-test"}},
		"managingOrganization": map[string]any{"reference": "Organization/org-au-test"},
	})
	putJSONResource(t, base+"/Observation/obs-au-smoking-test", map[string]any{
		"resourceType": "Observation",
		"id":           "obs-au-smoking-test",
		"status":       "final",
		"category": []any{
			map[string]any{
				"coding": []any{
					map[string]any{"system": "http://terminology.hl7.org/CodeSystem/observation-category", "code": "social-history"},
				},
			},
		},
		"code": map[string]any{
			"coding": []any{
				map[string]any{"system": "http://snomed.info/sct", "code": "1747861000168109", "display": "Tobacco smoking consumption status"},
			},
		},
		"subject":           map[string]any{"reference": "Patient/pat-au-test"},
		"effectiveDateTime": "2026-01-15T09:05:00Z",
		"valueCodeableConcept": map[string]any{
			"coding": []any{
				map[string]any{"system": "http://snomed.info/sct", "code": "266919005", "display": "Never smoked tobacco"},
			},
		},
	})

	// 1. Default $summary preserves IPS profiles without AU PS additions.
	ipsBundle := getJSONMap(t, base+"/Patient/pat-au-test/$summary")
	assert.Equal(t, "document", ipsBundle["type"])
	ipsMeta, _ := ipsBundle["meta"].(map[string]any)
	assert.Equal(t, []any{"http://hl7.org/fhir/uv/ips/StructureDefinition/Bundle-uv-ips"}, ipsMeta["profile"])
	ipsEntries, _ := ipsBundle["entry"].([]any)
	require.NotEmpty(t, ipsEntries)
	ipsComp, _ := ipsEntries[0].(map[string]any)["resource"].(map[string]any)
	ipsCompMeta, _ := ipsComp["meta"].(map[string]any)
	assert.Equal(t, []any{"http://hl7.org/fhir/uv/ips/StructureDefinition/Composition-uv-ips"}, ipsCompMeta["profile"])
	assert.Nil(t, ipsComp["custodian"])
	assert.Nil(t, ipsComp["attester"])

	// 2. AU PS $summary emits AU PS Bundle/Composition profiles, custodian, attester, and Social History (29762-2).
	auBundle := getJSONMap(t, base+"/Patient/pat-au-test/$summary?profile=http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-bundle")
	auMeta, _ := auBundle["meta"].(map[string]any)
	assert.Equal(t, []any{"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-bundle"}, auMeta["profile"])
	auEntries, _ := auBundle["entry"].([]any)
	require.NotEmpty(t, auEntries)
	auComp, _ := auEntries[0].(map[string]any)["resource"].(map[string]any)
	auCompMeta, _ := auComp["meta"].(map[string]any)
	assert.Equal(t, []any{"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-composition"}, auCompMeta["profile"])
	assert.Equal(t, map[string]any{"reference": "Organization/org-au-test"}, auComp["custodian"])
	attesters, _ := auComp["attester"].([]any)
	require.Len(t, attesters, 1)
	att0, _ := attesters[0].(map[string]any)
	assert.Equal(t, "legal", att0["mode"])
	assert.Equal(t, map[string]any{"reference": "Practitioner/prac-au-test"}, att0["party"])

	var hasSocialHistory bool
	sections, _ := auComp["section"].([]any)
	for _, rawSec := range sections {
		sec, _ := rawSec.(map[string]any)
		codeObj, _ := sec["code"].(map[string]any)
		codings, _ := codeObj["coding"].([]any)
		if len(codings) > 0 {
			c0, _ := codings[0].(map[string]any)
			if c0["code"] == "29762-2" {
				hasSocialHistory = true
				secEntries, _ := sec["entry"].([]any)
				require.Len(t, secEntries, 1)
				assert.Equal(t, map[string]any{"reference": "Observation/obs-au-smoking-test"}, secEntries[0])
			}
		}
	}
	assert.True(t, hasSocialHistory, "expected AU PS Social History section 29762-2")

	// 3. Validate the AU PS Bundle and SmokingStatus observation via $validate?profile=...
	status, outcome := postTxJSON(t, base+"/Bundle/$validate?profile=http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-bundle", auBundle)
	assert.Equal(t, http.StatusOK, status)
	issues, _ := outcome["issue"].([]any)
	for _, rawIss := range issues {
		iss, _ := rawIss.(map[string]any)
		assert.NotEqual(t, "error", iss["severity"], "unexpected validation error: %v", iss)
		assert.NotEqual(t, "fatal", iss["severity"], "unexpected validation fatal: %v", iss)
	}

	// 4. CapabilityStatement includes all 17 AU PS profiles.
	cs := getJSONMap(t, base+"/metadata")
	rests, _ := cs["rest"].([]any)
	require.NotEmpty(t, rests)
	resList, _ := rests[0].(map[string]any)["resource"].([]any)
	supportedSet := map[string]bool{}
	for _, rawRes := range resList {
		rm, _ := rawRes.(map[string]any)
		if sps, ok := rm["supportedProfile"].([]any); ok {
			for _, p := range sps {
				if s, ok := p.(string); ok {
					supportedSet[s] = true
				}
			}
		}
	}
	expectedAUPS := []string{
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-allergyintolerance",
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-bundle",
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-composition",
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-condition",
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-diagnosticresult-path",
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-encounter",
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-immunization",
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-medication",
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-medicationrequest",
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-medicationstatement",
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-organization",
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-patient",
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-practitioner",
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-practitionerrole",
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-procedure",
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-relatedperson",
		"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-smokingstatus",
	}
	for _, prof := range expectedAUPS {
		assert.True(t, supportedSet[prof], "missing AU PS supportedProfile %s", prof)
	}
}
