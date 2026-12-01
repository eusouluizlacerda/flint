package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/flint-fhir/flint/pkg/fhirutil"
	"github.com/flint-fhir/flint/pkg/txclient"
	"github.com/flint-fhir/flint/store"
)

type terminologyConcept struct {
	System                string            `json:"system"`
	Code                  string            `json:"code"`
	Display               string            `json:"display,omitempty"`
	Language              string            `json:"-"`
	Parents               []string          `json:"-"`
	Properties            map[string]string `json:"-"`
	Version               string            `json:"-"`
	Definition            string            `json:"-"`
	Abstract              bool              `json:"-"`
	Inactive              bool              `json:"-"`
	Status                string            `json:"-"`
	ExplicitNotSelectable *bool             `json:"-"`
	ExplicitInactive      *bool             `json:"-"`
	ExplicitDeprecated    *bool             `json:"-"`
	ExplicitStatus        string            `json:"-"`
	DeprecatedInVS        bool              `json:"-"`
	TreeParent            string            `json:"-"`
	ChildCodes            []string          `json:"-"`
	TypedProps            []txPropertyValue `json:"-"`
	Designations          []txDesignation   `json:"-"`
	Extensions            []map[string]any  `json:"-"`
}

type builtInCodeSystemDef struct {
	Name     string
	URL      string
	Concepts []terminologyConcept
}

var builtInCodeSystems = map[string]builtInCodeSystemDef{
	"http://hl7.org/fhir/administrative-gender": {
		Name: "AdministrativeGender",
		URL:  "http://hl7.org/fhir/administrative-gender",
		Concepts: []terminologyConcept{
			{System: "http://hl7.org/fhir/administrative-gender", Code: "male", Display: "Male"},
			{System: "http://hl7.org/fhir/administrative-gender", Code: "female", Display: "Female"},
			{System: "http://hl7.org/fhir/administrative-gender", Code: "other", Display: "Other"},
			{System: "http://hl7.org/fhir/administrative-gender", Code: "unknown", Display: "Unknown"},
		},
	},
	"http://hl7.org/fhir/observation-status": {
		Name: "ObservationStatus",
		URL:  "http://hl7.org/fhir/observation-status",
		Concepts: []terminologyConcept{
			{System: "http://hl7.org/fhir/observation-status", Code: "registered", Display: "Registered"},
			{System: "http://hl7.org/fhir/observation-status", Code: "preliminary", Display: "Preliminary"},
			{System: "http://hl7.org/fhir/observation-status", Code: "final", Display: "Final"},
			{System: "http://hl7.org/fhir/observation-status", Code: "amended", Display: "Amended"},
			{System: "http://hl7.org/fhir/observation-status", Code: "corrected", Display: "Corrected"},
			{System: "http://hl7.org/fhir/observation-status", Code: "cancelled", Display: "Cancelled"},
			{System: "http://hl7.org/fhir/observation-status", Code: "entered-in-error", Display: "Entered in Error"},
			{System: "http://hl7.org/fhir/observation-status", Code: "unknown", Display: "Unknown"},
		},
	},
	"http://hl7.org/fhir/publication-status": {
		Name: "PublicationStatus",
		URL:  "http://hl7.org/fhir/publication-status",
		Concepts: []terminologyConcept{
			{System: "http://hl7.org/fhir/publication-status", Code: "draft", Display: "Draft"},
			{System: "http://hl7.org/fhir/publication-status", Code: "active", Display: "Active"},
			{System: "http://hl7.org/fhir/publication-status", Code: "retired", Display: "Retired"},
			{System: "http://hl7.org/fhir/publication-status", Code: "unknown", Display: "Unknown"},
		},
	},
	"http://terminology.hl7.org/CodeSystem/condition-clinical": {
		Name: "ConditionClinicalStatusCodes",
		URL:  "http://terminology.hl7.org/CodeSystem/condition-clinical",
		Concepts: []terminologyConcept{
			{System: "http://terminology.hl7.org/CodeSystem/condition-clinical", Code: "active", Display: "Active"},
			{System: "http://terminology.hl7.org/CodeSystem/condition-clinical", Code: "recurrence", Display: "Recurrence", Parents: []string{"active"}},
			{System: "http://terminology.hl7.org/CodeSystem/condition-clinical", Code: "relapse", Display: "Relapse", Parents: []string{"active"}},
			{System: "http://terminology.hl7.org/CodeSystem/condition-clinical", Code: "inactive", Display: "Inactive"},
			{System: "http://terminology.hl7.org/CodeSystem/condition-clinical", Code: "remission", Display: "Remission", Parents: []string{"inactive"}},
			{System: "http://terminology.hl7.org/CodeSystem/condition-clinical", Code: "resolved", Display: "Resolved", Parents: []string{"inactive"}},
		},
	},
	"http://terminology.hl7.org/CodeSystem/allergyintolerance-clinical": {
		Name: "AllergyIntoleranceClinicalStatusCodes",
		URL:  "http://terminology.hl7.org/CodeSystem/allergyintolerance-clinical",
		Concepts: []terminologyConcept{
			{System: "http://terminology.hl7.org/CodeSystem/allergyintolerance-clinical", Code: "active", Display: "Active"},
			{System: "http://terminology.hl7.org/CodeSystem/allergyintolerance-clinical", Code: "inactive", Display: "Inactive"},
			{System: "http://terminology.hl7.org/CodeSystem/allergyintolerance-clinical", Code: "resolved", Display: "Resolved", Parents: []string{"inactive"}},
		},
	},
	"http://terminology.hl7.org/CodeSystem/observation-category": {
		Name: "ObservationCategoryCodes",
		URL:  "http://terminology.hl7.org/CodeSystem/observation-category",
		Concepts: []terminologyConcept{
			{System: "http://terminology.hl7.org/CodeSystem/observation-category", Code: "vital-signs", Display: "Vital Signs"},
			{System: "http://terminology.hl7.org/CodeSystem/observation-category", Code: "laboratory", Display: "Laboratory"},
			{System: "http://terminology.hl7.org/CodeSystem/observation-category", Code: "social-history", Display: "Social History"},
			{System: "http://terminology.hl7.org/CodeSystem/observation-category", Code: "imaging", Display: "Imaging"},
			{System: "http://terminology.hl7.org/CodeSystem/observation-category", Code: "survey", Display: "Survey"},
		},
	},
	"http://loinc.org": {
		Name: "LOINC",
		URL:  "http://loinc.org",
		Concepts: []terminologyConcept{
			{System: "http://loinc.org", Code: "8867-4", Display: "Heart rate"},
			{System: "http://loinc.org", Code: "85354-9", Display: "Blood pressure panel with all children optional"},
			{System: "http://loinc.org", Code: "8480-6", Display: "Systolic blood pressure", Parents: []string{"85354-9"}},
			{System: "http://loinc.org", Code: "8462-4", Display: "Diastolic blood pressure", Parents: []string{"85354-9"}},
			{System: "http://loinc.org", Code: "9279-1", Display: "Respiratory rate"},
			{System: "http://loinc.org", Code: "8310-5", Display: "Body temperature"},
			{System: "http://loinc.org", Code: "29463-7", Display: "Body weight"},
			{System: "http://loinc.org", Code: "8302-2", Display: "Body height"},
			{System: "http://loinc.org", Code: "39156-5", Display: "Body mass index (BMI) [Ratio]"},
			{System: "http://loinc.org", Code: "2708-6", Display: "Oxygen saturation in Arterial blood"},
			{System: "http://loinc.org", Code: "59408-5", Display: "Oxygen saturation in Arterial blood by Pulse oximetry"},
			{System: "http://loinc.org", Code: "72166-2", Display: "Tobacco smoking status"},
			{System: "http://loinc.org", Code: "96607-7", Display: "Blood pressure panel mean systolic and mean diastolic"},
			{System: "http://loinc.org", Code: "24323-8", Display: "Comprehensive metabolic 2000 panel - Serum or Plasma"},
			{System: "http://loinc.org", Code: "4548-4", Display: "Hemoglobin A1c/Hemoglobin.total in Blood"},
			{System: "http://loinc.org", Code: "2339-0", Display: "Glucose [Mass/volume] in Blood"},
		},
	},
	"http://snomed.info/sct": {
		Name: "SNOMED_CT",
		URL:  "http://snomed.info/sct",
		Concepts: []terminologyConcept{
			{System: "http://snomed.info/sct", Code: "73211009", Display: "Diabetes mellitus"},
			{System: "http://snomed.info/sct", Code: "44054006", Display: "Diabetes mellitus type 2", Parents: []string{"73211009"}},
			{System: "http://snomed.info/sct", Code: "38341003", Display: "Hypertensive disorder, systemic arterial"},
			{System: "http://snomed.info/sct", Code: "59621000", Display: "Essential hypertension", Parents: []string{"38341003"}},
			{System: "http://snomed.info/sct", Code: "71388002", Display: "Procedure"},
			{System: "http://snomed.info/sct", Code: "29303009", Display: "Electrocardiographic procedure", Parents: []string{"71388002"}},
			{System: "http://snomed.info/sct", Code: "119297000", Display: "Blood specimen"},
			{System: "http://snomed.info/sct", Code: "108252007", Display: "Laboratory procedure", Parents: []string{"71388002"}},
		},
	},
	"http://www.nlm.nih.gov/research/umls/rxnorm": {
		Name: "RxNorm",
		URL:  "http://www.nlm.nih.gov/research/umls/rxnorm",
		Concepts: []terminologyConcept{
			{System: "http://www.nlm.nih.gov/research/umls/rxnorm", Code: "860975", Display: "24 HR Metformin hydrochloride 500 MG Extended Release Oral Tablet"},
			{System: "http://www.nlm.nih.gov/research/umls/rxnorm", Code: "197361", Display: "Amlodipine 5 MG Oral Tablet"},
			{System: "http://www.nlm.nih.gov/research/umls/rxnorm", Code: "314076", Display: "Lisinopril 10 MG Oral Tablet"},
		},
	},
}

var builtInValueSetToCodeSystem = map[string]string{
	"http://hl7.org/fhir/ValueSet/administrative-gender":            "http://hl7.org/fhir/administrative-gender",
	"http://hl7.org/fhir/ValueSet/observation-status":               "http://hl7.org/fhir/observation-status",
	"http://hl7.org/fhir/ValueSet/publication-status":               "http://hl7.org/fhir/publication-status",
	"http://hl7.org/fhir/ValueSet/condition-clinical":               "http://terminology.hl7.org/CodeSystem/condition-clinical",
	"http://hl7.org/fhir/ValueSet/allergyintolerance-clinical":      "http://terminology.hl7.org/CodeSystem/allergyintolerance-clinical",
	"http://hl7.org/fhir/ValueSet/observation-category":             "http://terminology.hl7.org/CodeSystem/observation-category",
	"http://hl7.org/fhir/ValueSet/observation-vitalsignresult":      "http://loinc.org",
	"http://hl7.org/fhir/us/core/ValueSet/us-core-vital-signs":      "http://loinc.org",
	"http://hl7.org/fhir/ValueSet/condition-code":                   "http://snomed.info/sct",
	"http://hl7.org/fhir/us/core/ValueSet/us-core-condition-code":   "http://snomed.info/sct",
	"http://hl7.org/fhir/us/core/ValueSet/us-core-procedure-code":   "http://snomed.info/sct",
	"http://hl7.org/fhir/us/core/ValueSet/us-core-medication-codes": "http://www.nlm.nih.gov/research/umls/rxnorm",
}

// partialBuiltInCodeSystems identifies built-in sample subsets of large external code systems
// where an upstream federated terminology server should be consulted on local misses or expansions.
var partialBuiltInCodeSystems = map[string]bool{
	"http://loinc.org":                            true,
	"http://snomed.info/sct":                      true,
	"http://www.nlm.nih.gov/research/umls/rxnorm": true,
}

// SetTerminologyClient configures an optional federated FHIR R4 terminology client
// used as a fallback when a ValueSet or CodeSystem is not completely defined locally.
func (s *Server) SetTerminologyClient(c *txclient.Client) {
	s.txClient = c
}

// TerminologyClient returns the configured federated terminology client, or nil if disabled.
func (s *Server) TerminologyClient() *txclient.Client {
	return s.txClient
}

func (s *Server) writeTerminologyResourceResponse(w http.ResponseWriter, r *http.Request, resType string, out map[string]any) {
	if okProto, protoCT := wantsProtoResponse(r); okProto {
		if md, ok := s.protoRegistry[resType]; ok && md != nil {
			if rawJSON, err := json.Marshal(out); err == nil {
				if normJSON, err := fhirutil.NormalizeFHIRJSONToProtoJSON(md, rawJSON); err == nil {
					msg := dynamicpb.NewMessage(md)
					unmarshaler := protojson.UnmarshalOptions{DiscardUnknown: true}
					if err := unmarshaler.Unmarshal(normJSON, msg); err == nil {
						if protoBytes, err := proto.Marshal(msg); err == nil {
							w.Header().Set("Content-Type", protoCT)
							w.Header().Set("X-Flint-Wire-Format", "google.fhir.r4.proto3")
							w.Header().Set("X-Flint-Storage-Model", "zero-json-proto3")
							w.Header().Set("X-Flint-Execution-Mode", "zero-json-protoreflect")
							w.WriteHeader(http.StatusOK)
							if r == nil || r.Method != http.MethodHead {
								_, _ = w.Write(protoBytes)
							}
							return
						}
					}
				}
			}
		}
	}
	if okXML, _ := wantsXMLResponse(r); okXML && writeFHIRXMLMap(w, r, http.StatusOK, out) {
		return
	}
	w.Header().Set("Content-Type", "application/fhir+json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r == nil || r.Method != http.MethodHead {
		_ = json.NewEncoder(w).Encode(out)
	}
}

func (s *Server) resolveValueSetConcepts(ctx context.Context, tenant, vsID, vsURL string, inlineVS map[string]any) (string, string, []terminologyConcept, error) {
	return s.resolveValueSetConceptsWithDepth(ctx, tenant, vsID, vsURL, inlineVS, 0, true)
}

func (s *Server) resolveLocalValueSetConcepts(ctx context.Context, tenant, vsID, vsURL string, inlineVS map[string]any) (string, string, []terminologyConcept, error) {
	return s.resolveValueSetConceptsWithDepth(ctx, tenant, vsID, vsURL, inlineVS, 0, false)
}

func (s *Server) resolveValueSetConceptsWithDepth(ctx context.Context, tenant, vsID, vsURL string, inlineVS map[string]any, depth int, allowFederation bool) (string, string, []terminologyConcept, error) {
	meta, concepts, evalErr := s.evaluateValueSetFull(ctx, tenant, vsID, vsURL, inlineVS, depth, allowFederation)
	if evalErr != nil {
		return "", "", nil, evalErr
	}
	return firstNonEmpty(meta.URL, vsURL), meta.Name, concepts, nil
}

func stripCanonicalVersion(u string) string {
	u = strings.TrimSpace(u)
	if pipe := strings.IndexByte(u, '|'); pipe != -1 {
		return strings.TrimSpace(u[:pipe])
	}
	return u
}

func extractConceptsFromValueSetMap(vsMap map[string]any) []terminologyConcept {
	if vsMap == nil {
		return nil
	}
	exp, ok := vsMap["expansion"].(map[string]any)
	if !ok {
		return nil
	}
	var rawContains []any
	if list, isSlice := exp["contains"].([]any); isSlice {
		rawContains = list
	} else if typedList, isTyped := exp["contains"].([]map[string]any); isTyped {
		rawContains = make([]any, len(typedList))
		for i := range typedList {
			rawContains[i] = typedList[i]
		}
	}
	var concepts []terminologyConcept
	var walk func(items []any)
	walk = func(items []any) {
		for _, c := range items {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			sys, _ := cm["system"].(string)
			code, _ := cm["code"].(string)
			disp, _ := cm["display"].(string)
			abstract, _ := cm["abstract"].(bool)
			if code != "" && !abstract {
				concepts = append(concepts, terminologyConcept{System: sys, Code: code, Display: disp})
			}
			if nested, hasNested := cm["contains"].([]any); hasNested {
				walk(nested)
			}
		}
	}
	walk(rawContains)
	return concepts
}

func (s *Server) loadLocalValueSetMap(ctx context.Context, tenant, vsID, vsURL string, inlineVS map[string]any) (map[string]any, string, error) {
	if inlineVS != nil {
		return inlineVS, vsURL, nil
	}
	if vsID != "" && s.store != nil {
		rec, err := s.store.ReadResourceWithMeta(ctx, tenant, "ValueSet", vsID)
		if err == nil {
			if m, mErr := s.protoToFHIRMapWithMeta("ValueSet", rec.ResourceProto, rec.ResVersion, rec.LastUpdated); mErr == nil {
				return m, vsURL, nil
			}
		} else if igVS := s.lookupIGValueSet(vsID, vsURL); igVS != nil {
			return igVS, vsURL, nil
		} else {
			for _, candURL := range []string{"http://hl7.org/fhir/ValueSet/" + vsID, "http://hl7.org/fhir/us/core/ValueSet/" + vsID} {
				if _, ok := builtInValueSetToCodeSystem[candURL]; ok {
					return nil, candURL, nil
				}
			}
			if vsURL == "" {
				return nil, "", err
			}
		}
	} else if vsURL != "" && s.store != nil {
		lookupURL := vsURL
		reqVersion := ""
		if pipe := strings.IndexByte(lookupURL, '|'); pipe != -1 {
			reqVersion = strings.TrimSpace(lookupURL[pipe+1:])
			lookupURL = strings.TrimSpace(lookupURL[:pipe])
		}
		sr, err := s.store.Search(ctx, store.SearchParams{
			TenantID: tenant,
			ResType:  "ValueSet",
			URIs:     map[string]string{"url": lookupURL},
			Count:    5,
		})
		if err != nil || len(sr.Matches) == 0 {
			sr, err = s.store.Search(ctx, store.SearchParams{
				TenantID: tenant,
				ResType:  "ValueSet",
				Tokens:   map[string]string{"url": lookupURL},
				Count:    5,
			})
		}
		if err == nil && len(sr.Matches) > 0 {
			for _, res := range sr.Matches {
				if m, convErr := s.protoToFHIRMapWithMeta("ValueSet", res.ResourceProto, res.ResVersion, res.LastUpdated); convErr == nil {
					mv, _ := m["version"].(string)
					if reqVersion == "" || strings.TrimSpace(mv) == "" || strings.TrimSpace(mv) == reqVersion {
						return m, vsURL, nil
					}
				}
			}
		}
	}
	if igVS := s.lookupIGValueSet(vsID, vsURL); igVS != nil {
		return igVS, vsURL, nil
	}
	return nil, vsURL, nil
}

func (s *Server) isCompleteLocalCodeSystem(ctx context.Context, tenant, csID, systemURL string) bool {
	isCSMapComplete := func(csMap map[string]any) bool {
		if csMap == nil {
			return false
		}
		content, _ := csMap["content"].(string)
		content = strings.ToLower(strings.TrimSpace(content))
		if content == "not-present" || content == "fragment" || content == "example" {
			return false
		}
		concepts, hasConcepts := csMap["concept"].([]any)
		return hasConcepts && len(concepts) > 0
	}

	if csID != "" && s.store != nil {
		if rec, err := s.store.ReadResourceWithMeta(ctx, tenant, "CodeSystem", csID); err == nil {
			if m, mErr := s.protoToFHIRMapWithMeta("CodeSystem", rec.ResourceProto, rec.ResVersion, rec.LastUpdated); mErr == nil && isCSMapComplete(m) {
				return true
			}
		}
	}
	baseURL := stripCanonicalVersion(systemURL)
	if baseURL != "" && s.store != nil {
		if sr, err := s.store.Search(ctx, store.SearchParams{
			TenantID: tenant,
			ResType:  "CodeSystem",
			URIs:     map[string]string{"url": baseURL},
			Count:    5,
		}); err == nil && sr != nil {
			for _, res := range sr.Matches {
				if m, mErr := s.protoToFHIRMapWithMeta("CodeSystem", res.ResourceProto, res.ResVersion, res.LastUpdated); mErr == nil && isCSMapComplete(m) {
					return true
				}
			}
		}
	}
	if igCS := s.lookupIGCodeSystem(csID, systemURL); isCSMapComplete(igCS) {
		return true
	}
	if baseURL != "" {
		if _, ok := builtInCodeSystems[baseURL]; ok {
			return !partialBuiltInCodeSystems[baseURL]
		}
	}
	return false
}

func (s *Server) valueSetNeedsExternalFederation(ctx context.Context, tenant, vsID, vsURL string, inlineVS map[string]any) (map[string]any, bool) {
	vsMap, canonURL, err := s.loadLocalValueSetMap(ctx, tenant, vsID, vsURL, inlineVS)
	if err != nil {
		return nil, vsURL != ""
	}
	if canonURL != "" {
		vsURL = canonURL
	}
	if vsMap != nil {
		return vsMap, s.valueSetMapNeedsExternalFederation(ctx, tenant, vsMap, 0)
	}
	baseURL := stripCanonicalVersion(vsURL)
	if baseURL == "" {
		return nil, false
	}
	targetCS := builtInValueSetToCodeSystem[baseURL]
	if targetCS == "" {
		targetCS = baseURL
	}
	if _, ok := builtInCodeSystems[targetCS]; ok {
		return nil, partialBuiltInCodeSystems[targetCS]
	}
	return nil, true
}

func (s *Server) valueSetMapNeedsExternalFederation(ctx context.Context, tenant string, vsMap map[string]any, depth int) bool {
	if vsMap == nil || depth > 5 {
		return false
	}
	if len(extractConceptsFromValueSetMap(vsMap)) > 0 {
		return false
	}
	compose, ok := vsMap["compose"].(map[string]any)
	if !ok {
		return false
	}
	checkSets := func(raw any) bool {
		sets, ok := raw.([]any)
		if !ok {
			return false
		}
		for _, item := range sets {
			sm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			sys, _ := sm["system"].(string)
			rawConcepts, _ := sm["concept"].([]any)
			rawFilters, _ := sm["filter"].([]any)
			if sys != "" && len(rawConcepts) == 0 && !s.isCompleteLocalCodeSystem(ctx, tenant, "", sys) {
				return true
			}
			if sys != "" && len(rawFilters) > 0 && !s.isCompleteLocalCodeSystem(ctx, tenant, "", sys) {
				return true
			}
			if rawVSList, ok := sm["valueSet"].([]any); ok {
				for _, rv := range rawVSList {
					nestedURL, _ := rv.(string)
					if nestedURL = strings.TrimSpace(nestedURL); nestedURL != "" {
						nestedMap, _, _ := s.loadLocalValueSetMap(ctx, tenant, "", nestedURL, nil)
						if nestedMap != nil {
							if s.valueSetMapNeedsExternalFederation(ctx, tenant, nestedMap, depth+1) {
								return true
							}
						} else {
							baseNested := stripCanonicalVersion(nestedURL)
							tcs := firstNonEmpty(builtInValueSetToCodeSystem[baseNested], baseNested)
							if _, isBuiltIn := builtInCodeSystems[tcs]; !isBuiltIn || partialBuiltInCodeSystems[tcs] {
								return true
							}
						}
					}
				}
			}
		}
		return false
	}
	return checkSets(compose["include"]) || checkSets(compose["exclude"])
}

func (s *Server) expandValueSetViaTxClient(ctx context.Context, params map[string]string, vsID, vsURL string, inlineVS, localVSMap map[string]any) (map[string]any, error) {
	if s.txClient == nil {
		return nil, fmt.Errorf("terminology client not configured")
	}
	if inlineVS != nil {
		return s.txClient.ExpandValueSet(ctx, params, inlineVS)
	}
	targetURL := vsURL
	if targetURL == "" && localVSMap != nil {
		targetURL, _ = localVSMap["url"].(string)
	}
	q := make(map[string]string, len(params)+1)
	for k, v := range params {
		q[k] = v
	}
	if targetURL != "" && q["url"] == "" {
		q["url"] = targetURL
	}
	if q["url"] != "" {
		res, err := s.txClient.ExpandValueSet(ctx, q, nil)
		if err == nil {
			return res, nil
		}
		if ue, ok := txclient.AsUpstreamError(err); ok && ue.IsNotFound() && localVSMap != nil {
			delete(q, "url")
			return s.txClient.ExpandValueSet(ctx, q, localVSMap)
		}
		return nil, err
	}
	if localVSMap != nil {
		return s.txClient.ExpandValueSet(ctx, q, localVSMap)
	}
	return nil, fmt.Errorf("ValueSet %q not found", firstNonEmpty(vsURL, vsID))
}

func (s *Server) validateValueSetViaTxClient(ctx context.Context, params map[string]string, vsURL string, inlineVS, localVSMap map[string]any) (map[string]any, error) {
	if s.txClient == nil {
		return nil, fmt.Errorf("terminology client not configured")
	}
	if inlineVS != nil {
		return s.txClient.ValidateValueSetCode(ctx, params, inlineVS)
	}
	targetURL := vsURL
	if targetURL == "" && localVSMap != nil {
		targetURL, _ = localVSMap["url"].(string)
	}
	q := make(map[string]string, len(params)+1)
	for k, v := range params {
		q[k] = v
	}
	if targetURL != "" && q["url"] == "" {
		q["url"] = targetURL
	}
	if q["url"] != "" {
		res, err := s.txClient.ValidateValueSetCode(ctx, q, nil)
		if err == nil {
			return res, nil
		}
		if ue, ok := txclient.AsUpstreamError(err); ok && ue.IsNotFound() && localVSMap != nil {
			delete(q, "url")
			return s.txClient.ValidateValueSetCode(ctx, q, localVSMap)
		}
		return nil, err
	}
	if localVSMap != nil {
		return s.txClient.ValidateValueSetCode(ctx, q, localVSMap)
	}
	return nil, fmt.Errorf("ValueSet %q not found", vsURL)
}

func (s *Server) writeUpstreamTerminologyError(w http.ResponseWriter, err error) {
	if ue, ok := txclient.AsUpstreamError(err); ok {
		if ue.IsNotFound() {
			writeOperationOutcome(w, http.StatusNotFound, "not-found", ue.Error())
			return
		}
		if ue.StatusCode == http.StatusBadRequest || ue.StatusCode == http.StatusUnprocessableEntity {
			writeOperationOutcome(w, http.StatusBadRequest, "invalid", ue.Error())
			return
		}
		if ue.IsClientError() {
			writeOperationOutcome(w, ue.StatusCode, "processing", ue.Error())
			return
		}
		writeOperationOutcome(w, http.StatusBadGateway, "exception", ue.Error())
		return
	}
	writeOperationOutcome(w, http.StatusBadGateway, "exception", err.Error())
}

func deduplicateTerminologyConcepts(in []terminologyConcept) []terminologyConcept {
	seen := make(map[string]bool, len(in))
	out := make([]terminologyConcept, 0, len(in))
	for _, c := range in {
		if c.Code == "" {
			continue
		}
		key := strings.ToLower(c.System) + "|" + c.Code
		if !seen[key] {
			seen[key] = true
			out = append(out, c)
		}
	}
	return out
}

func intersectTerminologyConcepts(a, b []terminologyConcept) []terminologyConcept {
	var out []terminologyConcept
	for _, ca := range a {
		for _, cb := range b {
			if ca.Code == cb.Code && (ca.System == "" || cb.System == "" || strings.EqualFold(ca.System, cb.System)) {
				merged := ca
				if merged.Display == "" {
					merged.Display = cb.Display
				}
				if merged.System == "" {
					merged.System = cb.System
				}
				out = append(out, merged)
				break
			}
		}
	}
	return out
}

func buildCodeSystemParentsMap(concepts []terminologyConcept) map[string][]string {
	parents := make(map[string][]string, len(concepts))
	for _, c := range concepts {
		if len(c.Parents) > 0 {
			parents[c.Code] = append(parents[c.Code], c.Parents...)
		}
	}
	return parents
}

// codeIsAncestorOrEqual returns true if ancestorCode == code (when allowEqual is true)
// or if ancestorCode is a direct or transitive parent of code in parentsByCode.
func codeIsAncestorOrEqual(ancestorCode, code string, parentsByCode map[string][]string, allowEqual bool) bool {
	if ancestorCode == "" || code == "" {
		return false
	}
	if ancestorCode == code {
		return allowEqual
	}
	visited := map[string]bool{code: true}
	queue := append([]string(nil), parentsByCode[code]...)
	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		if curr == ancestorCode {
			return true
		}
		if visited[curr] {
			continue
		}
		visited[curr] = true
		queue = append(queue, parentsByCode[curr]...)
	}
	return false
}

func (s *Server) resolveCodeSystemConcepts(ctx context.Context, tenant, csID, csURL string) ([]terminologyConcept, string, error) {
	return s.resolveCodeSystemConceptsWithInline(ctx, tenant, csID, csURL, nil)
}

func (s *Server) resolveCodeSystemConceptsWithInline(ctx context.Context, tenant, csID, csURL string, inlineCS map[string]any) ([]terminologyConcept, string, error) {
	meta, concepts, evalErr := s.resolveCodeSystemFull(ctx, tenant, csID, csURL, inlineCS)
	if evalErr != nil {
		return nil, "", evalErr
	}
	return concepts, meta.Name, nil
}

// handleValueSetExpand handles GET/POST /fhir/r4/{tenant}/ValueSet/$expand and /ValueSet/{id}/$expand.
func (s *Server) handleValueSetExpand(w http.ResponseWriter, r *http.Request) {
	tenant := r.PathValue("tenant")
	vsID := r.PathValue("id")
	req := s.extractTerminologyRequest(r, "ValueSet")
	params := req.Values
	inlineVS := req.InlineResource
	vsURL := params["url"]

	if vsID == "" && vsURL == "" && inlineVS == nil {
		writeOperationOutcome(w, http.StatusBadRequest, "required", "ValueSet/$expand requires 'url' parameter, instance id, or inline ValueSet")
		return
	}

	ec := req.evalContext()
	ctx := withTxEvalContext(r.Context(), ec)

	if s.txClient != nil && len(req.TxResources) == 0 {
		localVSMap, needsExt := s.valueSetNeedsExternalFederation(ctx, tenant, vsID, vsURL, inlineVS)
		if needsExt {
			txVS, txErr := s.expandValueSetViaTxClient(ctx, params, vsID, vsURL, inlineVS, localVSMap)
			if txErr == nil && txVS != nil {
				if vsID != "" && txVS["id"] == nil {
					txVS["id"] = vsID
				}
				s.writeTerminologyResourceResponse(w, r, "ValueSet", txVS)
				return
			}
			if ue, ok := txclient.AsUpstreamError(txErr); !ok || !ue.IsTransient() || !s.txClient.FailOpen() {
				s.writeUpstreamTerminologyError(w, txErr)
				return
			}
			// Transient upstream error with FailOpen=true: try local partial fallback if available.
			if vsMeta, concepts, evalErr := s.evaluateValueSetFull(ctx, tenant, vsID, vsURL, inlineVS, 0, false); evalErr == nil && len(concepts) > 0 {
				if vsID != "" && vsMeta.ID == "" {
					vsMeta.ID = vsID
				}
				s.writeTerminologyResourceResponse(w, r, "ValueSet", buildExpansionFromEvaluation(vsMeta, ec, concepts, req))
				return
			}
			s.writeUpstreamTerminologyError(w, txErr)
			return
		}
	}

	vsMeta, concepts, evalErr := s.evaluateValueSetFull(ctx, tenant, vsID, vsURL, inlineVS, 0, false)
	if evalErr != nil {
		writeTxEvalError(w, r, evalErr)
		return
	}
	if !req.Explicit["count"] && len(concepts) > 1000 {
		writeTxEvalError(w, r, &txEvalError{
			HTTPStatus:  http.StatusUnprocessableEntity,
			IssueCode:   "too-costly",
			TxIssueType: "too-costly",
			MessageID:   "VALUESET_TOO_COSTLY",
			Message:     fmt.Sprintf("The value set expansion has too many codes to display (%d); specify count parameter", len(concepts)),
		})
		return
	}
	if vsID != "" && vsMeta.ID == "" {
		vsMeta.ID = vsID
	}
	out := buildExpansionFromEvaluation(vsMeta, ec, concepts, req)
	s.writeTerminologyResourceResponse(w, r, "ValueSet", out)
}

// handleValueSetValidateCode handles GET/POST /fhir/r4/{tenant}/ValueSet/$validate-code and /ValueSet/{id}/$validate-code.
func (s *Server) handleValueSetValidateCode(w http.ResponseWriter, r *http.Request) {
	tenant := r.PathValue("tenant")
	vsID := r.PathValue("id")
	req := s.extractTerminologyRequest(r, "ValueSet")
	vsURL := req.Values["url"]

	if vsID == "" && vsURL == "" && req.InlineResource == nil {
		writeTxEvalError(w, r, &txEvalError{
			HTTPStatus:  http.StatusBadRequest,
			IssueCode:   "required",
			TxIssueType: "invalid-data",
			Message:     "ValueSet/$validate-code requires 'url' parameter, instance id, or inline ValueSet",
		})
		return
	}

	ctx := withTxEvalContext(r.Context(), req.evalContext())
	outParams, evalErr := s.evaluateValidateCode(ctx, tenant, "ValueSet", vsID, vsURL, req.InlineResource, req)
	if evalErr != nil {
		writeTxEvalError(w, r, evalErr)
		return
	}
	s.writeTerminologyResourceResponse(w, r, "Parameters", outParams)
}

func (s *Server) handleValueSetBatchValidateCode(w http.ResponseWriter, r *http.Request) {
	s.handleBatchValidateCodeImpl(w, r, "ValueSet")
}

func (s *Server) handleCodeSystemBatchValidateCode(w http.ResponseWriter, r *http.Request) {
	s.handleBatchValidateCodeImpl(w, r, "CodeSystem")
}

// handleCodeSystemLookup handles GET/POST /fhir/r4/{tenant}/CodeSystem/$lookup and /CodeSystem/{id}/$lookup.
func (s *Server) handleCodeSystemLookup(w http.ResponseWriter, r *http.Request) {
	tenant := r.PathValue("tenant")
	csID := r.PathValue("id")
	req := s.extractTerminologyRequest(r, "CodeSystem")
	params := req.Values
	system := firstNonEmpty(params["system"], params["url"])
	code := params["code"]
	version := params["version"]
	if version != "" && system != "" && !strings.Contains(system, "|") {
		system = system + "|" + version
	}

	if code == "" || (system == "" && csID == "") {
		writeTxEvalError(w, r, &txEvalError{
			HTTPStatus:  http.StatusBadRequest,
			IssueCode:   "required",
			TxIssueType: "invalid-data",
			Message:     "CodeSystem/$lookup requires 'code' and 'system' (or CodeSystem instance id)",
		})
		return
	}

	ec := req.evalContext()
	ctx := withTxEvalContext(r.Context(), ec)
	csMeta, csConcepts, csErr := s.resolveCodeSystemFull(ctx, tenant, csID, system, req.InlineResource)
	var found *terminologyConcept
	if csErr == nil {
		if c, ok := codeExistsInCS(csConcepts, code, csMeta.isCaseSensitive()); ok {
			found = &c
		}
	}
	if found == nil {
		if s.txClient != nil && csID == "" && system != "" && len(req.TxResources) == 0 && !s.isCompleteLocalCodeSystem(ctx, tenant, "", system) {
			txParams, txErr := s.txClient.LookupCode(ctx, params)
			if txErr == nil && txParams != nil {
				s.writeTerminologyResourceResponse(w, r, "Parameters", txParams)
				return
			}
			s.writeUpstreamTerminologyError(w, txErr)
			return
		}
		if csErr != nil {
			writeTxEvalError(w, r, csErr)
			return
		}
		writeTxEvalError(w, r, &txEvalError{
			HTTPStatus:  http.StatusNotFound,
			IssueCode:   "not-found",
			TxIssueType: "invalid-code",
			MessageID:   "Unable_to_find_code__in_system",
			Message:     fmt.Sprintf("code %q not found in CodeSystem %q", code, firstNonEmpty(csMeta.URL, system, csID)),
		})
		return
	}

	var requestedProps []string
	for _, p := range req.Multi["property"] {
		for part := range strings.SplitSeq(p, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				requestedProps = appendUniqueString(requestedProps, trimmed)
			}
		}
	}
	out := formatLookupOutput(csMeta, *found, requestedProps, ec.DisplayLanguage, csConcepts, ec.UsedSupplements)
	s.writeTerminologyResourceResponse(w, r, "Parameters", out)
}

// handleCodeSystemValidateCode handles GET/POST /fhir/r4/{tenant}/CodeSystem/$validate-code and /CodeSystem/{id}/$validate-code
// per HL7 FHIR R4 OperationDefinition/CodeSystem-validate-code.
func (s *Server) handleCodeSystemValidateCode(w http.ResponseWriter, r *http.Request) {
	tenant := r.PathValue("tenant")
	csID := r.PathValue("id")
	req := s.extractTerminologyRequest(r, "CodeSystem")
	systemURL := firstNonEmpty(req.Values["url"], req.Values["system"])

	ctx := withTxEvalContext(r.Context(), req.evalContext())
	outParams, evalErr := s.evaluateValidateCode(ctx, tenant, "CodeSystem", csID, systemURL, req.InlineResource, req)
	if evalErr != nil {
		writeTxEvalError(w, r, evalErr)
		return
	}
	s.writeTerminologyResourceResponse(w, r, "Parameters", outParams)
}

// handleCodeSystemSubsumes handles GET/POST /fhir/r4/{tenant}/CodeSystem/$subsumes and /CodeSystem/{id}/$subsumes
// per HL7 FHIR R4 OperationDefinition/CodeSystem-subsumes.
func (s *Server) handleCodeSystemSubsumes(w http.ResponseWriter, r *http.Request) {
	tenant := r.PathValue("tenant")
	csID := r.PathValue("id")
	req := s.extractTerminologyRequest(r, "CodeSystem")
	params := req.Values
	inlineRes := req.InlineResource
	systemURL := firstNonEmpty(params["system"], params["url"])
	codeA := params["codeA"]
	codeB := params["codeB"]

	if req.CodingA != nil && req.CodingB != nil {
		sysA := strField(req.CodingA, "system")
		sysB := strField(req.CodingB, "system")
		if systemURL == "" {
			systemURL = firstNonEmpty(sysA, sysB)
		}
	}

	if csID == "" && systemURL == "" && inlineRes == nil {
		writeTxEvalError(w, r, &txEvalError{
			HTTPStatus:  http.StatusBadRequest,
			IssueCode:   "invalid",
			TxIssueType: "invalid-data",
			MessageID:   "SUBSUMPTION_NO_SYSTEM",
			Message:     "CodeSystem/$subsumes requires 'system' parameter or CodeSystem instance id",
		})
		return
	}
	if codeA == "" || codeB == "" {
		writeTxEvalError(w, r, &txEvalError{
			HTTPStatus:  http.StatusBadRequest,
			IssueCode:   "required",
			TxIssueType: "invalid-data",
			Message:     "CodeSystem/$subsumes requires 'codeA' and 'codeB' (or 'codingA' and 'codingB') parameters",
		})
		return
	}

	if ver := params["version"]; ver != "" && systemURL != "" && !strings.Contains(systemURL, "|") {
		systemURL = systemURL + "|" + ver
	}
	ec := req.evalContext()
	ctx := withTxEvalContext(r.Context(), ec)
	csMeta, csConcepts, csErr := s.resolveCodeSystemFull(ctx, tenant, csID, systemURL, inlineRes)
	var conceptA, conceptB terminologyConcept
	var foundA, foundB bool
	if csErr == nil {
		conceptA, foundA = codeExistsInCS(csConcepts, codeA, csMeta.isCaseSensitive())
		conceptB, foundB = codeExistsInCS(csConcepts, codeB, csMeta.isCaseSensitive())
	}

	if s.txClient != nil && csID == "" && inlineRes == nil && len(req.TxResources) == 0 && !s.isCompleteLocalCodeSystem(ctx, tenant, "", systemURL) {
		if csErr != nil || !foundA || !foundB || partialBuiltInCodeSystems[stripCanonicalVersion(systemURL)] {
			txParams, txErr := s.txClient.Subsumes(ctx, params, nil)
			if txErr == nil && txParams != nil {
				s.writeTerminologyResourceResponse(w, r, "Parameters", txParams)
				return
			}
			if ue, ok := txclient.AsUpstreamError(txErr); !ok || !ue.IsTransient() || !s.txClient.FailOpen() || csErr != nil || !foundA || !foundB {
				s.writeUpstreamTerminologyError(w, txErr)
				return
			}
		}
	}

	if csErr != nil {
		writeTxEvalError(w, r, csErr)
		return
	}
	if !foundA || !foundB {
		missing := codeA
		if foundA {
			missing = codeB
		}
		writeTxEvalError(w, r, &txEvalError{
			HTTPStatus:  http.StatusBadRequest,
			IssueCode:   "code-invalid",
			TxIssueType: "invalid-code",
			MessageID:   "Unknown_Code_in_Version",
			Message:     fmt.Sprintf("code %q is not valid in CodeSystem %q", missing, firstNonEmpty(csMeta.URL, systemURL, csID)),
		})
		return
	}

	parentsMap := buildCodeSystemParentsMap(csConcepts)
	outcome := "not-subsumed"
	// The hierarchy is keyed by the stored codes, which differ in case from the request in a case-insensitive system.
	if conceptA.Code == conceptB.Code {
		outcome = "equivalent"
	} else if codeIsAncestorOrEqual(conceptA.Code, conceptB.Code, parentsMap, false) {
		outcome = "subsumes"
	} else if codeIsAncestorOrEqual(conceptB.Code, conceptA.Code, parentsMap, false) {
		outcome = "subsumed-by"
	}

	s.writeTerminologyResourceResponse(w, r, "Parameters", map[string]any{
		"resourceType": "Parameters",
		"parameter": []map[string]any{
			{"name": "outcome", "valueCode": outcome},
		},
	})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

type conceptMapEntry struct {
	SourceSystem string
	SourceCode   string
	SourceDisp   string
	TargetSystem string
	TargetCode   string
	TargetDisp   string
	Equivalence  string
	MapURL       string
}

var builtInConceptMaps = []conceptMapEntry{
	{
		SourceSystem: "http://snomed.info/sct",
		SourceCode:   "38341003",
		SourceDisp:   "Hypertensive disorder, systemic arterial",
		TargetSystem: "http://hl7.org/fhir/sid/icd-10-cm",
		TargetCode:   "I10",
		TargetDisp:   "Essential (primary) hypertension",
		Equivalence:  "equivalent",
		MapURL:       "http://hl7.org/fhir/ConceptMap/cm-snomed-to-icd10",
	},
	{
		SourceSystem: "http://snomed.info/sct",
		SourceCode:   "59621000",
		SourceDisp:   "Essential hypertension",
		TargetSystem: "http://hl7.org/fhir/sid/icd-10-cm",
		TargetCode:   "I10",
		TargetDisp:   "Essential (primary) hypertension",
		Equivalence:  "equivalent",
		MapURL:       "http://hl7.org/fhir/ConceptMap/cm-snomed-to-icd10",
	},
	{
		SourceSystem: "http://snomed.info/sct",
		SourceCode:   "44054006",
		SourceDisp:   "Diabetes mellitus type 2",
		TargetSystem: "http://hl7.org/fhir/sid/icd-10-cm",
		TargetCode:   "E11.9",
		TargetDisp:   "Type 2 diabetes mellitus without complications",
		Equivalence:  "equivalent",
		MapURL:       "http://hl7.org/fhir/ConceptMap/cm-snomed-to-icd10",
	},
	{
		SourceSystem: "http://snomed.info/sct",
		SourceCode:   "73211009",
		SourceDisp:   "Diabetes mellitus",
		TargetSystem: "http://hl7.org/fhir/sid/icd-10-cm",
		TargetCode:   "E11.9",
		TargetDisp:   "Type 2 diabetes mellitus without complications",
		Equivalence:  "wider",
		MapURL:       "http://hl7.org/fhir/ConceptMap/cm-snomed-to-icd10",
	},
	{
		SourceSystem: "http://snomed.info/sct",
		SourceCode:   "195967001",
		SourceDisp:   "Asthma",
		TargetSystem: "http://hl7.org/fhir/sid/icd-10-cm",
		TargetCode:   "J45.909",
		TargetDisp:   "Unspecified asthma, uncomplicated",
		Equivalence:  "equivalent",
		MapURL:       "http://hl7.org/fhir/ConceptMap/cm-snomed-to-icd10",
	},
	{
		SourceSystem: "http://loinc.org",
		SourceCode:   "8867-4",
		SourceDisp:   "Heart rate",
		TargetSystem: "http://snomed.info/sct",
		TargetCode:   "364075005",
		TargetDisp:   "Heart rate",
		Equivalence:  "equivalent",
		MapURL:       "http://hl7.org/fhir/ConceptMap/cm-loinc-to-snomed",
	},
	{
		SourceSystem: "http://loinc.org",
		SourceCode:   "85354-9",
		SourceDisp:   "Blood pressure panel with all children optional",
		TargetSystem: "http://snomed.info/sct",
		TargetCode:   "75367002",
		TargetDisp:   "Blood pressure",
		Equivalence:  "equivalent",
		MapURL:       "http://hl7.org/fhir/ConceptMap/cm-loinc-to-snomed",
	},
	{
		SourceSystem: "http://loinc.org",
		SourceCode:   "4548-4",
		SourceDisp:   "Hemoglobin A1c/Hemoglobin.total in Blood",
		TargetSystem: "http://snomed.info/sct",
		TargetCode:   "43396009",
		TargetDisp:   "Hemoglobin A1c measurement",
		Equivalence:  "equivalent",
		MapURL:       "http://hl7.org/fhir/ConceptMap/cm-loinc-to-snomed",
	},
}

// handleConceptMapTranslate handles GET/POST /fhir/r4/{tenant}/ConceptMap/$translate and /ConceptMap/{id}/$translate
// per HL7 FHIR R4 OperationDefinition/ConceptMap-translate.
func (s *Server) handleConceptMapTranslate(w http.ResponseWriter, r *http.Request) {
	tenant := r.PathValue("tenant")
	cmID := r.PathValue("id")
	req := s.extractTerminologyRequest(r, "ConceptMap")
	s.handleConceptMapTranslateFull(w, r, tenant, cmID, req)
}

// ExpandTerminologySearchParams resolves terminology-aware token search modifiers
// (:in, :not-in, :below, :above) across direct and chained token search parameters,
// rewriting them into spidx_token-compatible filters.
func (s *Server) ExpandTerminologySearchParams(ctx context.Context, tenant string, params *store.SearchParams) error {
	return s.expandTerminologySearchParams(ctx, tenant, params)
}

// expandTerminologySearchParams resolves terminology-aware token search modifiers
// (:in, :not-in, :below, :above) across direct and chained token search parameters,
// rewriting them into spidx_token-compatible filters.
func (s *Server) expandTerminologySearchParams(ctx context.Context, tenant string, params *store.SearchParams) error {
	if params == nil {
		return nil
	}

	if len(params.TokenFilters) > 0 {
		newFilters := make(map[string][]string, len(params.TokenFilters))
		newTokens := make(map[string]string, len(params.Tokens))
		for spKey, filterVals := range params.TokenFilters {
			baseName := spKey
			mod := ""
			if colonIdx := strings.IndexByte(spKey, ':'); colonIdx != -1 {
				baseName = spKey[:colonIdx]
				mod = strings.ToLower(strings.TrimSpace(spKey[colonIdx+1:]))
			}
			switch mod {
			case "in", "not-in", "below", "above":
				for _, rawVal := range filterVals {
					rewrittenKey, rewrittenVal, err := s.expandSingleTerminologyTokenValue(ctx, tenant, baseName, mod, rawVal)
					if err != nil {
						return err
					}
					if rewrittenKey != "" && rewrittenVal != "" {
						newFilters[rewrittenKey] = append(newFilters[rewrittenKey], rewrittenVal)
						if _, exists := newTokens[rewrittenKey]; !exists {
							newTokens[rewrittenKey] = rewrittenVal
						}
					}
				}
			default:
				newFilters[spKey] = append(newFilters[spKey], filterVals...)
				if v, ok := params.Tokens[spKey]; ok {
					newTokens[spKey] = v
				} else if len(filterVals) > 0 {
					newTokens[spKey] = filterVals[0]
				}
			}
		}
		params.TokenFilters = newFilters
		params.Tokens = newTokens
	}

	for i := range params.Chained {
		ch := &params.Chained[i]
		mod := strings.ToLower(strings.TrimSpace(ch.TargetModifier))
		if ch.ParamType == "token" && (mod == "in" || mod == "not-in" || mod == "below" || mod == "above") {
			rewrittenKey, rewrittenVal, err := s.expandSingleTerminologyTokenValue(ctx, tenant, ch.TargetParam, mod, ch.Value)
			if err != nil {
				return err
			}
			if strings.HasSuffix(rewrittenKey, ":not") {
				ch.TargetModifier = "not"
			} else {
				ch.TargetModifier = ""
			}
			ch.Value = rewrittenVal
		}
	}

	for i := range params.Filters {
		if err := s.expandFilterExprTerminology(ctx, tenant, &params.Filters[i]); err != nil {
			return err
		}
	}

	return nil
}

func (s *Server) expandFilterExprTerminology(ctx context.Context, tenant string, expr *store.FilterExpr) error {
	if expr == nil {
		return nil
	}
	switch expr.Kind {
	case "and", "or", "not":
		for i := range expr.Children {
			if err := s.expandFilterExprTerminology(ctx, tenant, &expr.Children[i]); err != nil {
				return err
			}
		}
	case "param":
		op := strings.ToLower(strings.TrimSpace(expr.Op))
		var mod string
		switch op {
		case "in":
			mod = "in"
		case "ni":
			mod = "not-in"
		case "ss":
			mod = "above"
		case "sb":
			mod = "below"
		default:
			return nil
		}
		_, rewrittenVal, err := s.expandSingleTerminologyTokenValue(ctx, tenant, expr.Param, mod, expr.Value)
		if err != nil {
			return err
		}
		if op == "ni" {
			expr.Op = "ne"
		} else {
			expr.Op = "eq"
		}
		expr.Value = rewrittenVal
	}
	return nil
}

func (s *Server) expandSingleTerminologyTokenValue(ctx context.Context, tenant, baseName, modifier, rawVal string) (string, string, error) {
	switch modifier {
	case "in", "not-in":
		var tokens []string
		seen := make(map[string]bool)
		addTok := func(t string) {
			if t != "" && !seen[t] {
				seen[t] = true
				tokens = append(tokens, t)
			}
		}
		for part := range strings.SplitSeq(rawVal, ",") {
			vsRef := strings.TrimSpace(part)
			if vsRef == "" {
				continue
			}
			vsID := ""
			vsURL := ""
			if strings.HasPrefix(vsRef, "http://") || strings.HasPrefix(vsRef, "https://") || strings.HasPrefix(vsRef, "urn:") {
				vsURL = vsRef
			} else if strings.HasPrefix(vsRef, "ValueSet/") {
				vsID = strings.TrimPrefix(vsRef, "ValueSet/")
			} else {
				vsID = vsRef
				vsURL = vsRef
			}
			_, _, concepts, err := s.resolveValueSetConcepts(ctx, tenant, vsID, vsURL, nil)
			if err != nil && vsID != "" && vsURL != "" {
				_, _, concepts, err = s.resolveValueSetConcepts(ctx, tenant, "", vsURL, nil)
			}
			if err != nil {
				return "", "", fmt.Errorf("invalid :%s ValueSet %q: %w", modifier, vsRef, err)
			}
			for _, c := range concepts {
				if c.Code == "" {
					continue
				}
				if c.System != "" {
					addTok(c.System + "|" + c.Code)
				}
				if c.System == "" || baseName == "gender" || baseName == "status" || baseName == "clinical-status" || baseName == "verification-status" || baseName == "category" {
					addTok(c.Code)
				}
			}
		}
		if modifier == "in" {
			if len(tokens) == 0 {
				return baseName, "__empty_valueset__|__none__", nil
			}
			return baseName, strings.Join(tokens, ","), nil
		}
		if len(tokens) == 0 {
			return "", "", nil
		}
		return baseName + ":not", strings.Join(tokens, ","), nil

	case "below", "above":
		var tokens []string
		seen := make(map[string]bool)
		addTok := func(t string) {
			if t != "" && !seen[t] {
				seen[t] = true
				tokens = append(tokens, t)
			}
		}
		for part := range strings.SplitSeq(rawVal, ",") {
			item := strings.TrimSpace(part)
			if item == "" {
				continue
			}
			addTok(item)
			var sys, code string
			if p := strings.SplitN(item, "|", 2); len(p) == 2 {
				sys = strings.TrimSpace(p[0])
				code = strings.TrimSpace(p[1])
			} else {
				code = item
			}
			if sys == "" {
				switch baseName {
				case "clinical-status":
					sys = "http://terminology.hl7.org/CodeSystem/condition-clinical"
				case "gender":
					sys = "http://hl7.org/fhir/administrative-gender"
				case "status":
					sys = "http://hl7.org/fhir/observation-status"
				}
			}
			if sys != "" && code != "" {
				if concepts, _, err := s.resolveCodeSystemConcepts(ctx, tenant, "", sys); err == nil && len(concepts) > 0 {
					parentsByCode := make(map[string][]string, len(concepts))
					for _, c := range concepts {
						if len(c.Parents) > 0 {
							parentsByCode[c.Code] = c.Parents
						}
					}
					for _, c := range concepts {
						matched := false
						if modifier == "below" {
							matched = codeIsAncestorOrEqual(code, c.Code, parentsByCode, true)
						} else {
							matched = codeIsAncestorOrEqual(c.Code, code, parentsByCode, true)
						}
						if matched {
							if c.System != "" {
								addTok(c.System + "|" + c.Code)
							}
							if !strings.Contains(item, "|") || baseName == "clinical-status" || baseName == "status" || baseName == "gender" {
								addTok(c.Code)
							}
						}
					}
				}
			}
		}
		return baseName, strings.Join(tokens, ","), nil
	}
	return baseName, rawVal, nil
}

type closureConceptEntry struct {
	System         string
	Code           string
	Display        string
	AddedAtVersion int
}

type closureTableState struct {
	Version     int
	Concepts    []closureConceptEntry
	TxResources []map[string]any
}

var (
	closureTablesMu sync.Mutex
	closureTables   = map[string]*closureTableState{}
)

// handleClosure handles POST /fhir/r4/{tenant}/$closure per HL7 FHIR R4 OperationDefinition/ConceptMap-closure (§4.8.15.6).
// Maintains a stateful transitive concept subsumption closure table identified by 'name',
// accepting new 'concept' Codings and/or a 'version' resynchronization parameter and returning a ConceptMap.
func (s *Server) handleClosure(w http.ResponseWriter, r *http.Request) {
	tenant := strings.TrimSpace(r.PathValue("tenant"))
	if tenant == "" {
		tenant = "default"
	}
	q := r.URL.Query()
	name := strings.TrimSpace(q.Get("name"))
	reqVersion := strings.TrimSpace(q.Get("version"))
	resetFlag := strings.EqualFold(strings.TrimSpace(q.Get("reset")), "true")
	disposeFlag := strings.EqualFold(strings.TrimSpace(q.Get("dispose")), "true")
	var inputConcepts []terminologyConcept
	var closureTxResources []map[string]any

	for _, rawC := range q["concept"] {
		for part := range strings.SplitSeq(rawC, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				continue
			}
			if p := strings.SplitN(trimmed, "|", 2); len(p) == 2 {
				inputConcepts = append(inputConcepts, terminologyConcept{
					System: strings.TrimSpace(p[0]),
					Code:   strings.TrimSpace(p[1]),
				})
			} else {
				inputConcepts = append(inputConcepts, terminologyConcept{
					System: "http://snomed.info/sct",
					Code:   trimmed,
				})
			}
		}
	}

	if r.Body != nil && r.ContentLength != 0 {
		body, err := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024))
		if err != nil {
			writeOperationOutcome(w, http.StatusBadRequest, "invalid", "failed to read $closure request body")
			return
		}
		if len(strings.TrimSpace(string(body))) > 0 {
			var raw map[string]any
			if isProtoContentType(r) {
				var pErr error
				raw, pErr = s.protoToFHIRMapWithMeta("Parameters", body, 0, time.Time{})
				if pErr != nil {
					writeOperationOutcome(w, http.StatusBadRequest, "invalid", fmt.Sprintf("invalid Proto3 Parameters in $closure request: %v", pErr))
					return
				}
			} else if isXMLContentType(r) {
				var xmlErr error
				raw, xmlErr = decodeXMLBodyToFHIRMap(body)
				if xmlErr != nil {
					writeOperationOutcome(w, http.StatusBadRequest, "invalid", fmt.Sprintf("invalid XML in $closure request: %v", xmlErr))
					return
				}
			} else if err := json.Unmarshal(body, &raw); err != nil {
				writeOperationOutcome(w, http.StatusBadRequest, "invalid", fmt.Sprintf("invalid JSON in $closure request: %v", err))
				return
			}
			if rt, _ := raw["resourceType"].(string); rt != "" && rt != "Parameters" {
				writeOperationOutcome(w, http.StatusBadRequest, "invalid", fmt.Sprintf("$closure body must be a Parameters resource (got %q)", rt))
				return
			}
			if paramsArr, ok := raw["parameter"].([]any); ok {
				for _, rawP := range paramsArr {
					pm, ok := rawP.(map[string]any)
					if !ok {
						continue
					}
					pName, _ := pm["name"].(string)
					switch pName {
					case "name":
						if name == "" {
							for _, k := range []string{"valueString", "valueCode", "valueId"} {
								if v, ok := pm[k].(string); ok && strings.TrimSpace(v) != "" {
									name = strings.TrimSpace(v)
									break
								}
							}
						}
					case "version":
						if reqVersion == "" {
							for _, k := range []string{"valueId", "valueString", "valueCode"} {
								if v, ok := pm[k].(string); ok && strings.TrimSpace(v) != "" {
									reqVersion = strings.TrimSpace(v)
									break
								}
							}
						}
					case "reset":
						if bVal, ok := pm["valueBoolean"].(bool); ok {
							resetFlag = bVal
						}
					case "dispose":
						if bVal, ok := pm["valueBoolean"].(bool); ok {
							disposeFlag = bVal
						}
					case "tx-resource":
						if resMap, ok := pm["resource"].(map[string]any); ok {
							closureTxResources = append(closureTxResources, resMap)
						}
					case "concept":
						if cm, ok := pm["valueCoding"].(map[string]any); ok {
							sys, _ := cm["system"].(string)
							code, _ := cm["code"].(string)
							disp, _ := cm["display"].(string)
							if strings.TrimSpace(code) != "" {
								if strings.TrimSpace(sys) == "" {
									sys = "http://snomed.info/sct"
								}
								inputConcepts = append(inputConcepts, terminologyConcept{
									System:  strings.TrimSpace(sys),
									Code:    strings.TrimSpace(code),
									Display: strings.TrimSpace(disp),
								})
							}
						} else if sVal, ok := pm["valueString"].(string); ok && strings.TrimSpace(sVal) != "" {
							if p := strings.SplitN(strings.TrimSpace(sVal), "|", 2); len(p) == 2 {
								inputConcepts = append(inputConcepts, terminologyConcept{
									System: strings.TrimSpace(p[0]),
									Code:   strings.TrimSpace(p[1]),
								})
							}
						}
					}
				}
			}
		}
	}

	if name == "" {
		writeOperationOutcome(w, http.StatusBadRequest, "required", "$closure requires 'name' parameter")
		return
	}

	tableKey := tenant + "/" + name
	closureTablesMu.Lock()
	if disposeFlag {
		delete(closureTables, tableKey)
		closureTablesMu.Unlock()
		s.writeTerminologyResourceResponse(w, r, "ConceptMap", map[string]any{
			"resourceType": "ConceptMap",
			"id":           name,
			"url":          fmt.Sprintf("http://flint.fhir.org/ConceptMap/%s", name),
			"version":      "0",
			"name":         name,
			"status":       "active",
			"experimental": true,
			"date":         time.Now().UTC().Format(time.RFC3339),
		})
		return
	}
	state, exists := closureTables[tableKey]
	if resetFlag {
		state = &closureTableState{Version: 0, TxResources: closureTxResources}
		closureTables[tableKey] = state
	} else if !exists {
		state = &closureTableState{Version: 1, TxResources: closureTxResources}
		closureTables[tableKey] = state
	} else if len(closureTxResources) > 0 {
		state.TxResources = append(state.TxResources, closureTxResources...)
	}

	minVersionFilter := 0
	if reqVersion != "" {
		vNum, err := strconv.Atoi(reqVersion)
		if err != nil || vNum < 0 {
			closureTablesMu.Unlock()
			writeOperationOutcome(w, http.StatusBadRequest, "invalid", fmt.Sprintf("invalid $closure version %q", reqVersion))
			return
		}
		if vNum == 0 {
			// Re-initialize / full resync from version 1
			minVersionFilter = 1
		} else {
			minVersionFilter = vNum + 1
		}
	} else if len(inputConcepts) > 0 {
		hasNewConcept := false
		for _, ic := range inputConcepts {
			found := false
			for i := range state.Concepts {
				if strings.EqualFold(state.Concepts[i].System, ic.System) && strings.EqualFold(state.Concepts[i].Code, ic.Code) {
					found = true
					break
				}
			}
			if !found {
				hasNewConcept = true
				break
			}
		}
		if hasNewConcept {
			state.Version++
			minVersionFilter = state.Version
		}
	}

	curVersion := state.Version
	for _, ic := range inputConcepts {
		alreadyPresent := false
		for i := range state.Concepts {
			if strings.EqualFold(state.Concepts[i].System, ic.System) && strings.EqualFold(state.Concepts[i].Code, ic.Code) {
				alreadyPresent = true
				break
			}
		}
		if !alreadyPresent {
			state.Concepts = append(state.Concepts, closureConceptEntry{
				System:         ic.System,
				Code:           ic.Code,
				Display:        ic.Display,
				AddedAtVersion: curVersion,
			})
		}
	}

	snapshot := make([]closureConceptEntry, len(state.Concepts))
	copy(snapshot, state.Concepts)
	tableTxRes := append([]map[string]any(nil), state.TxResources...)
	closureTablesMu.Unlock()

	// Group snapshot concepts by system and compute subsumption pairs
	bySystem := make(map[string][]closureConceptEntry)
	var systemOrder []string
	for _, c := range snapshot {
		if _, seen := bySystem[c.System]; !seen {
			systemOrder = append(systemOrder, c.System)
		}
		bySystem[c.System] = append(bySystem[c.System], c)
	}

	closureCtx := r.Context()
	if len(tableTxRes) > 0 {
		closureCtx = withTxEvalContext(closureCtx, &txEvalContext{
			TxResources: tableTxRes,
			ContainedVS: make(map[string]map[string]any),
			VisitedVS:   make(map[string]bool),
		})
	}
	groups := make([]map[string]any, 0, len(systemOrder))
	for _, sys := range systemOrder {
		entries := bySystem[sys]
		if len(entries) == 0 || minVersionFilter == 0 {
			continue
		}
		csConcepts, _, err := s.resolveCodeSystemConcepts(closureCtx, tenant, "", sys)
		if err != nil || len(csConcepts) == 0 {
			continue
		}
		parentsMap := buildCodeSystemParentsMap(csConcepts)

		var elements []map[string]any
		for i := range entries {
			src := entries[i]
			var targets []map[string]any
			for j := range entries {
				if i == j {
					continue
				}
				tgt := entries[j]
				if src.AddedAtVersion < minVersionFilter && tgt.AddedAtVersion < minVersionFilter {
					continue
				}
				if strings.EqualFold(src.Code, tgt.Code) {
					targets = append(targets, map[string]any{
						"code":        tgt.Code,
						"equivalence": "equal",
					})
				} else if codeIsAncestorOrEqual(tgt.Code, src.Code, parentsMap, false) {
					// tgt is an ancestor of src -> tgt subsumes src
					targets = append(targets, map[string]any{
						"code":        tgt.Code,
						"equivalence": "subsumes",
					})
				}
			}
			if len(targets) > 0 {
				el := map[string]any{
					"code":   src.Code,
					"target": targets,
				}
				if src.Display != "" {
					el["display"] = src.Display
				}
				elements = append(elements, el)
			}
		}
		if len(elements) > 0 {
			groups = append(groups, map[string]any{
				"source":  sys,
				"target":  sys,
				"element": elements,
			})
		}
	}

	out := map[string]any{
		"resourceType": "ConceptMap",
		"id":           name,
		"url":          fmt.Sprintf("http://flint.fhir.org/ConceptMap/%s", name),
		"version":      strconv.Itoa(curVersion),
		"name":         name,
		"status":       "active",
		"experimental": true,
		"date":         time.Now().UTC().Format(time.RFC3339),
	}
	if len(groups) > 0 {
		out["group"] = groups
	}

	s.writeTerminologyResourceResponse(w, r, "ConceptMap", out)
}
