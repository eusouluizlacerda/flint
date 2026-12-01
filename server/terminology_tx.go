package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/flint-fhir/flint/pkg/txclient"
	"github.com/flint-fhir/flint/store"
)

const (
	txIssueTypeSystem              = "http://hl7.org/fhir/tools/CodeSystem/tx-issue-type"
	txOperationOutcomeMessageIDExt = "http://hl7.org/fhir/StructureDefinition/operationoutcome-message-id"
	r5ExtVSComposeProperty         = "http://hl7.org/fhir/5.0/StructureDefinition/extension-ValueSet.compose.property"
	r5ExtVSFilterOp                = "http://hl7.org/fhir/5.0/StructureDefinition/extension-ValueSet.compose.include.filter.op"
	r6ExtVSFilterOp                = "http://hl7.org/fhir/6.0/StructureDefinition/extension-ValueSet.compose.include.filter.op"
	r5ExtVSExpansionProperty       = "http://hl7.org/fhir/5.0/StructureDefinition/extension-ValueSet.expansion.property"
	r5ExtVSExpansionContainsProp   = "http://hl7.org/fhir/5.0/StructureDefinition/extension-ValueSet.expansion.contains.property"
	fhirConceptPropsBase           = "http://hl7.org/fhir/concept-properties#"
	hl7TermMaintInfraSystem        = "http://terminology.hl7.org/CodeSystem/hl7TermMaintInfra"
)

// txDesignation holds a single CodeSystem concept designation entry.
type txDesignation struct {
	Language   string
	Use        map[string]any
	Value      string
	Source     string
	Extensions []map[string]any
}

// txPropertyValue holds a typed CodeSystem concept property entry, preserving multi-valued properties.
type txPropertyValue struct {
	Code       string
	ValueType  string // e.g. valueCode, valueString, valueUri, valueBoolean, valueInteger, valueDecimal, valueDateTime, valueCoding
	RawValue   any
	StrValue   string
	ExpandOnly bool
}

// txDeclaredProp describes a declared CodeSystem property definition.
type txDeclaredProp struct {
	Code        string
	URI         string
	Description string
	Type        string
}

// txCodeSystemMeta holds metadata parsed from a FHIR CodeSystem resource.
type txCodeSystemMeta struct {
	ID               string
	URL              string
	Version          string
	Name             string
	Title            string
	Status           string
	StandardsStatus  string
	Experimental     *bool
	Language         string
	Content          string
	CaseSensitive    *bool
	HierarchyMeaning string
	Supplements      string
	DeclaredProps    []txDeclaredProp
}

func (m txCodeSystemMeta) propURI(code string) string {
	for _, dp := range m.DeclaredProps {
		if strings.EqualFold(dp.Code, code) {
			return dp.URI
		}
	}
	return ""
}

func (m txCodeSystemMeta) canonicalPropName(filterProp string) string {
	low := strings.ToLower(strings.TrimSpace(filterProp))
	if uri := m.propURI(filterProp); uri != "" {
		switch uri {
		case fhirConceptPropsBase + "notSelectable":
			return "notSelectable"
		case fhirConceptPropsBase + "inactive":
			return "inactive"
		case fhirConceptPropsBase + "deprecated":
			return "deprecated"
		case fhirConceptPropsBase + "status":
			return "status"
		default:
			return "custom:" + low
		}
	}
	for _, dp := range m.DeclaredProps {
		switch dp.URI {
		case fhirConceptPropsBase + "notSelectable":
			if low == "notselectable" || strings.EqualFold(dp.Code, filterProp) {
				return "notSelectable"
			}
		case fhirConceptPropsBase + "inactive":
			if low == "inactive" || strings.EqualFold(dp.Code, filterProp) {
				return "inactive"
			}
		case fhirConceptPropsBase + "deprecated":
			if low == "deprecated" || strings.EqualFold(dp.Code, filterProp) {
				return "deprecated"
			}
		case fhirConceptPropsBase + "status":
			if low == "status" || strings.EqualFold(dp.Code, filterProp) {
				return "status"
			}
		}
	}
	if low == "notselectable" {
		return "notSelectable"
	}
	return low
}

func (m txCodeSystemMeta) isCaseSensitive() bool {
	if m.CaseSensitive == nil {
		return true
	}
	return *m.CaseSensitive
}

func (m txCodeSystemMeta) canonical() string {
	if m.URL != "" && m.Version != "" {
		return m.URL + "|" + m.Version
	}
	return m.URL
}

// txValueSetMeta holds metadata parsed from a FHIR ValueSet resource.
type txValueSetMeta struct {
	ID              string
	URL             string
	Version         string
	Name            string
	Title           string
	Status          string
	StandardsStatus string
	Experimental    *bool
	Date            string
	Publisher       string
	Extensions      []any
	Compose         map[string]any
	Contained       []any
}

func (m txValueSetMeta) canonical() string {
	if m.URL != "" && m.Version != "" {
		return m.URL + "|" + m.Version
	}
	return m.URL
}

// txEvalError represents an FHIR terminology operation error mapped to HTTP status and OperationOutcome fields.
type txEvalError struct {
	HTTPStatus  int
	IssueCode   string
	TxIssueType string
	MessageID   string
	Message     string
	Location    string
	Expression  string
}

func (e *txEvalError) Error() string {
	return e.Message
}

func (e *txEvalError) toOperationOutcome() map[string]any {
	issue := map[string]any{
		"severity": "error",
		"code":     firstNonEmpty(e.IssueCode, "processing"),
	}
	if e.MessageID != "" {
		issue["extension"] = []map[string]any{
			{
				"url":         txOperationOutcomeMessageIDExt,
				"valueString": e.MessageID,
			},
		}
	}
	details := map[string]any{
		"text": e.Message,
	}
	if e.TxIssueType != "" {
		details["coding"] = []map[string]any{
			{
				"system": txIssueTypeSystem,
				"code":   e.TxIssueType,
			},
		}
	}
	issue["details"] = details
	if e.Location != "" {
		issue["location"] = []string{e.Location}
	}
	if e.Expression != "" {
		issue["expression"] = []string{e.Expression}
	}
	return map[string]any{
		"resourceType": "OperationOutcome",
		"issue":        []map[string]any{issue},
	}
}

func writeTxEvalError(w http.ResponseWriter, r *http.Request, err *txEvalError) {
	status := err.HTTPStatus
	if status == 0 {
		status = http.StatusBadRequest
	}
	out := err.toOperationOutcome()
	if okXML, _ := wantsXMLResponse(r); okXML && writeFHIRXMLMap(w, r, status, out) {
		return
	}
	w.Header().Set("Content-Type", "application/fhir+json; charset=utf-8")
	w.WriteHeader(status)
	if r == nil || r.Method != http.MethodHead {
		_ = json.NewEncoder(w).Encode(out)
	}
}

// txRequestParams holds structured request parameters parsed from URL query and/or FHIR Parameters/Resource body.
type txRequestParams struct {
	Values          map[string]string
	Multi           map[string][]string
	Explicit        map[string]bool
	InlineResource  map[string]any
	TxResources     []map[string]any
	Coding          map[string]any
	CodeableConcept map[string]any
	CodingA         map[string]any
	CodingB         map[string]any
	Validations     []map[string]any
	AcceptLanguage  string
}

type txContextKey struct{}

// txEvalContext carries request-scoped tx-resources, version overrides, and expansion trace state through context.
type txEvalContext struct {
	TxResources            []map[string]any
	SystemVersion          map[string]string
	ForceSystemVersion     map[string]string
	CheckSystemVersion     map[string]string
	DefaultValueSetVersion map[string]string
	ValueSetVersion        string
	DisplayLanguage        string
	RequestedSupplements   []string
	ContainedVS            map[string]map[string]any
	VisitedVS              map[string]bool
	UsedCodeSystems        []string
	UsedValueSets          []string
	UsedSupplements        []string
	UsedFragments          []string
	WarningDeprecated      []string
	WarningWithdrawn       []string
	WarningExperimental    []string
	WarningDraft           []string
	DeclaredProps          map[string]txDeclaredProp
	DeclaredPropOrder      []string
}

func withTxEvalContext(ctx context.Context, ec *txEvalContext) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, txContextKey{}, ec)
}

func txEvalContextFrom(ctx context.Context) *txEvalContext {
	if ctx == nil {
		return nil
	}
	ec, _ := ctx.Value(txContextKey{}).(*txEvalContext)
	return ec
}

func (ec *txEvalContext) recordDeclaredProps(props []txDeclaredProp) {
	if ec == nil || len(props) == 0 {
		return
	}
	if ec.DeclaredProps == nil {
		ec.DeclaredProps = make(map[string]txDeclaredProp)
	}
	for _, dp := range props {
		if dp.Code == "" {
			continue
		}
		if _, exists := ec.DeclaredProps[dp.Code]; !exists {
			ec.DeclaredPropOrder = append(ec.DeclaredPropOrder, dp.Code)
		}
		ec.DeclaredProps[dp.Code] = dp
	}
}

func (ec *txEvalContext) recordUsedCodeSystem(canon string) {
	if ec == nil || canon == "" {
		return
	}
	for _, existing := range ec.UsedCodeSystems {
		if existing == canon {
			return
		}
	}
	ec.UsedCodeSystems = append(ec.UsedCodeSystems, canon)
}

func (ec *txEvalContext) recordUsedValueSet(canon string) {
	if ec == nil || canon == "" {
		return
	}
	for _, existing := range ec.UsedValueSets {
		if existing == canon {
			return
		}
	}
	ec.UsedValueSets = append(ec.UsedValueSets, canon)
}

func (ec *txEvalContext) recordStatusWarnings(canon, status, stdStatus string, exp *bool) {
	if ec == nil || canon == "" {
		return
	}
	stLow := strings.ToLower(strings.TrimSpace(status))
	ssLow := strings.ToLower(strings.TrimSpace(stdStatus))
	if ssLow == "withdrawn" {
		ec.WarningWithdrawn = appendUniqueString(ec.WarningWithdrawn, canon)
	}
	if ssLow == "deprecated" || stLow == "retired" {
		ec.WarningDeprecated = appendUniqueString(ec.WarningDeprecated, canon)
	}
	if exp != nil && *exp {
		ec.WarningExperimental = appendUniqueString(ec.WarningExperimental, canon)
	}
	if stLow == "draft" || ssLow == "draft" {
		ec.WarningDraft = appendUniqueString(ec.WarningDraft, canon)
	}
}

func extractStandardsStatusExt(resMap map[string]any) string {
	rawExt, ok := resMap["extension"].([]any)
	if !ok {
		return ""
	}
	for _, re := range rawExt {
		if em, ok := re.(map[string]any); ok {
			if strField(em, "url") == "http://hl7.org/fhir/StructureDefinition/structuredefinition-standards-status" {
				if v := strField(em, "valueCode"); v != "" {
					return v
				}
			}
		}
	}
	return ""
}

func newTxRequestParams() txRequestParams {
	return txRequestParams{
		Values:   make(map[string]string),
		Multi:    make(map[string][]string),
		Explicit: make(map[string]bool),
	}
}

func parseVersionOverrides(vals []string) map[string]string {
	if len(vals) == 0 {
		return nil
	}
	m := make(map[string]string, len(vals))
	for _, item := range vals {
		for part := range strings.SplitSeq(item, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if u, v, ok := strings.Cut(part, "|"); ok {
				u = strings.TrimSpace(u)
				v = strings.TrimSpace(v)
				if u != "" && v != "" {
					m[u] = v
				}
			}
		}
	}
	return m
}

func (s *Server) extractTerminologyRequest(r *http.Request, defaultResType string) txRequestParams {
	req := newTxRequestParams()
	if r == nil {
		return req
	}
	if al := strings.TrimSpace(r.Header.Get("Accept-Language")); al != "" {
		req.AcceptLanguage = al
	}
	for k, vals := range r.URL.Query() {
		if len(vals) > 0 {
			req.Explicit[k] = true
			req.Values[k] = strings.TrimSpace(vals[0])
			for _, v := range vals {
				trimmed := strings.TrimSpace(v)
				if trimmed != "" {
					req.Multi[k] = append(req.Multi[k], trimmed)
				}
			}
		}
	}
	if r.Method == http.MethodPost && r.Body != nil {
		bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 8*1024*1024))
		if err == nil && len(bodyBytes) > 0 {
			var root map[string]any
			if isProtoContentType(r) {
				if pm, pErr := s.protoToFHIRMapWithMeta("Parameters", bodyBytes, 0, time.Time{}); pErr == nil {
					if params, ok := pm["parameter"].([]any); ok && len(params) > 0 {
						root = pm
					}
				}
				if root == nil && defaultResType != "" {
					if rm, rErr := s.protoToFHIRMapWithMeta(defaultResType, bodyBytes, 0, time.Time{}); rErr == nil {
						root = rm
					}
				}
			} else if isXMLContentType(r) {
				root, _ = decodeXMLBodyToFHIRMap(bodyBytes)
			} else {
				_ = json.Unmarshal(bodyBytes, &root)
			}
			if root != nil {
				mergeRootIntoTxRequest(&req, root)
			}
		}
	}
	return req
}

func mergeRootIntoTxRequest(req *txRequestParams, root map[string]any) {
	if root == nil {
		return
	}
	rt, _ := root["resourceType"].(string)
	switch rt {
	case "Parameters":
		params, _ := root["parameter"].([]any)
		for _, p := range params {
			pm, ok := p.(map[string]any)
			if !ok {
				continue
			}
			name, _ := pm["name"].(string)
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			req.Explicit[name] = true
			for _, vk := range []string{"valueUri", "valueCanonical", "valueCode", "valueString", "valueId", "valueUrl"} {
				if sVal, ok := pm[vk].(string); ok {
					trimmed := strings.TrimSpace(sVal)
					req.Values[name] = trimmed
					if trimmed != "" {
						req.Multi[name] = append(req.Multi[name], trimmed)
						if name == "sourceCode" && req.Values["code"] == "" {
							req.Values["code"] = trimmed
						} else if name == "sourceSystem" && req.Values["system"] == "" {
							req.Values["system"] = trimmed
						}
					}
				}
			}
			switch iVal := pm["valueInteger"].(type) {
			case float64:
				sv := strconv.Itoa(int(iVal))
				req.Values[name] = sv
				req.Multi[name] = append(req.Multi[name], sv)
			case int:
				sv := strconv.Itoa(iVal)
				req.Values[name] = sv
				req.Multi[name] = append(req.Multi[name], sv)
			case int64:
				sv := strconv.FormatInt(iVal, 10)
				req.Values[name] = sv
				req.Multi[name] = append(req.Multi[name], sv)
			case int32:
				sv := strconv.Itoa(int(iVal))
				req.Values[name] = sv
				req.Multi[name] = append(req.Multi[name], sv)
			}
			if bVal, ok := pm["valueBoolean"].(bool); ok {
				sv := strconv.FormatBool(bVal)
				req.Values[name] = sv
				req.Multi[name] = append(req.Multi[name], sv)
			}
			switch name {
			case "valueSet", "conceptMap", "codeSystem":
				if resMap, ok := pm["resource"].(map[string]any); ok {
					req.InlineResource = resMap
				}
			case "tx-resource":
				if resMap, ok := pm["resource"].(map[string]any); ok {
					req.TxResources = append(req.TxResources, resMap)
				}
			case "validation":
				if resMap, ok := pm["resource"].(map[string]any); ok {
					req.Validations = append(req.Validations, resMap)
				}
			case "coding", "sourceCoding":
				if codingMap, ok := pm["valueCoding"].(map[string]any); ok {
					req.Coding = codingMap
					if sys, _ := codingMap["system"].(string); sys != "" && req.Values["system"] == "" {
						req.Values["system"] = sys
					}
					if ver, _ := codingMap["version"].(string); ver != "" && req.Values["version"] == "" {
						req.Values["version"] = ver
					}
					if code, _ := codingMap["code"].(string); code != "" && req.Values["code"] == "" {
						req.Values["code"] = code
					}
					if disp, ok := codingMap["display"].(string); ok && req.Values["display"] == "" {
						req.Values["display"] = disp
					}
				}
			case "codeableConcept", "sourceCodeableConcept":
				if ccMap, ok := pm["valueCodeableConcept"].(map[string]any); ok {
					req.CodeableConcept = ccMap
					if codings, ok := ccMap["coding"].([]any); ok && len(codings) > 0 {
						if codingMap, ok := codings[0].(map[string]any); ok {
							if sys, _ := codingMap["system"].(string); sys != "" && req.Values["system"] == "" {
								req.Values["system"] = sys
							}
							if code, _ := codingMap["code"].(string); code != "" && req.Values["code"] == "" {
								req.Values["code"] = code
							}
							if disp, _ := codingMap["display"].(string); disp != "" && req.Values["display"] == "" {
								req.Values["display"] = disp
							}
						}
					}
				}
			case "codingA", "codingB":
				if codingMap, ok := pm["valueCoding"].(map[string]any); ok {
					if name == "codingA" {
						req.CodingA = codingMap
						if code, _ := codingMap["code"].(string); code != "" && req.Values["codeA"] == "" {
							req.Values["codeA"] = code
						}
					} else {
						req.CodingB = codingMap
						if code, _ := codingMap["code"].(string); code != "" && req.Values["codeB"] == "" {
							req.Values["codeB"] = code
						}
					}
					if sys, _ := codingMap["system"].(string); sys != "" && req.Values["system"] == "" {
						req.Values["system"] = sys
					}
					if ver, _ := codingMap["version"].(string); ver != "" && req.Values["version"] == "" {
						req.Values["version"] = ver
					}
				}
			}
		}
	case "ValueSet", "ConceptMap", "CodeSystem":
		req.InlineResource = root
	}
}

func (req txRequestParams) evalContext() *txEvalContext {
	dispLang := strings.TrimSpace(req.Values["displayLanguage"])
	if dispLang == "" && req.AcceptLanguage != "" {
		// Parse Accept-Language primary subtag (ignore weights)
		first, _, _ := strings.Cut(req.AcceptLanguage, ",")
		first, _, _ = strings.Cut(first, ";")
		dispLang = strings.TrimSpace(first)
	}
	reqSupps := make([]string, 0, len(req.Multi["useSupplement"])+len(req.Multi["supplement"]))
	for _, s := range req.Multi["useSupplement"] {
		for part := range strings.SplitSeq(s, ",") {
			if t := strings.TrimSpace(part); t != "" {
				reqSupps = appendUniqueString(reqSupps, t)
			}
		}
	}
	for _, s := range req.Multi["supplement"] {
		for part := range strings.SplitSeq(s, ",") {
			if t := strings.TrimSpace(part); t != "" {
				reqSupps = appendUniqueString(reqSupps, t)
			}
		}
	}
	return &txEvalContext{
		TxResources:            req.TxResources,
		SystemVersion:          parseVersionOverrides(req.Multi["system-version"]),
		ForceSystemVersion:     parseVersionOverrides(req.Multi["force-system-version"]),
		CheckSystemVersion:     parseVersionOverrides(req.Multi["check-system-version"]),
		DefaultValueSetVersion: parseVersionOverrides(req.Multi["default-valueset-version"]),
		ValueSetVersion:        strings.TrimSpace(req.Values["valueSetVersion"]),
		DisplayLanguage:        dispLang,
		RequestedSupplements:   reqSupps,
		ContainedVS:            make(map[string]map[string]any),
		VisitedVS:              make(map[string]bool),
		DeclaredProps:          make(map[string]txDeclaredProp),
	}
}

// canonicalSplit splits a FHIR canonical reference ("url|version") into url and version.
func canonicalSplit(u string) (string, string) {
	u = strings.TrimSpace(u)
	if base, ver, ok := strings.Cut(u, "|"); ok {
		return strings.TrimSpace(base), strings.TrimSpace(ver)
	}
	return u, ""
}

// parseCodeSystemMap extracts rich metadata and hierarchical concepts from a FHIR CodeSystem resource map.
func parseCodeSystemMap(csMap map[string]any, fallbackURL string) (txCodeSystemMeta, []terminologyConcept) {
	meta := txCodeSystemMeta{
		ID:               strField(csMap, "id"),
		URL:              firstNonEmpty(strField(csMap, "url"), fallbackURL),
		Version:          strField(csMap, "version"),
		Name:             strField(csMap, "name"),
		Title:            strField(csMap, "title"),
		Status:           strField(csMap, "status"),
		StandardsStatus:  extractStandardsStatusExt(csMap),
		Language:         strField(csMap, "language"),
		Content:          strings.ToLower(strings.TrimSpace(strField(csMap, "content"))),
		HierarchyMeaning: strField(csMap, "hierarchyMeaning"),
		Supplements:      strField(csMap, "supplements"),
	}
	if expVal, ok := csMap["experimental"].(bool); ok {
		meta.Experimental = &expVal
	}
	if meta.Name == "" {
		meta.Name = meta.Title
	}
	if csVal, ok := csMap["caseSensitive"].(bool); ok {
		meta.CaseSensitive = &csVal
	}
	if rawDeclared, ok := csMap["property"].([]any); ok {
		for _, rp := range rawDeclared {
			pm, ok := rp.(map[string]any)
			if !ok {
				continue
			}
			meta.DeclaredProps = append(meta.DeclaredProps, txDeclaredProp{
				Code:        strField(pm, "code"),
				URI:         strField(pm, "uri"),
				Description: strField(pm, "description"),
				Type:        strField(pm, "type"),
			})
		}
	}

	var concepts []terminologyConcept
	childToParents := make(map[string][]string)
	parentToChildren := make(map[string][]string)

	var walk func(list []any, parentCode string)
	walk = func(list []any, parentCode string) {
		for _, item := range list {
			cm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			code := strField(cm, "code")
			disp := strField(cm, "display")
			def := strField(cm, "definition")

			var parents []string
			if parentCode != "" {
				parents = append(parents, parentCode)
				parentToChildren[parentCode] = append(parentToChildren[parentCode], code)
			}

			var designations []txDesignation
			if rawDesig, ok := cm["designation"].([]any); ok {
				for _, rd := range rawDesig {
					dm, ok := rd.(map[string]any)
					if !ok {
						continue
					}
					d := txDesignation{
						Language: strField(dm, "language"),
						Value:    strField(dm, "value"),
					}
					if u, ok := dm["use"].(map[string]any); ok {
						d.Use = u
					}
					if rawDExt, ok := dm["extension"].([]any); ok {
						for _, rde := range rawDExt {
							if em, ok := rde.(map[string]any); ok {
								if !strings.Contains(strField(em, "url"), "unknown-extension") {
									d.Extensions = append(d.Extensions, em)
								}
							}
						}
					}
					if d.Value != "" {
						designations = append(designations, d)
					}
				}
			}

			var props map[string]string
			var typedProps []txPropertyValue
			var abstract, inactive bool
			var explicitNS, explicitInact, explicitDepr *bool
			var status, explicitStatus string

			if rawProps, ok := cm["property"].([]any); ok {
				for _, rp := range rawProps {
					pm, ok := rp.(map[string]any)
					if !ok {
						continue
					}
					pCode := strField(pm, "code")
					valType, rawVal, strVal := extractTypedPropertyValue(pm)
					if pCode != "" && valType != "" {
						if props == nil {
							props = make(map[string]string)
						}
						props[pCode] = strVal
						typedProps = append(typedProps, txPropertyValue{
							Code:      pCode,
							ValueType: valType,
							RawValue:  rawVal,
							StrValue:  strVal,
						})
						declURI := meta.propURI(pCode)
						pLow := strings.ToLower(pCode)
						switch {
						case pLow == "parent" || pLow == "subsumedby" || declURI == fhirConceptPropsBase+"parent":
							if strVal != "" {
								parents = appendUniqueString(parents, strVal)
								parentToChildren[strVal] = appendUniqueString(parentToChildren[strVal], code)
							}
						case pLow == "child" || declURI == fhirConceptPropsBase+"child":
							if code != "" && strVal != "" {
								childToParents[strVal] = appendUniqueString(childToParents[strVal], code)
								parentToChildren[code] = appendUniqueString(parentToChildren[code], strVal)
							}
						case declURI == fhirConceptPropsBase+"notSelectable" || (declURI == "" && (pLow == "notselectable" || pLow == "abstract")):
							if b, ok := rawVal.(bool); ok {
								bv := b
								explicitNS = &bv
								if b {
									abstract = true
								}
							}
						case declURI == fhirConceptPropsBase+"inactive" || (declURI == "" && pLow == "inactive"):
							if b, ok := rawVal.(bool); ok {
								bv := b
								explicitInact = &bv
								if b {
									inactive = true
								}
							}
						case declURI == fhirConceptPropsBase+"deprecated" || (declURI == "" && pLow == "deprecated"):
							if b, ok := rawVal.(bool); ok {
								bv := b
								explicitDepr = &bv
							}
						case declURI == fhirConceptPropsBase+"status" || (declURI == "" && pLow == "status"):
							status = strVal
							explicitStatus = strVal
							low := strings.ToLower(strVal)
							if low == "retired" || low == "inactive" {
								inactive = true
							}
						}
					}
				}
			}

			var conceptExts []map[string]any
			if rawExts, ok := cm["extension"].([]any); ok {
				for _, re := range rawExts {
					em, ok := re.(map[string]any)
					if !ok {
						continue
					}
					switch strField(em, "url") {
					case "http://hl7.org/fhir/StructureDefinition/codesystem-conceptOrder", "http://hl7.org/fhir/StructureDefinition/valueset-conceptOrder":
						var fVal float64
						switch v := em["valueInteger"].(type) {
						case float64:
							fVal = v
						case int:
							fVal = float64(v)
						}
						typedProps = append(typedProps, txPropertyValue{Code: "order", ValueType: "valueDecimal", RawValue: fVal, StrValue: strconv.FormatFloat(fVal, 'f', -1, 64), ExpandOnly: true})
					case "http://hl7.org/fhir/StructureDefinition/codesystem-label", "http://hl7.org/fhir/StructureDefinition/valueset-label":
						if lbl := strField(em, "valueString"); lbl != "" {
							typedProps = append(typedProps, txPropertyValue{Code: "label", ValueType: "valueString", RawValue: lbl, StrValue: lbl, ExpandOnly: true})
						}
					case "http://hl7.org/fhir/StructureDefinition/itemWeight":
						if wv, ok := em["valueDecimal"].(float64); ok {
							typedProps = append(typedProps, txPropertyValue{Code: "weight", ValueType: "valueDecimal", RawValue: wv, StrValue: strconv.FormatFloat(wv, 'f', -1, 64), ExpandOnly: true})
						}
					case "http://hl7.org/fhir/StructureDefinition/structuredefinition-standards-status":
						if sv := strField(em, "valueCode"); sv != "" {
							status = sv
						}
					case "http://hl7.org/fhir/StructureDefinition/rendering-style", "http://hl7.org/fhir/StructureDefinition/rendering-xhtml":
						conceptExts = append(conceptExts, em)
					}
				}
			}

			if status == "" {
				if explicitInact != nil && *explicitInact {
					status = "inactive"
					explicitStatus = "inactive"
				} else if explicitDepr != nil && *explicitDepr {
					status = "deprecated"
					explicitStatus = "deprecated"
				}
			}
			if explicitStatus == "" && status != "" {
				explicitStatus = status
			}

			if code != "" {
				concepts = append(concepts, terminologyConcept{
					System:                meta.URL,
					Version:               meta.Version,
					Code:                  code,
					Display:               disp,
					Language:              meta.Language,
					Definition:            def,
					Abstract:              abstract,
					Inactive:              inactive,
					Status:                status,
					ExplicitNotSelectable: explicitNS,
					ExplicitInactive:      explicitInact,
					ExplicitDeprecated:    explicitDepr,
					ExplicitStatus:        explicitStatus,
					TreeParent:            parentCode,
					Parents:               parents,
					Properties:            props,
					TypedProps:            typedProps,
					Designations:          designations,
					Extensions:            conceptExts,
				})
			}
			if children, ok := cm["concept"].([]any); ok {
				walk(children, code)
			}
		}
	}
	if rootConcepts, ok := csMap["concept"].([]any); ok {
		walk(rootConcepts, "")
	}
	for i := range concepts {
		if extraP, ok := childToParents[concepts[i].Code]; ok {
			for _, p := range extraP {
				concepts[i].Parents = appendUniqueString(concepts[i].Parents, p)
			}
		}
		if children, ok := parentToChildren[concepts[i].Code]; ok {
			concepts[i].ChildCodes = appendUniqueStrings(concepts[i].ChildCodes, children)
		}
	}
	return meta, concepts
}

func appendUniqueStrings(dst, items []string) []string {
	for _, it := range items {
		dst = appendUniqueString(dst, it)
	}
	return dst
}

func strField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}

func extractTypedPropertyValue(pm map[string]any) (string, any, string) {
	for _, vk := range []string{"valueCode", "valueString", "valueUri", "valueDateTime"} {
		if sVal, ok := pm[vk].(string); ok {
			return vk, sVal, sVal
		}
	}
	if bVal, ok := pm["valueBoolean"].(bool); ok {
		return "valueBoolean", bVal, strconv.FormatBool(bVal)
	}
	switch nVal := pm["valueInteger"].(type) {
	case float64:
		return "valueInteger", int(nVal), strconv.Itoa(int(nVal))
	case int:
		return "valueInteger", nVal, strconv.Itoa(nVal)
	}
	if fVal, ok := pm["valueDecimal"].(float64); ok {
		return "valueDecimal", fVal, strconv.FormatFloat(fVal, 'f', -1, 64)
	}
	if cVal, ok := pm["valueCoding"].(map[string]any); ok {
		code := strField(cVal, "code")
		return "valueCoding", cVal, code
	}
	return "", nil, ""
}

// resolveCodeSystemFull finds a CodeSystem from inline, tx-resource, store, IG, or built-ins,
// enforces check/force version constraints, applies supplements, and returns rich metadata & concepts.
func (s *Server) resolveCodeSystemFull(ctx context.Context, tenant, csID, csURL string, inlineCS map[string]any) (txCodeSystemMeta, []terminologyConcept, *txEvalError) {
	ec := txEvalContextFrom(ctx)
	baseURL, reqVersion := canonicalSplit(csURL)

	// Apply force-system-version / system-version overrides
	if ec != nil && baseURL != "" {
		if fv := ec.ForceSystemVersion[baseURL]; fv != "" {
			reqVersion = fv
		} else if reqVersion == "" && ec.SystemVersion[baseURL] != "" {
			reqVersion = ec.SystemVersion[baseURL]
		}
	}

	var csMap map[string]any
	systemKnownOtherVer := false
	if inlineCS != nil && inlineCS["resourceType"] == "CodeSystem" {
		csMap = inlineCS
	}

	// Map well-known ID aliases whenever an explicit instance ID is given
	if csID != "" {
		builtInByID := map[string]string{
			"administrative-gender":       "http://hl7.org/fhir/administrative-gender",
			"loinc":                       "http://loinc.org",
			"snomed-ct":                   "http://snomed.info/sct",
			"sct":                         "http://snomed.info/sct",
			"snomed":                      "http://snomed.info/sct",
			"rxnorm":                      "http://www.nlm.nih.gov/research/umls/rxnorm",
			"observation-status":          "http://hl7.org/fhir/observation-status",
			"publication-status":          "http://hl7.org/fhir/publication-status",
			"condition-clinical":          "http://terminology.hl7.org/CodeSystem/condition-clinical",
			"allergyintolerance-clinical": "http://terminology.hl7.org/CodeSystem/allergyintolerance-clinical",
			"observation-category":        "http://terminology.hl7.org/CodeSystem/observation-category",
		}
		if bURL, ok := builtInByID[strings.ToLower(strings.TrimSpace(csID))]; ok {
			baseURL = bURL
		}
	}

	// Search request-scoped tx-resources
	if csMap == nil && ec != nil && len(ec.TxResources) > 0 {
		csMap = findCodeSystemInList(ec.TxResources, csID, baseURL, reqVersion)
		if csMap == nil && reqVersion != "" && baseURL != "" {
			if findCodeSystemInList(ec.TxResources, csID, baseURL, "") != nil {
				systemKnownOtherVer = true
			}
		}
	}

	// Search tenant store by explicit instance ID first
	if csMap == nil && csID != "" && s.store != nil {
		if rec, err := s.store.ReadResourceWithMeta(ctx, tenant, "CodeSystem", csID); err == nil {
			if m, mErr := s.protoToFHIRMapWithMeta("CodeSystem", rec.ResourceProto, rec.ResVersion, rec.LastUpdated); mErr == nil {
				csMap = m
			}
		}
	}
	// Search IG repository (by instance ID first when csID is set)
	if csMap == nil && csID != "" {
		if igCS := s.lookupIGCodeSystem(csID, ""); igCS != nil {
			csMap = igCS
		}
	}
	if csMap == nil && baseURL != "" && s.store != nil {
		csMap = s.searchCodeSystemInStore(ctx, tenant, baseURL, reqVersion)
		if csMap == nil && reqVersion != "" {
			if s.searchCodeSystemInStore(ctx, tenant, baseURL, "") != nil {
				systemKnownOtherVer = true
			}
		}
	}

	// Search IG repository by canonical URL
	if csMap == nil && csURL != "" {
		if igCS := s.lookupIGCodeSystem("", csURL); igCS != nil {
			igVer := strField(igCS, "version")
			if reqVersion == "" || igVer == reqVersion {
				csMap = igCS
			} else {
				systemKnownOtherVer = true
			}
		}
	}

	if csMap != nil {
		meta, concepts := parseCodeSystemMap(csMap, baseURL)
		// Validate check-system-version if specified
		if ec != nil && meta.URL != "" {
			if chkVer := ec.CheckSystemVersion[meta.URL]; chkVer != "" && meta.Version != "" && meta.Version != chkVer {
				return txCodeSystemMeta{}, nil, &txEvalError{
					HTTPStatus:  http.StatusUnprocessableEntity,
					IssueCode:   "invalid",
					TxIssueType: "version-error",
					MessageID:   "MSG_VERSION_NO_MATCH",
					Message:     fmt.Sprintf("CodeSystem %s version %q does not match required check-system-version %q", meta.URL, meta.Version, chkVer),
				}
			}
		}
		// If a specific CodeSystem version was requested and the resolved map doesn't match
		if reqVersion != "" && meta.Version != "" && meta.Version != reqVersion {
			return txCodeSystemMeta{}, nil, &txEvalError{
				HTTPStatus:  http.StatusNotFound,
				IssueCode:   "not-found",
				TxIssueType: "not-found",
				MessageID:   "UNKNOWN_CODESYSTEM_VERSION",
				Message:     fmt.Sprintf("A definition for CodeSystem '%s' version '%s' could not be found", firstNonEmpty(meta.URL, baseURL), reqVersion),
			}
		}
		// Apply any requested CodeSystem supplements
		if ec != nil && meta.URL != "" && meta.Content != "supplement" && len(ec.RequestedSupplements) > 0 {
			var suppErr *txEvalError
			concepts, suppErr = s.applyCodeSystemSupplements(ctx, ec, meta, concepts)
			if suppErr != nil {
				return txCodeSystemMeta{}, nil, suppErr
			}
		}
		if ec != nil && meta.URL != "" {
			ec.recordUsedCodeSystem(meta.canonical())
			ec.recordDeclaredProps(meta.DeclaredProps)
			ec.recordStatusWarnings(meta.canonical(), meta.Status, meta.StandardsStatus, meta.Experimental)
			if meta.Content == "fragment" {
				ec.UsedFragments = appendUniqueString(ec.UsedFragments, meta.canonical())
			}
		}
		return meta, concepts, nil
	}

	if csDef, ok := builtInCodeSystems[baseURL]; ok {
		ver := firstNonEmpty(reqVersion, "4.0.1")
		meta := txCodeSystemMeta{
			URL:     csDef.URL,
			Version: ver,
			Name:    csDef.Name,
			Status:  "active",
			Content: "complete",
		}
		if ec != nil {
			ec.recordUsedCodeSystem(meta.canonical())
		}
		return meta, csDef.Concepts, nil
	}

	if reqVersion != "" && baseURL != "" && systemKnownOtherVer {
		return txCodeSystemMeta{}, nil, &txEvalError{
			HTTPStatus:  http.StatusNotFound,
			IssueCode:   "not-found",
			TxIssueType: "not-found",
			MessageID:   "UNKNOWN_CODESYSTEM_VERSION",
			Message:     fmt.Sprintf("A definition for CodeSystem '%s' version '%s' could not be found", baseURL, reqVersion),
		}
	}

	return txCodeSystemMeta{}, nil, &txEvalError{
		HTTPStatus:  http.StatusNotFound,
		IssueCode:   "not-found",
		TxIssueType: "not-found",
		MessageID:   "UNKNOWN_CODESYSTEM",
		Message:     fmt.Sprintf("A definition for CodeSystem '%s' could not be found, so the code cannot be validated", firstNonEmpty(csURL, csID)),
	}
}

func findCodeSystemInList(list []map[string]any, csID, baseURL, reqVersion string) map[string]any {
	var bestNoVer map[string]any
	for _, res := range list {
		if res == nil || res["resourceType"] != "CodeSystem" {
			continue
		}
		content := strings.ToLower(strField(res, "content"))
		rURL := strField(res, "url")
		rID := strField(res, "id")
		rVer := strField(res, "version")

		if content == "supplement" && csID == "" {
			continue
		}
		if csID != "" && rID == csID && baseURL == "" {
			return res
		}
		if baseURL != "" && rURL == baseURL {
			if reqVersion != "" {
				if rVer == reqVersion {
					return res
				}
				continue
			}
			bestNoVer = res
		}
	}
	return bestNoVer
}

func (s *Server) searchCodeSystemInStore(ctx context.Context, tenant, baseURL, reqVersion string) map[string]any {
	sr, err := s.store.Search(ctx, store.SearchParams{
		TenantID: tenant,
		ResType:  "CodeSystem",
		URIs:     map[string]string{"url": baseURL},
		Count:    20,
	})
	if err != nil || len(sr.Matches) == 0 {
		sr, err = s.store.Search(ctx, store.SearchParams{
			TenantID: tenant,
			ResType:  "CodeSystem",
			Tokens:   map[string]string{"url": baseURL},
			Count:    20,
		})
	}
	if err != nil || len(sr.Matches) == 0 {
		return nil
	}
	var fallback map[string]any
	for _, res := range sr.Matches {
		m, convErr := s.protoToFHIRMapWithMeta("CodeSystem", res.ResourceProto, res.ResVersion, res.LastUpdated)
		if convErr != nil {
			continue
		}
		if strings.EqualFold(strField(m, "content"), "supplement") {
			continue
		}
		mv := strField(m, "version")
		if reqVersion != "" {
			if mv == reqVersion {
				return m
			}
			continue
		}
		if fallback == nil {
			fallback = m
		}
	}
	return fallback
}

func (s *Server) applyCodeSystemSupplements(ctx context.Context, ec *txEvalContext, baseMeta txCodeSystemMeta, baseConcepts []terminologyConcept) ([]terminologyConcept, *txEvalError) {
	out := make([]terminologyConcept, len(baseConcepts))
	copy(out, baseConcepts)
	idxByCode := make(map[string]int, len(out))
	for i, c := range out {
		key := c.Code
		if !baseMeta.isCaseSensitive() {
			key = strings.ToLower(key)
		}
		idxByCode[key] = i
	}

	findSupplementResource := func(canonRef string) map[string]any {
		reqURL, reqVer := canonicalSplit(canonRef)
		var fallback map[string]any
		for _, res := range ec.TxResources {
			if res == nil || res["resourceType"] != "CodeSystem" {
				continue
			}
			if !strings.EqualFold(strField(res, "content"), "supplement") {
				continue
			}
			rURL := strField(res, "url")
			rVer := strField(res, "version")
			if rURL != reqURL {
				continue
			}
			if reqVer != "" {
				if rVer == reqVer {
					return res
				}
				continue
			}
			fallback = res
		}
		if fallback != nil {
			return fallback
		}
		if s.store != nil && reqURL != "" {
			sr, err := s.store.Search(ctx, store.SearchParams{TenantID: "default", ResType: "CodeSystem", URIs: map[string]string{"url": reqURL}, Count: 10})
			if err == nil {
				for _, match := range sr.Matches {
					if m, mErr := s.protoToFHIRMapWithMeta("CodeSystem", match.ResourceProto, match.ResVersion, match.LastUpdated); mErr == nil {
						if strings.EqualFold(strField(m, "content"), "supplement") && (reqVer == "" || strField(m, "version") == reqVer) {
							return m
						}
					}
				}
			}
		}
		return nil
	}

	applied := make(map[string]bool)
	for _, reqSupp := range ec.RequestedSupplements {
		res := findSupplementResource(reqSupp)
		if res == nil {
			return nil, &txEvalError{
				HTTPStatus:  http.StatusNotFound,
				IssueCode:   "not-found",
				TxIssueType: "not-found",
				MessageID:   "VALUESET_SUPPLEMENT_MISSING",
				Message:     fmt.Sprintf("Required supplement not found: %s", reqSupp),
			}
		}
		suppTargetURL, suppTargetVer := canonicalSplit(strField(res, "supplements"))
		if suppTargetURL != baseMeta.URL {
			continue
		}
		if suppTargetVer != "" && baseMeta.Version != "" && suppTargetVer != baseMeta.Version {
			continue
		}
		suppMeta, suppConcepts := parseCodeSystemMap(res, baseMeta.URL)
		suppCanon := suppMeta.canonical()
		if applied[suppCanon] {
			continue
		}
		applied[suppCanon] = true
		ec.UsedSupplements = appendUniqueString(ec.UsedSupplements, suppCanon)
		ec.recordDeclaredProps(suppMeta.DeclaredProps)
		for _, sc := range suppConcepts {
			key := sc.Code
			if !baseMeta.isCaseSensitive() {
				key = strings.ToLower(key)
			}
			i, exists := idxByCode[key]
			if !exists {
				continue
			}
			if sc.Display != "" && out[i].Display == "" {
				out[i].Display = sc.Display
			}
			if len(sc.Designations) > 0 {
				for _, sd := range sc.Designations {
					sdCopy := sd
					sdCopy.Source = suppCanon
					out[i].Designations = append(out[i].Designations, sdCopy)
				}
			}
			if len(sc.Extensions) > 0 {
				for _, se := range sc.Extensions {
					sURL := strField(se, "url")
					replaced := false
					for idx, existing := range out[i].Extensions {
						if strField(existing, "url") == sURL {
							out[i].Extensions[idx] = se
							replaced = true
							break
						}
					}
					if !replaced {
						out[i].Extensions = append(out[i].Extensions, se)
					}
				}
			}
			if len(sc.TypedProps) > 0 {
				for _, stp := range sc.TypedProps {
					replaced := false
					for idx, etp := range out[i].TypedProps {
						if strings.EqualFold(etp.Code, stp.Code) && (stp.Code == "order" || stp.Code == "label" || stp.Code == "weight") {
							out[i].TypedProps[idx] = stp
							replaced = true
							break
						}
					}
					if !replaced {
						out[i].TypedProps = append(out[i].TypedProps, stp)
					}
				}
				if out[i].Properties == nil {
					out[i].Properties = make(map[string]string)
				}
				for k, v := range sc.Properties {
					out[i].Properties[k] = v
				}
			}
		}
	}
	return out, nil
}

// resolveValueSetMeta resolves ValueSet resource map and metadata from inline, #contained, tx-resource, store, or IG.
func (s *Server) resolveValueSetMeta(ctx context.Context, tenant, vsID, vsURL string, inlineVS map[string]any) (map[string]any, txValueSetMeta, string, *txEvalError) {
	ec := txEvalContextFrom(ctx)
	trimmedURL := strings.TrimSpace(vsURL)

	// 1. Contained ValueSet reference (#id)
	if strings.HasPrefix(trimmedURL, "#") && ec != nil {
		refID := strings.TrimPrefix(trimmedURL, "#")
		if cm, ok := ec.ContainedVS[refID]; ok {
			return cm, extractValueSetMeta(cm, trimmedURL), trimmedURL, nil
		}
		return nil, txValueSetMeta{}, trimmedURL, &txEvalError{
			HTTPStatus:  http.StatusNotFound,
			IssueCode:   "not-found",
			TxIssueType: "not-found",
			MessageID:   "VALUESET_NOT_FOUND",
			Message:     fmt.Sprintf("Contained ValueSet %q not found", trimmedURL),
		}
	}

	// 2. Explicit inline ValueSet
	if inlineVS != nil {
		return inlineVS, extractValueSetMeta(inlineVS, trimmedURL), trimmedURL, nil
	}

	baseURL, reqVersion := canonicalSplit(trimmedURL)
	if reqVersion == "" && ec != nil {
		if ec.ValueSetVersion != "" {
			reqVersion = ec.ValueSetVersion
		} else if dv := ec.DefaultValueSetVersion[baseURL]; dv != "" {
			reqVersion = dv
		}
	}

	// 3. Request-scoped tx-resources
	if ec != nil && len(ec.TxResources) > 0 {
		if m := findValueSetInList(ec.TxResources, vsID, baseURL, reqVersion); m != nil {
			meta := extractValueSetMeta(m, firstNonEmpty(baseURL, trimmedURL))
			return m, meta, meta.canonical(), nil
		}
	}

	// 4. Tenant store by ID
	if vsID != "" && s.store != nil {
		rec, err := s.store.ReadResourceWithMeta(ctx, tenant, "ValueSet", vsID)
		if err == nil {
			if m, mErr := s.protoToFHIRMapWithMeta("ValueSet", rec.ResourceProto, rec.ResVersion, rec.LastUpdated); mErr == nil {
				meta := extractValueSetMeta(m, trimmedURL)
				return m, meta, firstNonEmpty(meta.canonical(), trimmedURL), nil
			}
		} else if igVS := s.lookupIGValueSet(vsID, vsURL); igVS != nil {
			meta := extractValueSetMeta(igVS, trimmedURL)
			return igVS, meta, firstNonEmpty(meta.canonical(), trimmedURL), nil
		} else {
			for _, candURL := range []string{"http://hl7.org/fhir/ValueSet/" + vsID, "http://hl7.org/fhir/us/core/ValueSet/" + vsID} {
				if _, ok := builtInValueSetToCodeSystem[candURL]; ok {
					return nil, txValueSetMeta{URL: candURL, Status: "active"}, candURL, nil
				}
			}
			if trimmedURL == "" {
				return nil, txValueSetMeta{}, "", &txEvalError{
					HTTPStatus:  http.StatusNotFound,
					IssueCode:   "not-found",
					TxIssueType: "not-found",
					Message:     err.Error(),
				}
			}
		}
	}

	// 5. Tenant store by canonical URL (+ version)
	if baseURL != "" && s.store != nil {
		sr, err := s.store.Search(ctx, store.SearchParams{
			TenantID: tenant,
			ResType:  "ValueSet",
			URIs:     map[string]string{"url": baseURL},
			Count:    20,
		})
		if err != nil || len(sr.Matches) == 0 {
			sr, err = s.store.Search(ctx, store.SearchParams{
				TenantID: tenant,
				ResType:  "ValueSet",
				Tokens:   map[string]string{"url": baseURL},
				Count:    20,
			})
		}
		if err == nil && len(sr.Matches) > 0 {
			for _, res := range sr.Matches {
				if m, convErr := s.protoToFHIRMapWithMeta("ValueSet", res.ResourceProto, res.ResVersion, res.LastUpdated); convErr == nil {
					mv := strField(m, "version")
					if reqVersion == "" || mv == reqVersion {
						meta := extractValueSetMeta(m, baseURL)
						return m, meta, firstNonEmpty(meta.canonical(), trimmedURL), nil
					}
				}
			}
		}
	}

	// 6. IG package ValueSets
	if igVS := s.lookupIGValueSet(vsID, vsURL); igVS != nil {
		igVer := strField(igVS, "version")
		if reqVersion == "" || igVer == reqVersion {
			meta := extractValueSetMeta(igVS, baseURL)
			return igVS, meta, firstNonEmpty(meta.canonical(), trimmedURL), nil
		}
	}

	// 7. Built-in ValueSets
	if _, ok := builtInValueSetToCodeSystem[baseURL]; ok {
		return nil, txValueSetMeta{URL: baseURL, Version: reqVersion, Status: "active"}, trimmedURL, nil
	}
	if _, ok := builtInCodeSystems[baseURL]; ok {
		return nil, txValueSetMeta{URL: baseURL, Version: reqVersion, Status: "active"}, trimmedURL, nil
	}

	missingRef := firstNonEmpty(trimmedURL, vsID)
	if reqVersion != "" && baseURL != "" && !strings.Contains(missingRef, "|") {
		missingRef = baseURL + "|" + reqVersion
	}
	return nil, txValueSetMeta{}, missingRef, nil
}

func findValueSetInList(list []map[string]any, vsID, baseURL, reqVersion string) map[string]any {
	var fallback map[string]any
	for _, res := range list {
		if res == nil || res["resourceType"] != "ValueSet" {
			continue
		}
		rURL := strField(res, "url")
		rID := strField(res, "id")
		rVer := strField(res, "version")
		if vsID != "" && rID == vsID && baseURL == "" {
			return res
		}
		if baseURL != "" && rURL == baseURL {
			if reqVersion != "" {
				if rVer == reqVersion {
					return res
				}
				continue
			}
			fallback = res
		}
	}
	return fallback
}

func extractValueSetMeta(vsMap map[string]any, fallbackURL string) txValueSetMeta {
	meta := txValueSetMeta{
		ID:              strField(vsMap, "id"),
		URL:             firstNonEmpty(strField(vsMap, "url"), fallbackURL),
		Version:         strField(vsMap, "version"),
		Name:            strField(vsMap, "name"),
		Title:           strField(vsMap, "title"),
		Status:          strField(vsMap, "status"),
		StandardsStatus: extractStandardsStatusExt(vsMap),
		Date:            strField(vsMap, "date"),
		Publisher:       strField(vsMap, "publisher"),
	}
	if exp, ok := vsMap["experimental"].(bool); ok {
		meta.Experimental = &exp
	}
	if exts, ok := vsMap["extension"].([]any); ok {
		meta.Extensions = exts
	}
	if c, ok := vsMap["compose"].(map[string]any); ok {
		meta.Compose = c
	}
	if ct, ok := vsMap["contained"].([]any); ok {
		meta.Contained = ct
	}
	return meta
}

func collectContainedValueSets(vsMap map[string]any) map[string]map[string]any {
	out := make(map[string]map[string]any)
	rawContained, _ := vsMap["contained"].([]any)
	for _, rc := range rawContained {
		cm, ok := rc.(map[string]any)
		if !ok {
			continue
		}
		if cm["resourceType"] == "ValueSet" {
			if id := strField(cm, "id"); id != "" {
				out[id] = cm
			}
		}
	}
	return out
}

// evaluateValueSetFull resolves a ValueSet including tx-resource, contained, filters, excludes, and cycle checks.
func (s *Server) evaluateValueSetFull(ctx context.Context, tenant, vsID, vsURL string, inlineVS map[string]any, depth int, allowFederation bool) (txValueSetMeta, []terminologyConcept, *txEvalError) {
	if depth > 10 {
		return txValueSetMeta{}, nil, &txEvalError{
			HTTPStatus:  http.StatusUnprocessableEntity,
			IssueCode:   "processing",
			TxIssueType: "vs-invalid",
			MessageID:   "VALUESET_CIRCULAR_REFERENCE",
			Message:     "ValueSet circular reference detected (nesting depth exceeded)",
		}
	}

	ec := txEvalContextFrom(ctx)
	if ec == nil {
		ec = &txEvalContext{
			ContainedVS: make(map[string]map[string]any),
			VisitedVS:   make(map[string]bool),
		}
		ctx = withTxEvalContext(ctx, ec)
	}

	cycleKey := firstNonEmpty(strings.TrimSpace(vsURL), vsID)
	if cycleKey != "" && ec.VisitedVS[cycleKey] {
		return txValueSetMeta{}, nil, &txEvalError{
			HTTPStatus:  http.StatusUnprocessableEntity,
			IssueCode:   "processing",
			TxIssueType: "vs-invalid",
			MessageID:   "VALUESET_CIRCULAR_REFERENCE",
			Message:     fmt.Sprintf("The value set %q has a circular reference to itself", cycleKey),
		}
	}
	if cycleKey != "" {
		ec.VisitedVS[cycleKey] = true
		defer func() { delete(ec.VisitedVS, cycleKey) }()
	}

	vsMap, meta, resolvedCanon, evalErr := s.resolveValueSetMeta(ctx, tenant, vsID, vsURL, inlineVS)
	if evalErr != nil {
		return txValueSetMeta{}, nil, evalErr
	}

	if vsMap != nil {
		if depth > 0 && meta.canonical() != "" && !strings.HasPrefix(strings.TrimSpace(vsURL), "#") {
			ec.recordUsedValueSet(meta.canonical())
		}
		if meta.canonical() != "" && !strings.HasPrefix(strings.TrimSpace(vsURL), "#") {
			ec.recordStatusWarnings(meta.canonical(), "", meta.StandardsStatus, meta.Experimental)
		}
		if rawVSExt, ok := vsMap["extension"].([]any); ok {
			prevSupps := ec.RequestedSupplements
			var addedSupps []string
			for _, re := range rawVSExt {
				em, ok := re.(map[string]any)
				if !ok {
					continue
				}
				if strField(em, "url") == "http://hl7.org/fhir/StructureDefinition/valueset-supplement" {
					if sc := firstNonEmpty(strField(em, "valueCanonical"), strField(em, "valueUri")); sc != "" {
						addedSupps = append(addedSupps, sc)
					}
				}
			}
			if len(addedSupps) > 0 {
				nextSupps := make([]string, len(prevSupps), len(prevSupps)+len(addedSupps))
				copy(nextSupps, prevSupps)
				for _, sc := range addedSupps {
					nextSupps = appendUniqueString(nextSupps, sc)
				}
				ec.RequestedSupplements = nextSupps
				defer func() { ec.RequestedSupplements = prevSupps }()
			}
		}
		if canonicalKey := meta.canonical(); canonicalKey != "" && canonicalKey != cycleKey {
			if ec.VisitedVS[canonicalKey] {
				return txValueSetMeta{}, nil, &txEvalError{
					HTTPStatus:  http.StatusUnprocessableEntity,
					IssueCode:   "processing",
					TxIssueType: "vs-invalid",
					MessageID:   "VALUESET_CIRCULAR_REFERENCE",
					Message:     fmt.Sprintf("The value set %q has a circular reference to itself", canonicalKey),
				}
			}
			ec.VisitedVS[canonicalKey] = true
			defer func() { delete(ec.VisitedVS, canonicalKey) }()
		}

		// Register contained resources from this ValueSet on the shared eval context (saving/restoring ContainedVS)
		if contained := collectContainedValueSets(vsMap); len(contained) > 0 {
			prevContained := ec.ContainedVS
			merged := make(map[string]map[string]any, len(prevContained)+len(contained))
			for k, v := range prevContained {
				merged[k] = v
			}
			for k, v := range contained {
				merged[k] = v
			}
			ec.ContainedVS = merged
			defer func() { ec.ContainedVS = prevContained }()
		}

		concepts := extractConceptsFromValueSetMap(vsMap)
		if len(concepts) == 0 {
			if allowFederation && s.txClient != nil && s.valueSetMapNeedsExternalFederation(ctx, tenant, vsMap, depth) {
				if txVS, txErr := s.expandValueSetViaTxClient(ctx, map[string]string{"url": firstNonEmpty(meta.URL, resolvedCanon)}, vsID, meta.URL, inlineVS, vsMap); txErr == nil {
					if txConcepts := extractConceptsFromValueSetMap(txVS); len(txConcepts) > 0 {
						return meta, deduplicateTerminologyConcepts(txConcepts), nil
					}
				} else if ue, ok := txclient.AsUpstreamError(txErr); ok && ue.IsTransient() && !s.txClient.FailOpen() {
					return txValueSetMeta{}, nil, &txEvalError{
						HTTPStatus:  http.StatusBadGateway,
						IssueCode:   "exception",
						TxIssueType: "exception",
						Message:     txErr.Error(),
					}
				}
			}
			if compose, ok := vsMap["compose"].(map[string]any); ok {
				includeInactive := true
				if b, ok := compose["inactive"].(bool); ok && !b {
					includeInactive = false
				}
				if includes, ok := compose["include"].([]any); ok {
					for _, inc := range includes {
						incMap, ok := inc.(map[string]any)
						if !ok {
							continue
						}
						incConcepts, incErr := s.evaluateComposeConceptSetStrict(ctx, tenant, incMap, depth, allowFederation)
						if incErr != nil {
							return meta, nil, incErr
						}
						for _, c := range incConcepts {
							if !includeInactive && c.Inactive {
								continue
							}
							concepts = append(concepts, c)
						}
					}
				}
				if excludes, ok := compose["exclude"].([]any); ok && len(excludes) > 0 {
					var excluded []terminologyConcept
					for _, exc := range excludes {
						excMap, ok := exc.(map[string]any)
						if !ok {
							continue
						}
						excConcepts, excErr := s.evaluateComposeConceptSetStrict(ctx, tenant, excMap, depth, allowFederation)
						if excErr != nil {
							return meta, nil, excErr
						}
						excluded = append(excluded, excConcepts...)
					}
					if len(excluded) > 0 {
						kept := make([]terminologyConcept, 0, len(concepts))
						for _, c := range concepts {
							isExcl := false
							for _, ex := range excluded {
								if ex.Code == c.Code && (ex.System == "" || c.System == "" || strings.EqualFold(ex.System, c.System)) {
									isExcl = true
									break
								}
							}
							if !isExcl {
								kept = append(kept, c)
							}
						}
						concepts = kept
					}
				}
			}
		}
		return meta, deduplicateTerminologyConcepts(concepts), nil
	}

	// Built-in ValueSet / CodeSystem URL fallback
	baseVSURL := stripCanonicalVersion(firstNonEmpty(resolvedCanon, vsURL))
	targetCS := builtInValueSetToCodeSystem[baseVSURL]
	if targetCS == "" {
		targetCS = baseVSURL
	}
	if csDef, ok := builtInCodeSystems[targetCS]; ok {
		ec.recordUsedCodeSystem(csDef.URL + "|4.0.1")
		if depth > 0 {
			if _, isBuiltInVS := builtInValueSetToCodeSystem[baseVSURL]; isBuiltInVS {
				ec.recordUsedValueSet(baseVSURL + "|4.0.1")
			}
		}
		if allowFederation && s.txClient != nil && partialBuiltInCodeSystems[targetCS] && vsURL != "" {
			if txVS, txErr := s.txClient.ExpandValueSet(ctx, map[string]string{"url": vsURL}, nil); txErr == nil {
				txMeta := extractValueSetMeta(txVS, vsURL)
				if txMeta.Name == "" {
					txMeta.Name = csDef.Name
				}
				return txMeta, deduplicateTerminologyConcepts(extractConceptsFromValueSetMap(txVS)), nil
			} else if ue, ok := txclient.AsUpstreamError(txErr); ok && ue.IsTransient() && !s.txClient.FailOpen() {
				return txValueSetMeta{}, nil, &txEvalError{
					HTTPStatus: http.StatusBadGateway,
					IssueCode:  "exception",
					Message:    txErr.Error(),
				}
			}
		}
		return txValueSetMeta{URL: firstNonEmpty(vsURL, targetCS), Version: "4.0.1", Name: csDef.Name, Status: "active"}, csDef.Concepts, nil
	}

	if allowFederation && s.txClient != nil && vsURL != "" {
		txVS, txErr := s.txClient.ExpandValueSet(ctx, map[string]string{"url": vsURL}, nil)
		if txErr == nil {
			txMeta := extractValueSetMeta(txVS, vsURL)
			return txMeta, deduplicateTerminologyConcepts(extractConceptsFromValueSetMap(txVS)), nil
		}
		return txValueSetMeta{}, nil, &txEvalError{HTTPStatus: http.StatusNotFound, IssueCode: "not-found", Message: txErr.Error()}
	}

	return txValueSetMeta{}, nil, &txEvalError{
		HTTPStatus:  http.StatusNotFound,
		IssueCode:   "not-found",
		TxIssueType: "not-found",
		MessageID:   "VALUESET_NOT_FOUND",
		Message:     fmt.Sprintf("ValueSet %q not found", firstNonEmpty(resolvedCanon, vsURL, vsID)),
	}
}

func extractFilterOp(fm map[string]any) string {
	op := strField(fm, "op")
	checkExts := func(raw any) {
		rawExt, ok := raw.([]any)
		if !ok {
			return
		}
		for _, re := range rawExt {
			em, ok := re.(map[string]any)
			if !ok {
				continue
			}
			extURL := strField(em, "url")
			if extURL == r5ExtVSFilterOp || extURL == r6ExtVSFilterOp {
				if vc := strField(em, "valueCode"); vc != "" {
					op = vc
				}
			}
		}
	}
	checkExts(fm["extension"])
	if opElem, ok := fm["_op"].(map[string]any); ok {
		checkExts(opElem["extension"])
	}
	return strings.ToLower(strings.TrimSpace(op))
}

func codeExistsInCS(concepts []terminologyConcept, target string, caseSensitive bool) (terminologyConcept, bool) {
	for _, c := range concepts {
		if caseSensitive {
			if c.Code == target {
				return c, true
			}
		} else if strings.EqualFold(c.Code, target) {
			return c, true
		}
	}
	return terminologyConcept{}, false
}

func (s *Server) evaluateComposeConceptSetStrict(ctx context.Context, tenant string, setMap map[string]any, depth int, allowFederation bool) ([]terminologyConcept, *txEvalError) {
	sys := strField(setMap, "system")
	ver := strField(setMap, "version")
	ec := txEvalContextFrom(ctx)
	sysCanon := sys
	if sys != "" && ver != "" {
		sysCanon = sys + "|" + ver
	}
	if ec != nil && sys != "" {
		if fv := ec.ForceSystemVersion[sys]; fv != "" {
			sysCanon = sys + "|" + fv
		} else if ver == "" && ec.SystemVersion[sys] != "" {
			sysCanon = sys + "|" + ec.SystemVersion[sys]
		}
	}

	if rawMod, ok := setMap["modifierExtension"].([]any); ok && len(rawMod) > 0 {
		return nil, &txEvalError{
			HTTPStatus:  http.StatusUnprocessableEntity,
			IssueCode:   "not-supported",
			TxIssueType: "vs-invalid",
			Message:     "Unrecognized modifierExtension on ValueSet compose conceptSet",
		}
	}

	var sysConcepts []terminologyConcept
	hasSysCriteria := false

	rawConcepts, hasEnum := setMap["concept"].([]any)
	rawFilters, hasFilter := setMap["filter"].([]any)

	if hasEnum && len(rawConcepts) > 0 {
		hasSysCriteria = true
		var csMeta txCodeSystemMeta
		var csAll []terminologyConcept
		var csErr *txEvalError
		if sys != "" {
			csMeta, csAll, csErr = s.resolveCodeSystemFull(ctx, tenant, "", sysCanon, nil)
		}
		isComplete := csErr == nil && (csMeta.Content == "" || csMeta.Content == "complete")
		for _, rc := range rawConcepts {
			cm, ok := rc.(map[string]any)
			if !ok {
				continue
			}
			code := strField(cm, "code")
			disp := strField(cm, "display")
			if code == "" {
				continue
			}
			if csErr == nil && isComplete {
				found, exists := codeExistsInCS(csAll, code, csMeta.isCaseSensitive())
				if !exists {
					return nil, &txEvalError{
						HTTPStatus:  http.StatusUnprocessableEntity,
						IssueCode:   "code-invalid",
						TxIssueType: "invalid-code",
						MessageID:   "VALUESET_EXPANSION_INCLUDE_UNKNOWN_CODE_ERROR",
						Message:     fmt.Sprintf("Code %q is not in CodeSystem %q", code, firstNonEmpty(csMeta.canonical(), sys)),
					}
				}
				merged := found
				if disp != "" {
					merged.Display = disp
				}
				if rawExts, ok := cm["extension"].([]any); ok {
					for _, re := range rawExts {
						em, ok := re.(map[string]any)
						if !ok {
							continue
						}
						switch strField(em, "url") {
						case "http://hl7.org/fhir/StructureDefinition/valueset-conceptOrder":
							var fVal float64
							switch v := em["valueInteger"].(type) {
							case float64:
								fVal = v
							case int:
								fVal = float64(v)
							}
							merged.TypedProps = upsertConceptProp(merged.TypedProps, txPropertyValue{Code: "order", ValueType: "valueDecimal", RawValue: fVal, StrValue: strconv.FormatFloat(fVal, 'f', -1, 64), ExpandOnly: true})
						case "http://hl7.org/fhir/StructureDefinition/valueset-label":
							if lbl := strField(em, "valueString"); lbl != "" {
								merged.TypedProps = upsertConceptProp(merged.TypedProps, txPropertyValue{Code: "label", ValueType: "valueString", RawValue: lbl, StrValue: lbl, ExpandOnly: true})
							}
						case "http://hl7.org/fhir/StructureDefinition/itemWeight":
							if wv, ok := em["valueDecimal"].(float64); ok {
								merged.TypedProps = upsertConceptProp(merged.TypedProps, txPropertyValue{Code: "weight", ValueType: "valueDecimal", RawValue: wv, StrValue: strconv.FormatFloat(wv, 'f', -1, 64), ExpandOnly: true})
							}
						case "http://hl7.org/fhir/StructureDefinition/valueset-concept-definition", "http://hl7.org/fhir/StructureDefinition/rendering-style", "http://hl7.org/fhir/StructureDefinition/rendering-xhtml":
							extURL := strField(em, "url")
							replaced := false
							for idx, existing := range merged.Extensions {
								if strField(existing, "url") == extURL {
									merged.Extensions[idx] = em
									replaced = true
									break
								}
							}
							if !replaced {
								merged.Extensions = append(merged.Extensions, em)
							}
						case "http://hl7.org/fhir/StructureDefinition/valueset-deprecated":
							merged.Extensions = append(merged.Extensions, em)
							if b, ok := em["valueBoolean"].(bool); ok && b {
								merged.DeprecatedInVS = true
							} else if strings.EqualFold(strField(em, "valueCode"), "true") {
								merged.DeprecatedInVS = true
							}
						case "http://hl7.org/fhir/StructureDefinition/structuredefinition-standards-status":
							merged.Extensions = append(merged.Extensions, em)
							if strings.EqualFold(strField(em, "valueCode"), "deprecated") {
								merged.DeprecatedInVS = true
							}
						}
					}
				}
				if rawDes, ok := cm["designation"].([]any); ok {
					for _, rd := range rawDes {
						dm, ok := rd.(map[string]any)
						if !ok {
							continue
						}
						nd := txDesignation{Language: strField(dm, "language"), Value: strField(dm, "value")}
						if u, ok := dm["use"].(map[string]any); ok {
							nd.Use = u
						}
						if rawDExt, ok := dm["extension"].([]any); ok {
							for _, rde := range rawDExt {
								if em, ok := rde.(map[string]any); ok && !strings.Contains(strField(em, "url"), "unknown-extension") {
									nd.Extensions = append(nd.Extensions, em)
								}
							}
						}
						if nd.Value != "" {
							merged.Designations = append(merged.Designations, nd)
						}
					}
				}
				sysConcepts = append(sysConcepts, merged)
			} else {
				sysConcepts = append(sysConcepts, terminologyConcept{System: sys, Code: code, Display: disp})
			}
		}
	} else if hasFilter && len(rawFilters) > 0 && sys != "" {
		hasSysCriteria = true
		csMeta, csAll, csErr := s.resolveCodeSystemFull(ctx, tenant, "", sysCanon, nil)
		if csErr != nil {
			return nil, csErr
		}
		parentsByCode := buildCodeSystemParentsMap(csAll)
		// Validate filters up-front
		compiledRegex := make([]*regexp.Regexp, len(rawFilters))
		filters := slices.Clone(rawFilters)
		for idx, rf := range rawFilters {
			fm, ok := rf.(map[string]any)
			if !ok {
				continue
			}
			if rawMod, ok := fm["modifierExtension"].([]any); ok && len(rawMod) > 0 {
				extURL := ""
				if rm, ok := rawMod[0].(map[string]any); ok {
					extURL = strField(rm, "url")
				}
				return nil, &txEvalError{
					HTTPStatus:  http.StatusUnprocessableEntity,
					IssueCode:   "business-rule",
					TxIssueType: "vs-invalid",
					MessageID:   "VALUESET_MODIFIER_EXTENSION_UNKNOWN",
					Message:     fmt.Sprintf("Unrecognized modifierExtension %q on ValueSet filter", extURL),
					Location:    fmt.Sprintf("ValueSet.compose.include[0].filter[%d]", idx),
					Expression:  fmt.Sprintf("ValueSet.compose.include[0].filter[%d]", idx),
				}
			}
			prop := strField(fm, "property")
			op := extractFilterOp(fm)
			val := strField(fm, "value")
			switch op {
			case "=", "in", "not-in", "exists", "regex", "is-a", "descendent-of", "descendant-of", "is-not-a", "child-of", "generalizes", "descendent-leaf":
			default:
				return nil, &txEvalError{
					HTTPStatus:  http.StatusUnprocessableEntity,
					IssueCode:   "not-supported",
					TxIssueType: "invalid-data",
					Message:     fmt.Sprintf("Unsupported ValueSet filter operator %q", op),
				}
			}
			if val == "" {
				return nil, &txEvalError{
					HTTPStatus:  http.StatusUnprocessableEntity,
					IssueCode:   "invalid",
					TxIssueType: "vs-invalid",
					MessageID:   "UNABLE_TO_HANDLE_SYSTEM_FILTER_WITH_NO_VALUE",
					Message:     fmt.Sprintf("Unable to handle filter %s %s with no value in system %s", prop, op, sys),
					Location:    fmt.Sprintf("ValueSet.compose.include[0].filter[%d]", idx),
					Expression:  fmt.Sprintf("ValueSet.compose.include[0].filter[%d]", idx),
				}
			}
			if op == "is-a" || op == "descendent-of" || op == "descendant-of" || op == "is-not-a" || op == "child-of" || op == "generalizes" {
				stored, ok := codeExistsInCS(csAll, val, csMeta.isCaseSensitive())
				if !ok {
					return nil, &txEvalError{
						HTTPStatus:  http.StatusUnprocessableEntity,
						IssueCode:   "code-invalid",
						TxIssueType: "invalid-code",
						MessageID:   "VALUESET_EXPANSION_FILTER_UNKNOWN_CODE_ERROR",
						Message:     fmt.Sprintf("The filter %s %s %s did not match any known code in %s", prop, op, val, sys),
					}
				}
				if stored.Code != val {
					// The hierarchy is keyed by the stored code, so a filter value in another case must match it.
					withStoredCode := maps.Clone(fm)
					withStoredCode["value"] = stored.Code
					filters[idx] = withStoredCode
				}
			}
			if op == "regex" {
				// Per FHIR R4 spec, regex in ValueSet.compose.include.filter must match the entire string (^...$)
				re, err := regexp.Compile("^(?:" + val + ")$")
				if err != nil {
					return nil, &txEvalError{
						HTTPStatus:  http.StatusUnprocessableEntity,
						IssueCode:   "invalid",
						TxIssueType: "invalid-data",
						Message:     fmt.Sprintf("Invalid filter regex %q: %v", val, err),
					}
				}
				compiledRegex[idx] = re
			}
		}

		for _, c := range csAll {
			matchedAll := true
			for idx, rf := range filters {
				fm, ok := rf.(map[string]any)
				if !ok {
					continue
				}
				if !matchesRichCodeSystemFilter(csMeta, c, fm, extractFilterOp(fm), compiledRegex[idx], parentsByCode, csMeta.isCaseSensitive()) {
					matchedAll = false
					break
				}
			}
			if matchedAll {
				sysConcepts = append(sysConcepts, c)
			}
		}
	} else if sys != "" {
		hasSysCriteria = true
		_, csAll, csErr := s.resolveCodeSystemFull(ctx, tenant, "", sysCanon, nil)
		if csErr != nil {
			return nil, csErr
		}
		sysConcepts = append(sysConcepts, csAll...)
	}

	var vsConcepts []terminologyConcept
	hasVSCriteria := false
	if rawVSList, ok := setMap["valueSet"].([]any); ok && len(rawVSList) > 0 {
		for idx, rawVS := range rawVSList {
			vsCanon, _ := rawVS.(string)
			vsCanon = strings.TrimSpace(vsCanon)
			if vsCanon == "" {
				continue
			}
			_, nested, nestedErr := s.evaluateValueSetFull(ctx, tenant, "", vsCanon, nil, depth+1, allowFederation)
			if nestedErr != nil {
				if nestedErr.MessageID == "VALUESET_NOT_FOUND" {
					baseNested, reqVerNested := canonicalSplit(vsCanon)
					if reqVerNested == "" && ec != nil {
						reqVerNested = ec.DefaultValueSetVersion[baseNested]
					}
					if reqVerNested != "" {
						return nil, &txEvalError{
							HTTPStatus:  http.StatusNotFound,
							IssueCode:   "not-found",
							TxIssueType: "not-found",
							MessageID:   "VS_EXP_IMPORT_UNK_PINNED",
							Message:     fmt.Sprintf("Unable to find imported value set '%s|%s'", baseNested, reqVerNested),
						}
					}
				}
				return nil, nestedErr
			}
			if !hasVSCriteria || idx == 0 {
				vsConcepts = nested
				hasVSCriteria = true
			} else {
				vsConcepts = intersectTerminologyConcepts(vsConcepts, nested)
			}
		}
	}

	if hasSysCriteria && hasVSCriteria {
		return intersectTerminologyConcepts(sysConcepts, vsConcepts), nil
	}
	if hasSysCriteria {
		return sysConcepts, nil
	}
	return vsConcepts, nil
}

func matchesRichCodeSystemFilter(csMeta txCodeSystemMeta, c terminologyConcept, fm map[string]any, op string, re *regexp.Regexp, parentsByCode map[string][]string, caseSensitive bool) bool {
	prop := strField(fm, "property")
	val := strField(fm, "value")
	propCanon := csMeta.canonicalPropName(prop)
	propLow := strings.ToLower(prop)

	// Collect all values for this property on the concept (handling multi-valued properties like "dup")
	var targetVals []string
	switch propCanon {
	case "", "code", "concept":
		targetVals = []string{c.Code}
	case "display":
		targetVals = []string{c.Display}
	case "inactive":
		targetVals = []string{strconv.FormatBool(c.Inactive)}
	case "deprecated":
		isDepr := (c.ExplicitDeprecated != nil && *c.ExplicitDeprecated) || strings.EqualFold(c.Status, "deprecated")
		targetVals = []string{strconv.FormatBool(isDepr)}
	case "notSelectable", "abstract":
		if c.ExplicitNotSelectable != nil {
			targetVals = []string{strconv.FormatBool(*c.ExplicitNotSelectable)}
		}
	case "status":
		effStatus := firstNonEmpty(c.ExplicitStatus, c.Status)
		if effStatus != "" {
			targetVals = []string{effStatus}
		}
	default:
		matchCode := prop
		if strings.HasPrefix(propCanon, "custom:") {
			matchCode = strings.TrimPrefix(propCanon, "custom:")
		}
		for _, tp := range c.TypedProps {
			if strings.EqualFold(tp.Code, matchCode) {
				targetVals = append(targetVals, tp.StrValue)
			}
		}
	}

	eqVal := func(a, b string) bool {
		if propLow == "code" || propLow == "concept" {
			if caseSensitive {
				return a == b
			}
			return strings.EqualFold(a, b)
		}
		return a == b
	}

	switch op {
	case "=":
		for _, tv := range targetVals {
			if eqVal(tv, val) {
				return true
			}
		}
		return false
	case "in":
		parts := strings.Split(val, ",")
		for _, p := range parts {
			trimmed := strings.TrimSpace(p)
			if trimmed == "" {
				continue
			}
			for _, tv := range targetVals {
				if eqVal(tv, trimmed) {
					return true
				}
			}
		}
		return false
	case "not-in":
		parts := strings.Split(val, ",")
		for _, p := range parts {
			trimmed := strings.TrimSpace(p)
			if trimmed == "" {
				continue
			}
			for _, tv := range targetVals {
				if eqVal(tv, trimmed) {
					return false
				}
			}
		}
		return true
	case "is-a":
		return codeIsAncestorOrEqual(val, c.Code, parentsByCode, true)
	case "descendent-of", "descendant-of":
		return codeIsAncestorOrEqual(val, c.Code, parentsByCode, false)
	case "is-not-a":
		return !codeIsAncestorOrEqual(val, c.Code, parentsByCode, true)
	case "child-of":
		for _, p := range parentsByCode[c.Code] {
			if eqVal(p, val) {
				return true
			}
		}
		return false
	case "generalizes":
		return codeIsAncestorOrEqual(c.Code, val, parentsByCode, true)
	case "descendent-leaf":
		return codeIsAncestorOrEqual(val, c.Code, parentsByCode, false) && len(c.ChildCodes) == 0
	case "regex":
		if re == nil {
			return false
		}
		for _, tv := range targetVals {
			if re.MatchString(tv) {
				return true
			}
		}
		return false
	case "exists":
		wantExists := strings.EqualFold(strings.TrimSpace(val), "true")
		hasVal := false
		for _, tv := range targetVals {
			if strings.TrimSpace(tv) != "" {
				hasVal = true
				break
			}
		}
		return wantExists == hasVal
	default:
		return false
	}
}

func selectDisplayForLanguage(c terminologyConcept, lang string) string {
	if lang == "" {
		return c.Display
	}
	langLow := strings.ToLower(strings.TrimSpace(lang))
	baseLang, _, _ := strings.Cut(langLow, "-")
	// Prefer exact language match with preferredForLanguage designation
	for _, d := range c.Designations {
		dl := strings.ToLower(d.Language)
		if dl == langLow && strField(d.Use, "code") == "preferredForLanguage" {
			return d.Value
		}
	}
	// Exact language match
	for _, d := range c.Designations {
		if strings.ToLower(d.Language) == langLow {
			return d.Value
		}
	}
	// Prefix base language match (e.g. "de" matches "de-AT" or vice-versa)
	for _, d := range c.Designations {
		dl := strings.ToLower(d.Language)
		dlBase, _, _ := strings.Cut(dl, "-")
		if dl == baseLang || dlBase == langLow || (baseLang != "" && dlBase == baseLang) {
			return d.Value
		}
	}
	return c.Display
}

func collectComposeProperties(vsMeta txValueSetMeta) []string {
	var props []string
	if vsMeta.Compose == nil {
		return nil
	}
	if rawExt, ok := vsMeta.Compose["extension"].([]any); ok {
		for _, re := range rawExt {
			em, ok := re.(map[string]any)
			if !ok {
				continue
			}
			if strField(em, "url") == r5ExtVSComposeProperty {
				if vc := strField(em, "valueCode"); vc != "" {
					props = appendUniqueString(props, vc)
				} else if vs := strField(em, "valueString"); vs != "" {
					props = appendUniqueString(props, vs)
				}
			}
		}
	}
	return props
}

func hasValueSetImport(vsMeta txValueSetMeta) bool {
	if vsMeta.Compose == nil {
		return false
	}
	if includes, ok := vsMeta.Compose["include"].([]any); ok {
		for _, inc := range includes {
			if im, ok := inc.(map[string]any); ok {
				if vs, ok := im["valueSet"].([]any); ok && len(vs) > 0 {
					return true
				}
			}
		}
	}
	return false
}

func vsExcludesInactive(vsMeta txValueSetMeta) bool {
	if vsMeta.Compose == nil {
		return false
	}
	b, ok := vsMeta.Compose["inactive"].(bool)
	return ok && !b
}

func hasEnumeratedInclude(vsMeta txValueSetMeta) bool {
	if vsMeta.Compose == nil {
		return false
	}
	if includes, ok := vsMeta.Compose["include"].([]any); ok {
		for _, inc := range includes {
			if im, ok := inc.(map[string]any); ok {
				if cs, ok := im["concept"].([]any); ok && len(cs) > 0 {
					return true
				}
			}
		}
	}
	return false
}

// buildExpansionFromEvaluation constructs a FHIR R4 ValueSet expansion response with R5->R4 property extensions.
func buildExpansionFromEvaluation(vsMeta txValueSetMeta, ec *txEvalContext, concepts []terminologyConcept, req txRequestParams) map[string]any {
	activeOnly := strings.EqualFold(req.Values["activeOnly"], "true")
	excludeNested := !strings.EqualFold(req.Values["excludeNested"], "false")
	if !req.Explicit["excludeNested"] {
		excludeNested = false
	}
	includeDef := strings.EqualFold(req.Values["includeDefinition"], "true")
	includeDesignations := strings.EqualFold(req.Values["includeDesignations"], "true")
	filter := strings.ToLower(strings.TrimSpace(req.Values["filter"]))

	dispLang := ec.DisplayLanguage

	// Requested properties for expansion output
	var requestedProps []string
	for _, p := range req.Multi["property"] {
		for part := range strings.SplitSeq(p, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				requestedProps = appendUniqueString(requestedProps, trimmed)
			}
		}
	}
	for _, cp := range collectComposeProperties(vsMeta) {
		requestedProps = appendUniqueString(requestedProps, cp)
	}

	// Filter concepts by activeOnly & text filter
	filtered := make([]terminologyConcept, 0, len(concepts))
	for _, c := range concepts {
		if activeOnly && c.Inactive {
			continue
		}
		disp := selectDisplayForLanguage(c, dispLang)
		if filter != "" {
			if !strings.Contains(strings.ToLower(c.Code), filter) && !strings.Contains(strings.ToLower(disp), filter) {
				continue
			}
		}
		filtered = append(filtered, c)
	}

	// Sort or preserve CodeSystem tree when nested
	total := len(filtered)
	offset := 0
	if req.Values["offset"] != "" {
		if n, err := strconv.Atoi(req.Values["offset"]); err == nil && n >= 0 {
			offset = n
		}
	}
	count := 1000
	if req.Values["count"] != "" {
		if n, err := strconv.Atoi(req.Values["count"]); err == nil && n >= 0 {
			count = n
		}
	}

	// Build expansion parameters
	var expParams []map[string]any
	if req.Explicit["excludeNested"] {
		expParams = append(expParams, map[string]any{"name": "excludeNested", "valueBoolean": excludeNested})
	}
	if req.Explicit["activeOnly"] {
		expParams = append(expParams, map[string]any{"name": "activeOnly", "valueBoolean": activeOnly})
	}
	if includeDef {
		expParams = append(expParams, map[string]any{"name": "includeDefinition", "valueBoolean": true})
	}
	if req.Explicit["count"] {
		expParams = append(expParams, map[string]any{"name": "count", "valueInteger": count})
	}
	if req.Explicit["offset"] {
		expParams = append(expParams, map[string]any{"name": "offset", "valueInteger": offset})
	}
	if dispLang != "" {
		expParams = append(expParams, map[string]any{"name": "displayLanguage", "valueCode": dispLang})
	}
	if includeDesignations {
		expParams = append(expParams, map[string]any{"name": "includeDesignations", "valueBoolean": true})
	}
	for _, dv := range req.Multi["default-valueset-version"] {
		if strings.TrimSpace(dv) != "" {
			expParams = append(expParams, map[string]any{"name": "default-valueset-version", "valueUri": strings.TrimSpace(dv)})
		}
	}
	for _, usedCS := range ec.UsedCodeSystems {
		expParams = append(expParams, map[string]any{"name": "used-codesystem", "valueUri": usedCS})
	}
	for _, usedVS := range ec.UsedValueSets {
		expParams = append(expParams, map[string]any{"name": "used-valueset", "valueUri": usedVS})
	}
	for _, usedSupp := range ec.UsedSupplements {
		expParams = append(expParams, map[string]any{"name": "used-supplement", "valueUri": usedSupp})
	}
	for _, usedFrag := range ec.UsedFragments {
		expParams = append(expParams, map[string]any{"name": "used-fragment", "valueUri": usedFrag})
	}
	for _, wd := range ec.WarningDeprecated {
		expParams = append(expParams, map[string]any{"name": "warning-deprecated", "valueUri": wd})
	}
	for _, ww := range ec.WarningWithdrawn {
		expParams = append(expParams, map[string]any{"name": "warning-withdrawn", "valueUri": ww})
	}
	for _, we := range ec.WarningExperimental {
		expParams = append(expParams, map[string]any{"name": "warning-experimental", "valueUri": we})
	}
	for _, wdr := range ec.WarningDraft {
		expParams = append(expParams, map[string]any{"name": "warning-draft", "valueUri": wdr})
	}

	declaredPropsUsed := make(map[string]string) // code -> uri
	wildcardProps := false
	explicitDefProp := false
	for _, rp := range requestedProps {
		if rp == "*" {
			wildcardProps = true
		}
		if strings.EqualFold(rp, "definition") {
			explicitDefProp = true
		}
	}

	buildContainsItem := func(c terminologyConcept) map[string]any {
		item := map[string]any{
			"system": c.System,
			"code":   c.Code,
		}
		if c.Abstract {
			item["abstract"] = true
		}
		if c.Inactive {
			item["inactive"] = true
		}
		if disp := selectDisplayForLanguage(c, dispLang); disp != "" {
			item["display"] = disp
		}
		if includeDesignations && len(c.Designations) > 0 {
			desigs := make([]map[string]any, 0, len(c.Designations))
			for _, d := range c.Designations {
				dm := map[string]any{"value": d.Value}
				lang := firstNonEmpty(d.Language, c.Language)
				if lang != "" {
					dm["language"] = lang
				}
				if len(d.Use) > 0 {
					dm["use"] = d.Use
				}
				if len(d.Extensions) > 0 {
					dm["extension"] = d.Extensions
				}
				desigs = append(desigs, dm)
			}
			item["designation"] = desigs
		}
		// Add R5-backport property extensions on contains (always emit status/order/label/weight, plus requested/wildcard properties)
		var propExts []map[string]any
		emitProp := func(code, valType string, val any) {
			if code == "" || valType == "" {
				return
			}
			if _, seen := declaredPropsUsed[code]; !seen {
				uri := ""
				if ec != nil {
					if dp, ok := ec.DeclaredProps[code]; ok {
						uri = dp.URI
					} else if code == "weight" {
						uri = fhirConceptPropsBase + "itemWeight"
					} else if code == "status" || code == "inactive" || code == "notSelectable" || code == "parent" || code == "child" || code == "deprecated" || code == "retired" || code == "synonym" || code == "definition" || code == "order" || code == "label" {
						uri = fhirConceptPropsBase + code
					}
				} else if code == "weight" {
					uri = fhirConceptPropsBase + "itemWeight"
				} else if code == "status" || code == "inactive" || code == "notSelectable" || code == "parent" || code == "child" || code == "definition" || code == "order" || code == "label" {
					uri = fhirConceptPropsBase + code
				}
				declaredPropsUsed[code] = uri
			}
			propExts = append(propExts, map[string]any{
				"url": r5ExtVSExpansionContainsProp,
				"extension": []map[string]any{
					{"url": "code", "valueCode": code},
					{"url": "value", valType: val},
				},
			})
		}
		emittedStatus := false
		for _, tp := range c.TypedProps {
			isStatus := strings.EqualFold(tp.Code, "status")
			want := (isStatus && c.Status != "" && !strings.EqualFold(c.Status, "active")) || tp.Code == "order" || tp.Code == "label" || tp.Code == "weight"
			if wildcardProps {
				want = true
			} else {
				for _, rp := range requestedProps {
					if strings.EqualFold(rp, tp.Code) {
						want = true
						break
					}
				}
			}
			if want {
				emitProp(tp.Code, tp.ValueType, tp.RawValue)
				if isStatus {
					emittedStatus = true
				}
			}
		}
		if !emittedStatus && c.Status != "" && !strings.EqualFold(c.Status, "active") {
			emitProp("status", "valueCode", c.Status)
		}
		if explicitDefProp && c.Definition != "" {
			emitProp("definition", "valueString", c.Definition)
		}
		if len(c.Extensions) > 0 || len(propExts) > 0 {
			allExts := make([]map[string]any, 0, len(c.Extensions)+len(propExts))
			allExts = append(allExts, c.Extensions...)
			allExts = append(allExts, propExts...)
			item["extension"] = allExts
		}
		return item
	}

	var contains []map[string]any
	if count > 0 {
		start := min(offset, total)
		end := min(start+count, total)
		page := filtered[start:end]

		if !excludeNested && filter == "" && offset == 0 && count >= total && !hasEnumeratedInclude(vsMeta) && (!hasValueSetImport(vsMeta) || req.Explicit["excludeNested"]) {
			// Preserve tree structure when all concepts fit
			nodeByCode := make(map[string]map[string]any, len(page))
			var roots []map[string]any
			inPage := make(map[string]bool, len(page))
			for _, c := range page {
				inPage[c.Code] = true
				nodeByCode[c.Code] = buildContainsItem(c)
			}
			for _, c := range page {
				node := nodeByCode[c.Code]
				if c.TreeParent != "" && inPage[c.TreeParent] {
					pNode := nodeByCode[c.TreeParent]
					kids, _ := pNode["contains"].([]map[string]any)
					pNode["contains"] = append(kids, node)
				} else {
					roots = append(roots, node)
				}
			}
			contains = roots
		} else {
			contains = make([]map[string]any, 0, len(page))
			for _, c := range page {
				contains = append(contains, buildContainsItem(c))
			}
		}
	}

	expansion := map[string]any{
		"identifier": "urn:uuid:" + uuid.NewString(),
		"timestamp":  time.Now().UTC().Format(time.RFC3339),
		"total":      total,
	}
	if req.Explicit["offset"] || offset > 0 {
		expansion["offset"] = offset
	}
	if len(expParams) > 0 {
		expansion["parameter"] = expParams
	}
	var expExts []map[string]any
	if len(ec.UsedFragments) > 0 {
		expExts = append(expExts, map[string]any{
			"url":          "http://hl7.org/fhir/StructureDefinition/valueset-unclosed",
			"valueBoolean": true,
		})
		expExts = append(expExts, map[string]any{
			"url":         "http://hl7.org/fhir/StructureDefinition/valueset-unclosed-reason",
			"valueString": fmt.Sprintf("Expansion truncated / incomplete due to fragment CodeSystem(s): %s", strings.Join(ec.UsedFragments, ", ")),
		})
	}
	if len(declaredPropsUsed) > 0 {
		propCodes := make([]string, 0, len(declaredPropsUsed))
		for k := range declaredPropsUsed {
			propCodes = append(propCodes, k)
		}
		sort.SliceStable(propCodes, func(i, j int) bool {
			ci, cj := propCodes[i], propCodes[j]
			ui, uj := declaredPropsUsed[ci], declaredPropsUsed[cj]
			// Order: empty-URI properties first (alphabetical), then "status", then properties with URIs (alphabetical).
			rank := func(c, u string) int {
				if u == "" {
					return 0
				}
				if c == "status" {
					return 1
				}
				return 2
			}
			ri, rj := rank(ci, ui), rank(cj, uj)
			if ri != rj {
				return ri < rj
			}
			return ci < cj
		})
		for _, code := range propCodes {
			subExts := []map[string]any{
				{"url": "code", "valueCode": code},
			}
			if uri := declaredPropsUsed[code]; uri != "" {
				subExts = append(subExts, map[string]any{"url": "uri", "valueUri": uri})
			}
			expExts = append(expExts, map[string]any{
				"url":       r5ExtVSExpansionProperty,
				"extension": subExts,
			})
		}
	}
	if len(expExts) > 0 {
		expansion["extension"] = expExts
	}
	if len(contains) > 0 {
		expansion["contains"] = contains
	}

	out := map[string]any{
		"resourceType": "ValueSet",
		"status":       firstNonEmpty(vsMeta.Status, "unknown"),
		"expansion":    expansion,
	}
	if vsMeta.ID != "" {
		out["id"] = vsMeta.ID
	}
	if vsMeta.URL != "" {
		out["url"] = vsMeta.URL
	}
	if vsMeta.Version != "" {
		out["version"] = vsMeta.Version
	}
	if vsMeta.Name != "" {
		out["name"] = vsMeta.Name
	}
	if vsMeta.Title != "" {
		out["title"] = vsMeta.Title
	}
	if vsMeta.Experimental != nil {
		out["experimental"] = *vsMeta.Experimental
	}
	if vsMeta.Date != "" {
		out["date"] = vsMeta.Date
	}
	if vsMeta.Publisher != "" {
		out["publisher"] = vsMeta.Publisher
	}
	if includeDef && len(vsMeta.Extensions) > 0 {
		out["extension"] = vsMeta.Extensions
	}
	if includeDef && vsMeta.Compose != nil {
		out["compose"] = vsMeta.Compose
	}
	return out
}

// buildValidationOutcome builds a Parameters OperationOutcome issue entry with tx-issue-type coding.
func makeValidationIssue(severity, code, txCode, msgID, text, expr string) map[string]any {
	issue := map[string]any{
		"severity": severity,
		"code":     code,
	}
	if msgID != "" {
		issue["extension"] = []map[string]any{
			{"url": txOperationOutcomeMessageIDExt, "valueString": msgID},
		}
	}
	details := map[string]any{"text": text}
	if txCode != "" {
		details["coding"] = []map[string]any{
			{"system": txIssueTypeSystem, "code": txCode},
		}
	}
	issue["details"] = details
	if expr != "" {
		issue["location"] = []string{expr}
		issue["expression"] = []string{expr}
	}
	return issue
}

// evaluateValidateCode performs spec-compliant ValueSet/$validate-code or CodeSystem/$validate-code.
func (s *Server) evaluateValidateCode(ctx context.Context, tenant, mode, resID, resURL string, inlineRes map[string]any, req txRequestParams) (map[string]any, *txEvalError) {
	ec := txEvalContextFrom(ctx)
	if ec == nil {
		ec = req.evalContext()
		ctx = withTxEvalContext(ctx, ec)
	}

	// Build candidate codings from codeableConcept, coding, or scalar code/system/version/display
	type candidateCoding struct {
		System   string
		Version  string
		Code     string
		Display  string
		BaseExpr string // "", "Coding", or "CodeableConcept.coding[i]"
	}
	exprFor := func(base, field string) string {
		if base == "" {
			if field == "" {
				return "code"
			}
			return field
		}
		if field == "" {
			return base
		}
		return base + "." + field
	}
	var candidates []candidateCoding
	hasCC := req.CodeableConcept != nil
	if hasCC {
		if rawCodings, ok := req.CodeableConcept["coding"].([]any); ok {
			for idx, rc := range rawCodings {
				cm, ok := rc.(map[string]any)
				if !ok {
					continue
				}
				candidates = append(candidates, candidateCoding{
					System:   strField(cm, "system"),
					Version:  strField(cm, "version"),
					Code:     strField(cm, "code"),
					Display:  strField(cm, "display"),
					BaseExpr: fmt.Sprintf("CodeableConcept.coding[%d]", idx),
				})
			}
		}
	} else if req.Coding != nil {
		candidates = append(candidates, candidateCoding{
			System:   strField(req.Coding, "system"),
			Version:  strField(req.Coding, "version"),
			Code:     strField(req.Coding, "code"),
			Display:  strField(req.Coding, "display"),
			BaseExpr: "Coding",
		})
	} else {
		code := req.Values["code"]
		sys := req.Values["system"]
		if mode == "CodeSystem" && sys == "" {
			sys = firstNonEmpty(req.Values["url"], resURL)
		}
		if code != "" {
			candidates = append(candidates, candidateCoding{
				System:   sys,
				Version:  firstNonEmpty(req.Values["systemVersion"], req.Values["version"]),
				Code:     code,
				Display:  req.Values["display"],
				BaseExpr: "",
			})
		}
	}

	if len(candidates) == 0 {
		if hasCC {
			// CodeableConcept with text only and no codings
			return map[string]any{
				"resourceType": "Parameters",
				"parameter": []map[string]any{
					{"name": "codeableConcept", "valueCodeableConcept": req.CodeableConcept},
					{"name": "issues", "resource": map[string]any{
						"resourceType": "OperationOutcome",
						"issue":        []map[string]any{makeValidationIssue("error", "code-invalid", "not-in-vs", "", "No coding provided", "CodeableConcept")},
					}},
					{"name": "message", "valueString": "No coding provided in CodeableConcept"},
					{"name": "result", "valueBoolean": false},
				},
			}, nil
		}
		return nil, &txEvalError{
			HTTPStatus:  http.StatusBadRequest,
			IssueCode:   "invalid",
			TxIssueType: "invalid-data",
			Message:     "Unable to find code to validate (looked for coding | codeableConcept | code+system | code+inferSystem in parameters",
		}
	}

	allowAbstract := !strings.EqualFold(req.Values["abstract"], "false")
	activeOnly := strings.EqualFold(req.Values["activeOnly"], "true")
	lenientDisplay := strings.EqualFold(req.Values["lenient-display-validation"], "true")
	dispLang := ec.DisplayLanguage

	// Emit status-check issues (MSG_DEPRECATED, MSG_WITHDRAWN, MSG_EXPERIMENTAL, MSG_DRAFT_SRC_STATUS) if ec recorded warnings
	appendStatusCheckIssues := func(dst []map[string]any) []map[string]any {
		if ec == nil {
			return dst
		}
		for _, u := range ec.WarningDeprecated {
			dst = append(dst, makeValidationIssue("information", "business-rule", "status-check", "MSG_DEPRECATED", fmt.Sprintf("Reference to deprecated resource %s", u), ""))
		}
		for _, u := range ec.WarningWithdrawn {
			dst = append(dst, makeValidationIssue("information", "business-rule", "status-check", "MSG_WITHDRAWN", fmt.Sprintf("Reference to withdrawn resource %s", u), ""))
		}
		for _, u := range ec.WarningExperimental {
			dst = append(dst, makeValidationIssue("information", "business-rule", "status-check", "MSG_EXPERIMENTAL", fmt.Sprintf("Reference to experimental resource %s", u), ""))
		}
		for _, u := range ec.WarningDraft {
			dst = append(dst, makeValidationIssue("information", "business-rule", "status-check", "MSG_DRAFT_SRC_STATUS", fmt.Sprintf("Reference to draft resource %s", u), ""))
		}
		return dst
	}

	// Evaluate CodeSystem/$validate-code
	if mode == "CodeSystem" {
		cand := candidates[0]
		targetURL := firstNonEmpty(resURL, req.Values["url"], cand.System)
		targetVer := firstNonEmpty(req.Values["version"], req.Values["systemVersion"], cand.Version)
		if targetVer != "" && targetURL != "" && !strings.Contains(targetURL, "|") {
			targetURL = targetURL + "|" + targetVer
		}
		if resID == "" && targetURL == "" && inlineRes == nil {
			return nil, &txEvalError{
				HTTPStatus:  http.StatusBadRequest,
				IssueCode:   "required",
				TxIssueType: "invalid-data",
				Message:     "CodeSystem/$validate-code requires 'url' (or 'system'), instance id, or inline CodeSystem",
			}
		}

		csMeta, csConcepts, csErr := s.resolveCodeSystemFull(ctx, tenant, resID, targetURL, inlineRes)
		if csErr != nil {
			// Preserve txClient federation when configured
			if s.txClient != nil && resID == "" && inlineRes == nil && len(ec.TxResources) == 0 && !s.isCompleteLocalCodeSystem(ctx, tenant, "", targetURL) {
				txParams, txErr := s.txClient.ValidateCodeSystemCode(ctx, req.Values, nil)
				if txErr == nil && txParams != nil {
					return txParams, nil
				}
			}
			// HL7 txTests expects 200 Parameters result=false + issues + x-caused-by-unknown-system when CodeSystem is unknown
			baseSys, _ := canonicalSplit(firstNonEmpty(cand.System, targetURL))
			issues := []map[string]any{makeValidationIssue("error", "not-found", "not-found", csErr.MessageID, csErr.Message, exprFor(cand.BaseExpr, "system"))}
			outP := []map[string]any{
				{"name": "code", "valueCode": cand.Code},
				{"name": "issues", "resource": map[string]any{"resourceType": "OperationOutcome", "issue": issues}},
				{"name": "message", "valueString": csErr.Message},
				{"name": "result", "valueBoolean": false},
			}
			if baseSys != "" {
				outP = append(outP, map[string]any{"name": "system", "valueUri": baseSys})
			}
			if targetVer != "" {
				outP = append(outP, map[string]any{"name": "version", "valueString": targetVer})
			}
			if baseSys != "" {
				outP = append(outP, map[string]any{"name": "x-caused-by-unknown-system", "valueCanonical": targetURL})
			}
			sortValidateParams(outP)
			return map[string]any{"resourceType": "Parameters", "parameter": outP}, nil
		}

		matched, ok := codeExistsInCS(csConcepts, cand.Code, csMeta.isCaseSensitive())
		if !ok && s.txClient != nil && resID == "" && inlineRes == nil && len(ec.TxResources) == 0 && !s.isCompleteLocalCodeSystem(ctx, tenant, "", targetURL) {
			if txParams, txErr := s.txClient.ValidateCodeSystemCode(ctx, req.Values, nil); txErr == nil && txParams != nil {
				return txParams, nil
			}
		}

		extra := appendStatusCheckIssues(nil)
		return buildSingleValidateResult(matched, ok, cand.Code, csMeta.URL, csMeta.Version, firstNonEmpty(csMeta.Language, "en"), cand.Display, "", dispLang, cand.BaseExpr, csMeta.isCaseSensitive(), allowAbstract, activeOnly, lenientDisplay, extra), nil
	}

	// Evaluate ValueSet/$validate-code
	vsMeta, vsConcepts, vsErr := s.evaluateValueSetFull(ctx, tenant, resID, resURL, inlineRes, 0, false)
	if vsErr != nil {
		// Preserve txClient federation when configured
		if s.txClient != nil && len(ec.TxResources) == 0 {
			localVSMap, needsExt := s.valueSetNeedsExternalFederation(ctx, tenant, resID, resURL, inlineRes)
			if needsExt || vsErr.HTTPStatus == http.StatusNotFound {
				if txParams, txErr := s.validateValueSetViaTxClient(ctx, req.Values, resURL, inlineRes, localVSMap); txErr == nil && txParams != nil {
					return txParams, nil
				}
			}
		}
		if vsErr.MessageID == "UNABLE_TO_HANDLE_SYSTEM_FILTER_WITH_NO_VALUE" || vsErr.MessageID == "VALUESET_CIRCULAR_REFERENCE" || vsErr.MessageID == "VALUESET_SUPPLEMENT_MISSING" || vsErr.IssueCode == "not-supported" {
			return nil, vsErr
		}
		if len(candidates) > 0 && candidates[0].System == "" && vsErr.MessageID == "UNKNOWN_CODESYSTEM" {
			return nil, &txEvalError{
				HTTPStatus:  http.StatusUnprocessableEntity,
				IssueCode:   "not-found",
				TxIssueType: "not-found",
				MessageID:   "UNABLE_TO_INFER_CODESYSTEM_UNKNOWN_SYSTEM",
				Message:     vsErr.Message,
			}
		}
	}

	// Evaluate each candidate coding
	var issues []map[string]any
	if vsErr != nil && (vsErr.MessageID == "VS_EXP_IMPORT_UNK_PINNED" || vsErr.MessageID == "VALUESET_NOT_FOUND") {
		issues = append(issues, makeValidationIssue("error", "not-found", "not-found", "Unable_to_resolve_value_Set_", vsErr.Message, ""))
		if vsErr.MessageID == "VS_EXP_IMPORT_UNK_PINNED" && len(candidates) == 1 {
			cand := candidates[0]
			outP := []map[string]any{
				{"name": "code", "valueCode": cand.Code},
				{"name": "issues", "resource": map[string]any{"resourceType": "OperationOutcome", "issue": issues}},
				{"name": "message", "valueString": vsErr.Message},
				{"name": "result", "valueBoolean": false},
			}
			if cand.System != "" {
				outP = append(outP, map[string]any{"name": "system", "valueUri": cand.System})
				if csMeta, csConcepts, cErr := s.resolveCodeSystemFull(ctx, tenant, "", cand.System, nil); cErr == nil {
					if fc, ok := codeExistsInCS(csConcepts, cand.Code, csMeta.isCaseSensitive()); ok {
						if disp := selectDisplayForLanguage(fc, dispLang); disp != "" {
							outP = append(outP, map[string]any{"name": "display", "valueString": disp})
						}
					}
					if csMeta.Version != "" {
						outP = append(outP, map[string]any{"name": "version", "valueString": csMeta.Version})
					}
				}
			}
			sortValidateParams(outP)
			return map[string]any{"resourceType": "Parameters", "parameter": outP}, nil
		}
	}
	var lastCSMeta txCodeSystemMeta
	var lastFoundCS terminologyConcept
	var lastInCS bool
	var lastCSErr *txEvalError

	for candIdx, cand := range candidates {
		// Handle missing system (inferSystem or ValueSet system inference)
		var matchedVS *terminologyConcept
		var multipleSys []string
		if cand.System == "" {
			matches := findAllConceptMatchesInSlice(vsConcepts, cand.Code, true)
			if len(matches) == 0 {
				// Retry case-insensitively across inferred systems
				matches = findAllConceptMatchesInSlice(vsConcepts, cand.Code, false)
			}
			if len(matches) > 1 {
				seenSys := make(map[string]bool)
				for _, m := range matches {
					if m.System != "" && !seenSys[m.System] {
						seenSys[m.System] = true
						multipleSys = append(multipleSys, m.System)
					}
				}
			}
			if len(multipleSys) == 1 && len(matches) > 0 {
				matchedVS = &matches[0]
			} else if len(matches) == 1 {
				matchedVS = &matches[0]
			}
		} else {
			matchedVS = findConceptMatchInSlice(vsConcepts, cand.System, cand.Code, true)
		}

		// Inspect the CodeSystem directly if known (for caseSensitive, abstract, inactive, status, designations, version)
		var csMeta txCodeSystemMeta
		var csConcepts []terminologyConcept
		var csErr *txEvalError
		sysToCheck := cand.System
		if cand.Version != "" && sysToCheck != "" && !strings.Contains(sysToCheck, "|") {
			sysToCheck = sysToCheck + "|" + cand.Version
		}
		if sysToCheck == "" && matchedVS != nil {
			sysToCheck = matchedVS.System
		}
		if sysToCheck != "" {
			csMeta, csConcepts, csErr = s.resolveCodeSystemFull(ctx, tenant, "", sysToCheck, nil)
		}

		if len(multipleSys) > 1 {
			vsRef := firstNonEmpty(vsMeta.canonical(), vsMeta.URL, resURL)
			notInVS := fmt.Sprintf("The provided code '%s' was not found in the value set '%s'", cand.Code, vsRef)
			issues = append(issues, makeValidationIssue("error", "code-invalid", "not-in-vs", "None_of_the_provided_codes_are_in_the_value_set_one", notInVS, exprFor(cand.BaseExpr, "code")))
			multiMsg := fmt.Sprintf("Unable to resolve system for code '%s' in value set '%s': multiple matches (%s)", cand.Code, vsRef, strings.Join(multipleSys, ", "))
			issues = append(issues, makeValidationIssue("error", "not-found", "cannot-infer", "Unable_to_resolve_system__value_set_has_multiple_matches", multiMsg, exprFor(cand.BaseExpr, "code")))
			continue
		}

		if csErr != nil {
			if csErr.MessageID == "VALUESET_SUPPLEMENT_MISSING" {
				return nil, csErr
			}
			lastCSErr = csErr
			causedByUnknown := true
			// Emit not-in-vs if the requested system does not match the ValueSet's own unknown system
			if vsErr == nil || !strings.Contains(vsErr.Message, firstNonEmpty(cand.System, sysToCheck)) {
				causedByUnknown = false
				notInVS := fmt.Sprintf("The provided code '%s#%s' was not found in the value set '%s'", firstNonEmpty(cand.System, sysToCheck), cand.Code, firstNonEmpty(vsMeta.canonical(), vsMeta.URL, resURL))
				issues = append(issues, makeValidationIssue("error", "code-invalid", "not-in-vs", "None_of_the_provided_codes_are_in_the_value_set_one", notInVS, exprFor(cand.BaseExpr, "code")))
			}
			issues = append(issues, makeValidationIssue("error", "not-found", "not-found", csErr.MessageID, csErr.Message, exprFor(cand.BaseExpr, "system")))
			if len(candidates) == 1 {
				var msgTexts []string
				for _, iss := range issues {
					if det, ok := iss["details"].(map[string]any); ok {
						if t := strField(det, "text"); t != "" {
							msgTexts = append(msgTexts, t)
						}
					}
				}
				outP := []map[string]any{
					{"name": "code", "valueCode": cand.Code},
					{"name": "issues", "resource": map[string]any{"resourceType": "OperationOutcome", "issue": issues}},
					{"name": "message", "valueString": strings.Join(msgTexts, "; ")},
					{"name": "result", "valueBoolean": false},
				}
				if cand.System != "" {
					outP = append(outP, map[string]any{"name": "system", "valueUri": cand.System})
				}
				if cand.Version != "" {
					outP = append(outP, map[string]any{"name": "version", "valueString": cand.Version})
				}
				if cand.System != "" {
					paramName := "x-caused-by-unknown-system"
					if !causedByUnknown {
						paramName = "x-unknown-system"
					}
					baseCandSys, _ := canonicalSplit(cand.System)
					outP = append(outP, map[string]any{"name": paramName, "valueCanonical": baseCandSys})
				}
				sortValidateParams(outP)
				return map[string]any{"resourceType": "Parameters", "parameter": outP}, nil
			}
			continue
		}

		caseSens := true
		var foundCS terminologyConcept
		inCS := false
		if csErr == nil && sysToCheck != "" {
			caseSens = csMeta.isCaseSensitive()
			foundCS, inCS = codeExistsInCS(csConcepts, cand.Code, caseSens)
		}
		lastCSMeta = csMeta
		lastFoundCS = foundCS
		lastInCS = inCS
		if matchedVS == nil && !caseSens {
			matchedVS = findConceptMatchInSlice(vsConcepts, cand.System, cand.Code, false)
		}

		if matchedVS != nil && (sysToCheck == "" || inCS || !isCompleteCSMeta(csMeta)) {
			c := *matchedVS
			var fragIssues []map[string]any
			if inCS {
				// Enrich with full CS concept metadata
				if c.Version == "" {
					c.Version = csMeta.Version
				}
				if len(foundCS.Designations) > 0 && len(c.Designations) == 0 {
					c.Designations = foundCS.Designations
				}
				c.Abstract = c.Abstract || foundCS.Abstract
				c.Inactive = c.Inactive || foundCS.Inactive
				if c.Status == "" {
					c.Status = foundCS.Status
				}
				if c.Display == "" {
					c.Display = foundCS.Display
				}
			} else if csMeta.Content == "fragment" && sysToCheck != "" {
				fragMsg := fmt.Sprintf("Unknown code '%s' in the CodeSystem '%s' (fragment)", cand.Code, firstNonEmpty(csMeta.canonical(), sysToCheck))
				fragIssues = append(fragIssues, makeValidationIssue("warning", "code-invalid", "invalid-code", "UNKNOWN_CODE_IN_FRAGMENT", fragMsg, exprFor(cand.BaseExpr, "code")))
			}
			fragIssues = appendStatusCheckIssues(fragIssues)
			if c.DeprecatedInVS {
				vsRef := firstNonEmpty(vsMeta.canonical(), vsMeta.URL, resURL)
				depMsg := fmt.Sprintf("The presence of the concept '%s' in the system '%s' in the value set %s is marked with a status of deprecated and its use should be reviewed", c.Code, firstNonEmpty(c.System, csMeta.URL, cand.System), vsRef)
				fragIssues = append(fragIssues, makeValidationIssue("warning", "business-rule", "code-comment", "CONCEPT_DEPRECATED_IN_VALUESET", depMsg, exprFor(cand.BaseExpr, "code")))
			}
			res := buildSingleValidateResult(c, true, cand.Code, firstNonEmpty(c.System, csMeta.URL, cand.System), firstNonEmpty(c.Version, csMeta.Version), firstNonEmpty(csMeta.Language, "en"), cand.Display, firstNonEmpty(vsMeta.canonical(), vsMeta.URL, resURL), dispLang, cand.BaseExpr, caseSens, allowAbstract, activeOnly, lenientDisplay, fragIssues)
			if isValidResultParams(res) {
				if hasCC {
					extraIssues := append([]map[string]any(nil), issues...)
					var extraMsgs []string
					// Evaluate remaining codings in CodeableConcept to record this-code-not-in-vs / inactive warnings
					for otherIdx := candIdx + 1; otherIdx < len(candidates); otherIdx++ {
						oc := candidates[otherIdx]
						otherVS := findConceptMatchInSlice(vsConcepts, oc.System, oc.Code, true)
						if otherVS == nil {
							msg := fmt.Sprintf("The provided code '%s#%s' was not found in the value set '%s'", firstNonEmpty(oc.System, cand.System), oc.Code, firstNonEmpty(vsMeta.canonical(), vsMeta.URL, resURL))
							extraIssues = append(extraIssues, makeValidationIssue("information", "code-invalid", "this-code-not-in-vs", "None_of_the_provided_codes_are_in_the_value_set_one", msg, exprFor(oc.BaseExpr, "code")))
						} else if otherVS.Inactive {
							inactMsg := fmt.Sprintf("The concept '%s' has a status of %s and its use should be reviewed", otherVS.Code, firstNonEmpty(otherVS.Status, "inactive"))
							extraIssues = append(extraIssues, makeValidationIssue("warning", "business-rule", "code-comment", "INACTIVE_CONCEPT_FOUND", inactMsg, oc.BaseExpr))
							extraMsgs = append(extraMsgs, inactMsg)
						}
					}
					appendIssuesToParams(res, extraIssues)
					if len(extraMsgs) > 0 {
						pSlice := res["parameter"].([]map[string]any)
						mergedMsg := strings.Join(extraMsgs, "; ")
						hasMsg := false
						for idx := range pSlice {
							if pSlice[idx]["name"] == "message" {
								if prev, ok := pSlice[idx]["valueString"].(string); ok && prev != "" {
									pSlice[idx]["valueString"] = prev + "; " + mergedMsg
								} else {
									pSlice[idx]["valueString"] = mergedMsg
								}
								hasMsg = true
								break
							}
						}
						if !hasMsg {
							pSlice = append(pSlice, map[string]any{"name": "message", "valueString": mergedMsg})
						}
						res["parameter"] = pSlice
					}
					res["parameter"] = append(res["parameter"].([]map[string]any), map[string]any{"name": "codeableConcept", "valueCodeableConcept": req.CodeableConcept})
					sortValidateParams(res["parameter"].([]map[string]any))
				}
				return res, nil
			}
			// Extract issues from this coding failure
			if hasResIssues := extractIssuesFromParams(res); len(hasResIssues) > 0 {
				issues = append(issues, hasResIssues...)
			}
			if len(candidates) == 1 {
				return res, nil
			}
			continue
		}

		// Coding is not in ValueSet (or not in CodeSystem)
		vsDispURL := firstNonEmpty(vsMeta.canonical(), vsMeta.URL, resURL)
		if !inCS && sysToCheck != "" && csErr == nil {
			if csMeta.Content == "fragment" && vsErr == nil && len(vsConcepts) > 0 {
				// Whole fragment CodeSystem included in ValueSet or non-excluded fragment check: check if ValueSet included the whole system
				fragMsg := fmt.Sprintf("Unknown code '%s' in the CodeSystem '%s' (fragment)", cand.Code, firstNonEmpty(csMeta.canonical(), sysToCheck))
				issues = append(issues, makeValidationIssue("warning", "code-invalid", "invalid-code", "UNKNOWN_CODE_IN_FRAGMENT", fragMsg, exprFor(cand.BaseExpr, "code")))
				outP := []map[string]any{
					{"name": "result", "valueBoolean": true},
					{"name": "issues", "resource": map[string]any{"resourceType": "OperationOutcome", "issue": issues}},
				}
				if hasCC {
					outP = append(outP, map[string]any{"name": "codeableConcept", "valueCodeableConcept": req.CodeableConcept})
				} else {
					outP = append(outP, map[string]any{"name": "code", "valueCode": cand.Code})
				}
				if sysToCheck != "" {
					outP = append(outP, map[string]any{"name": "system", "valueUri": firstNonEmpty(csMeta.URL, cand.System)})
				}
				if csMeta.Version != "" {
					outP = append(outP, map[string]any{"name": "version", "valueString": csMeta.Version})
				}
				sortValidateParams(outP)
				return map[string]any{"resourceType": "Parameters", "parameter": outP}, nil
			}
			notInVS := fmt.Sprintf("The provided code '%s#%s' was not found in the value set '%s'", firstNonEmpty(cand.System, sysToCheck), cand.Code, vsDispURL)
			sev := "error"
			txCode := "not-in-vs"
			if hasCC {
				sev = "information"
				txCode = "this-code-not-in-vs"
			}
			issues = append(issues, makeValidationIssue(sev, "code-invalid", txCode, "None_of_the_provided_codes_are_in_the_value_set_one", notInVS, exprFor(cand.BaseExpr, "code")))
			unkID := "Unknown_Code_in"
			if csMeta.Version != "" {
				unkID = "Unknown_Code_in_Version"
			}
			msg := fmt.Sprintf("Unknown code '%s' in the CodeSystem '%s'", cand.Code, firstNonEmpty(csMeta.canonical(), sysToCheck))
			issues = append(issues, makeValidationIssue("error", "code-invalid", "invalid-code", unkID, msg, exprFor(cand.BaseExpr, "code")))
		} else {
			if foundCS.Inactive && !hasCC && (activeOnly || vsExcludesInactive(vsMeta)) {
				statusMsg := fmt.Sprintf("Code '%s' has a status that is excluded from the value set", foundCS.Code)
				issues = append(issues, makeValidationIssue("error", "business-rule", "code-rule", "STATUS_CODE_WARNING_CODE", statusMsg, exprFor(cand.BaseExpr, "code")))
			}
			notInVS := fmt.Sprintf("The provided code '%s#%s' was not found in the value set '%s'", firstNonEmpty(cand.System, sysToCheck), cand.Code, vsDispURL)
			sev := "error"
			txCode := "not-in-vs"
			if hasCC {
				sev = "information"
				txCode = "this-code-not-in-vs"
			}
			issues = append(issues, makeValidationIssue(sev, "code-invalid", txCode, "None_of_the_provided_codes_are_in_the_value_set_one", notInVS, exprFor(cand.BaseExpr, "code")))
			if foundCS.Inactive && !hasCC {
				inactMsg := fmt.Sprintf("The concept '%s' has a status of %s and its use should be reviewed", foundCS.Code, firstNonEmpty(foundCS.Status, "inactive"))
				issues = append(issues, makeValidationIssue("warning", "business-rule", "code-comment", "INACTIVE_CONCEPT_FOUND", inactMsg, exprFor(cand.BaseExpr, "")))
			} else if !hasCC && (strings.EqualFold(foundCS.Status, "deprecated") || (foundCS.ExplicitDeprecated != nil && *foundCS.ExplicitDeprecated)) {
				deprMsg := fmt.Sprintf("The concept '%s' has a status of deprecated and its use should be reviewed", foundCS.Code)
				issues = append(issues, makeValidationIssue("warning", "business-rule", "code-comment", "DEPRECATED_CONCEPT_FOUND", deprMsg, ""))
			}
			if !hasCC && cand.Display != "" && !displayMatchesConcept(foundCS, cand.Display, dispLang, lenientDisplay) {
				dispSev := "error"
				if lenientDisplay {
					dispSev = "warning"
				}
				csLang := firstNonEmpty(csMeta.Language, "en")
				lang := firstNonEmpty(dispLang, csLang, "en")
				var validChoices []string
				if foundCS.Display != "" {
					validChoices = append(validChoices, fmt.Sprintf("'%s' (%s)", foundCS.Display, firstNonEmpty(foundCS.Language, csLang, "en")))
				}
				for _, d := range foundCS.Designations {
					if d.Value != "" {
						validChoices = appendUniqueString(validChoices, fmt.Sprintf("'%s' (%s)", d.Value, firstNonEmpty(d.Language, foundCS.Language, csLang, "en")))
					}
				}
				validList := fmt.Sprintf("'%s' (%s)", selectDisplayForLanguage(foundCS, dispLang), lang)
				if len(validChoices) > 0 {
					validList = strings.Join(validChoices, " or ")
				}
				dispMsg := fmt.Sprintf("Wrong Display Name '%s' for %s#%s. Valid display is %s", cand.Display, firstNonEmpty(csMeta.URL, cand.System, sysToCheck), foundCS.Code, validList)
				issues = append(issues, makeValidationIssue(dispSev, "invalid", "invalid-display", "Display_Name_for__should_be_one_of__instead_of", dispMsg, exprFor(cand.BaseExpr, "display")))
			}
		}
	}

	if vsErr != nil && (vsErr.MessageID == "VALUESET_EXPANSION_INCLUDE_UNKNOWN_CODE_ERROR" || vsErr.MessageID == "VALUESET_EXPANSION_FILTER_UNKNOWN_CODE_ERROR" || vsErr.HTTPStatus == http.StatusUnprocessableEntity) {
		issues = append(issues, makeValidationIssue("error", "invalid", "vs-invalid", "VALUESET_INVALID_FOR_VALIDATION", fmt.Sprintf("ValueSet '%s' is invalid for validation: %s", firstNonEmpty(vsMeta.URL, resURL), vsErr.Message), ""))
	}

	if vsErr == nil && s.txClient != nil && len(ec.TxResources) == 0 {
		localVSMap, needsExt := s.valueSetNeedsExternalFederation(ctx, tenant, resID, resURL, inlineRes)
		if needsExt {
			if txParams, txErr := s.validateValueSetViaTxClient(ctx, req.Values, resURL, inlineRes, localVSMap); txErr == nil && txParams != nil {
				return txParams, nil
			}
		}
	}

	// Build failing response for single/multi-coding
	if hasCC {
		vsDispURL := firstNonEmpty(vsMeta.canonical(), vsMeta.URL, resURL)
		ccErrMsg := fmt.Sprintf("None of the codings provided are in the value set '%s'", vsDispURL)
		ccErrIssue := makeValidationIssue("error", "code-invalid", "not-in-vs", "TX_GENERAL_CC_ERROR_MESSAGE", ccErrMsg, "")
		issues = append([]map[string]any{ccErrIssue}, issues...)
	}
	var msgs []string
	for _, iss := range issues {
		sev := strField(iss, "severity")
		if sev == "information" {
			continue
		}
		if det, ok := iss["details"].(map[string]any); ok {
			if t := strField(det, "text"); t != "" {
				msgs = append(msgs, t)
			}
		}
	}
	outP := []map[string]any{
		{"name": "result", "valueBoolean": false},
	}
	if len(candidates) == 1 && !hasCC {
		outP = append(outP, map[string]any{"name": "code", "valueCode": candidates[0].Code})
		if candidates[0].System != "" {
			outP = append(outP, map[string]any{"name": "system", "valueUri": candidates[0].System})
		}
		if lastInCS {
			if disp := selectDisplayForLanguage(lastFoundCS, dispLang); disp != "" {
				outP = append(outP, map[string]any{"name": "display", "valueString": disp})
			}
			if lastFoundCS.Inactive {
				outP = append(outP, map[string]any{"name": "inactive", "valueBoolean": true})
			}
			if !lastFoundCS.Inactive && (strings.EqualFold(lastFoundCS.Status, "deprecated") || (lastFoundCS.ExplicitDeprecated != nil && *lastFoundCS.ExplicitDeprecated)) {
				outP = append(outP, map[string]any{"name": "status", "valueCode": "deprecated"})
			}
		}
		// A code that the code system does not define has no version to report.
		if lastCSErr == nil && lastInCS && lastCSMeta.Version != "" {
			outP = append(outP, map[string]any{"name": "version", "valueString": lastCSMeta.Version})
		} else if candidates[0].Version != "" {
			outP = append(outP, map[string]any{"name": "version", "valueString": candidates[0].Version})
		}
	}
	if hasCC {
		outP = append(outP, map[string]any{"name": "codeableConcept", "valueCodeableConcept": req.CodeableConcept})
		if len(candidates) == 1 && lastInCS {
			if disp := selectDisplayForLanguage(lastFoundCS, dispLang); disp != "" {
				outP = append(outP, map[string]any{"name": "display", "valueString": disp})
			}
		}
	}
	if len(issues) > 0 {
		outP = append(outP, map[string]any{
			"name": "issues",
			"resource": map[string]any{
				"resourceType": "OperationOutcome",
				"issue":        issues,
			},
		})
	}
	if len(msgs) > 0 {
		outP = append(outP, map[string]any{"name": "message", "valueString": strings.Join(msgs, "; ")})
	}
	sortValidateParams(outP)
	return map[string]any{"resourceType": "Parameters", "parameter": outP}, nil
}

func sortValidateParams(params []map[string]any) {
	sort.SliceStable(params, func(i, j int) bool {
		ni, _ := params[i]["name"].(string)
		nj, _ := params[j]["name"].(string)
		return ni < nj
	})
}

func appendIssuesToParams(res map[string]any, extra []map[string]any) {
	if len(extra) == 0 || res == nil {
		return
	}
	params, _ := res["parameter"].([]map[string]any)
	for _, p := range params {
		if p["name"] == "issues" {
			if oo, ok := p["resource"].(map[string]any); ok {
				existing, _ := oo["issue"].([]map[string]any)
				oo["issue"] = append(existing, extra...)
				return
			}
		}
	}
	params = append(params, map[string]any{
		"name": "issues",
		"resource": map[string]any{
			"resourceType": "OperationOutcome",
			"issue":        extra,
		},
	})
	res["parameter"] = params
}

func findAllConceptMatchesInSlice(concepts []terminologyConcept, code string, caseSensitive bool) []terminologyConcept {
	var out []terminologyConcept
	for _, c := range concepts {
		if caseSensitive {
			if c.Code == code {
				out = append(out, c)
			}
		} else if strings.EqualFold(c.Code, code) {
			out = append(out, c)
		}
	}
	return out
}

func isCompleteCSMeta(meta txCodeSystemMeta) bool {
	return meta.Content == "" || meta.Content == "complete"
}

func findConceptMatchInSlice(concepts []terminologyConcept, system, code string, caseSensitive bool) *terminologyConcept {
	for i := range concepts {
		c := &concepts[i]
		if system != "" && c.System != "" && !strings.EqualFold(c.System, system) {
			continue
		}
		if caseSensitive {
			if c.Code == code {
				return c
			}
		} else if strings.EqualFold(c.Code, code) {
			return c
		}
	}
	return nil
}

func isValidResultParams(p map[string]any) bool {
	params, _ := p["parameter"].([]map[string]any)
	for _, item := range params {
		if item["name"] == "result" {
			b, _ := item["valueBoolean"].(bool)
			return b
		}
	}
	return false
}

func extractIssuesFromParams(p map[string]any) []map[string]any {
	params, _ := p["parameter"].([]map[string]any)
	for _, item := range params {
		if item["name"] == "issues" {
			if res, ok := item["resource"].(map[string]any); ok {
				if is, ok := res["issue"].([]map[string]any); ok {
					return is
				}
			}
		}
	}
	return nil
}

func displayMatchesConcept(c terminologyConcept, reqDisplay, dispLang string, lenient bool) bool {
	if reqDisplay == "" {
		return true
	}
	cmp := func(a, b string) bool {
		if lenient {
			return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
		}
		return strings.EqualFold(a, b)
	}
	if dispLang == "" && c.Display != "" && cmp(reqDisplay, c.Display) {
		return true
	}
	langDisp := selectDisplayForLanguage(c, dispLang)
	if langDisp != "" && cmp(reqDisplay, langDisp) {
		return true
	}
	if c.Display != "" && dispLang == "" && cmp(reqDisplay, c.Display) {
		return true
	}
	for _, d := range c.Designations {
		if dispLang == "" || strings.EqualFold(d.Language, dispLang) || strings.HasPrefix(strings.ToLower(d.Language), strings.ToLower(dispLang)+"-") {
			if cmp(reqDisplay, d.Value) {
				return true
			}
		}
	}
	return false
}

func buildSingleValidateResult(c terminologyConcept, found bool, reqCode, sys, ver, csLang, reqDisplay, vsURL, dispLang, baseExpr string, caseSensitive, allowAbstract, activeOnly, lenientDisplay bool, extraIssues []map[string]any) map[string]any {
	issues := append([]map[string]any(nil), extraIssues...)
	var msgs []string
	result := found

	fieldExpr := func(field string) string {
		if baseExpr == "" {
			if field == "" {
				return "code"
			}
			return field
		}
		if field == "" {
			return baseExpr
		}
		return baseExpr + "." + field
	}

	outCode := reqCode
	normalizedCode := ""
	canonicalDisplay := ""
	if found {
		canonicalCode := c.Code
		if !caseSensitive && reqCode != "" && reqCode != canonicalCode {
			outCode = reqCode
			normalizedCode = canonicalCode
			m := fmt.Sprintf("Code '%s' differs in case from canonical code '%s' in %s|%s (insensitive)", reqCode, canonicalCode, sys, ver)
			issues = append(issues, makeValidationIssue("information", "business-rule", "code-rule", "CODE_CASE_DIFFERENCE", m, fieldExpr("code")))
		} else {
			outCode = canonicalCode
		}
		canonicalDisplay = selectDisplayForLanguage(c, dispLang)

		if !allowAbstract && c.Abstract {
			result = false
			m := fmt.Sprintf("The code '%s#%s' is abstract and cannot be used here", sys, c.Code)
			msgs = append(msgs, m)
			issues = append(issues, makeValidationIssue("error", "business-rule", "code-rule", "ABSTRACT_CODE_NOT_ALLOWED", m, fieldExpr("code")))
			if vsURL != "" {
				m2 := fmt.Sprintf("The provided code '%s#%s' was not found in the value set '%s'", sys, c.Code, vsURL)
				msgs = append(msgs, m2)
				issues = append(issues, makeValidationIssue("error", "code-invalid", "not-in-vs", "None_of_the_provided_codes_are_in_the_value_set_one", m2, fieldExpr("code")))
			}
		}
		if c.Inactive {
			if activeOnly {
				result = false
				statusMsg := fmt.Sprintf("Code '%s' has a status that is excluded from the value set", c.Code)
				msgs = append(msgs, statusMsg)
				issues = append(issues, makeValidationIssue("error", "business-rule", "code-rule", "STATUS_CODE_WARNING_CODE", statusMsg, fieldExpr("code")))
				if vsURL != "" {
					notInMsg := fmt.Sprintf("The provided code '%s#%s' was not found in the value set '%s'", sys, c.Code, vsURL)
					msgs = append(msgs, notInMsg)
					issues = append(issues, makeValidationIssue("error", "code-invalid", "not-in-vs", "None_of_the_provided_codes_are_in_the_value_set_one", notInMsg, fieldExpr("code")))
				}
				inactMsg := fmt.Sprintf("The concept '%s' has a status of %s and its use should be reviewed", c.Code, firstNonEmpty(c.Status, "inactive"))
				msgs = append(msgs, inactMsg)
				issues = append(issues, makeValidationIssue("warning", "business-rule", "code-comment", "INACTIVE_CONCEPT_FOUND", inactMsg, fieldExpr("")))
			} else {
				m := fmt.Sprintf("The concept '%s' has a status of %s and its use should be reviewed", c.Code, firstNonEmpty(c.Status, "inactive"))
				msgs = append(msgs, m)
				issues = append(issues, makeValidationIssue("warning", "business-rule", "code-comment", "INACTIVE_CONCEPT_FOUND", m, fieldExpr("")))
			}
		} else if strings.EqualFold(c.Status, "deprecated") {
			m := fmt.Sprintf("The concept '%s' is deprecated", c.Code)
			msgs = append(msgs, m)
			issues = append(issues, makeValidationIssue("warning", "business-rule", "code-comment", "DEPRECATED_CONCEPT_FOUND", m, ""))
		}
		if reqDisplay != "" && canonicalDisplay != "" && !displayMatchesConcept(c, reqDisplay, dispLang, lenientDisplay) {
			sev := "error"
			if lenientDisplay {
				sev = "warning"
			} else {
				result = false
			}
			lang := firstNonEmpty(dispLang, csLang, "en")
			var validChoices []string
			if c.Display != "" {
				validChoices = append(validChoices, fmt.Sprintf("'%s' (%s)", c.Display, firstNonEmpty(c.Language, csLang, "en")))
			}
			for _, d := range c.Designations {
				if d.Value != "" {
					validChoices = appendUniqueString(validChoices, fmt.Sprintf("'%s' (%s)", d.Value, firstNonEmpty(d.Language, c.Language, csLang, "en")))
				}
			}
			validList := fmt.Sprintf("'%s' (%s)", canonicalDisplay, lang)
			if len(validChoices) > 0 {
				validList = strings.Join(validChoices, " or ")
			}
			m := fmt.Sprintf("Wrong Display Name '%s' for %s#%s. Valid display is %s", reqDisplay, sys, canonicalCode, validList)
			msgs = append(msgs, m)
			issues = append(issues, makeValidationIssue(sev, "invalid", "invalid-display", "Display_Name_for__should_be_one_of__instead_of", m, fieldExpr("display")))
		}
	} else {
		unkID := "Unknown_Code_in"
		csRef := firstNonEmpty(sys, vsURL)
		if ver != "" {
			unkID = "Unknown_Code_in_Version"
			if sys != "" && !strings.Contains(sys, "|") {
				csRef = sys + "|" + ver
			}
		}
		msg := fmt.Sprintf("Unknown code '%s' in the CodeSystem '%s'", reqCode, csRef)
		msgs = append(msgs, msg)
		issues = append(issues, makeValidationIssue("error", "code-invalid", "invalid-code", unkID, msg, fieldExpr("code")))
	}

	outP := []map[string]any{
		{"name": "code", "valueCode": outCode},
	}
	if canonicalDisplay != "" {
		outP = append(outP, map[string]any{"name": "display", "valueString": canonicalDisplay})
	}
	if found && c.Inactive {
		outP = append(outP, map[string]any{"name": "inactive", "valueBoolean": true})
	}
	if len(issues) > 0 {
		outP = append(outP, map[string]any{
			"name": "issues",
			"resource": map[string]any{
				"resourceType": "OperationOutcome",
				"issue":        issues,
			},
		})
	}
	if len(msgs) > 0 {
		outP = append(outP, map[string]any{"name": "message", "valueString": strings.Join(msgs, "; ")})
	}
	if normalizedCode != "" {
		outP = append(outP, map[string]any{"name": "normalized-code", "valueCode": normalizedCode})
	}
	outP = append(outP, map[string]any{"name": "result", "valueBoolean": result})
	if found && c.Status != "" && !strings.EqualFold(c.Status, "inactive") && (c.Inactive || strings.EqualFold(c.Status, "deprecated")) {
		outP = append(outP, map[string]any{"name": "status", "valueCode": c.Status})
	}
	if sys != "" {
		outP = append(outP, map[string]any{"name": "system", "valueUri": sys})
	}
	if ver != "" {
		outP = append(outP, map[string]any{"name": "version", "valueString": ver})
	}
	sortValidateParams(outP)
	return map[string]any{
		"resourceType": "Parameters",
		"parameter":    outP,
	}
}

func (s *Server) handleBatchValidateCodeImpl(w http.ResponseWriter, r *http.Request, defaultResType string) {
	tenant := r.PathValue("tenant")
	resID := r.PathValue("id")
	topReq := s.extractTerminologyRequest(r, defaultResType)
	if len(topReq.Validations) == 0 {
		writeTxEvalError(w, r, &txEvalError{
			HTTPStatus:  http.StatusBadRequest,
			IssueCode:   "required",
			TxIssueType: "invalid-data",
			Message:     "$batch-validate-code requires one or more 'validation' Parameters",
		})
		return
	}

	topCtx := withTxEvalContext(r.Context(), topReq.evalContext())
	outParams := make([]map[string]any, 0, len(topReq.Validations))
	for _, valRes := range topReq.Validations {
		subReq := newTxRequestParams()
		mergeRootIntoTxRequest(&subReq, valRes)
		// Inherit top-level url / system / tx-resource / flags if omitted in item
		for k, v := range topReq.Values {
			if subReq.Values[k] == "" {
				subReq.Values[k] = v
			}
		}
		subReq.TxResources = append(append([]map[string]any(nil), subReq.TxResources...), topReq.TxResources...)
		if subReq.InlineResource == nil {
			subReq.InlineResource = topReq.InlineResource
		}
		targetURL := subReq.Values["url"]
		if defaultResType == "CodeSystem" && targetURL == "" {
			targetURL = subReq.Values["system"]
		}
		subCtx := withTxEvalContext(topCtx, subReq.evalContext())
		resParams, evalErr := s.evaluateValidateCode(subCtx, tenant, defaultResType, resID, targetURL, subReq.InlineResource, subReq)
		if evalErr != nil {
			resParams = evalErr.toOperationOutcome()
		}
		outParams = append(outParams, map[string]any{
			"name":     "validation",
			"resource": resParams,
		})
	}

	s.writeTerminologyResourceResponse(w, r, "Parameters", map[string]any{
		"resourceType": "Parameters",
		"parameter":    outParams,
	})
}

func upsertConceptProp(props []txPropertyValue, np txPropertyValue) []txPropertyValue {
	for i := range props {
		if strings.EqualFold(props[i].Code, np.Code) {
			props[i] = np
			return props
		}
	}
	return append(props, np)
}

func formatLookupOutput(csMeta txCodeSystemMeta, c terminologyConcept, requestedProps []string, dispLang string, concepts []terminologyConcept, usedSupplements []string) map[string]any {
	byCode := make(map[string]terminologyConcept, len(concepts))
	for _, item := range concepts {
		byCode[item.Code] = item
	}

	hasExplicitProp := func(code string) bool {
		for _, rp := range requestedProps {
			if strings.EqualFold(rp, code) {
				return true
			}
		}
		return false
	}
	hasDeclaredPropCS := func(code string) bool {
		for _, dp := range csMeta.DeclaredProps {
			if strings.EqualFold(dp.Code, code) {
				return true
			}
		}
		return false
	}
	wantProp := func(code string) bool {
		if len(requestedProps) == 0 {
			return true
		}
		for _, rp := range requestedProps {
			if rp == "*" || strings.EqualFold(rp, code) {
				return true
			}
		}
		return false
	}

	out := []map[string]any{
		{"name": "name", "valueString": firstNonEmpty(csMeta.Title, csMeta.Name, csMeta.URL)},
	}
	if csMeta.Version != "" {
		out = append(out, map[string]any{"name": "version", "valueString": csMeta.Version})
	}
	if disp := selectDisplayForLanguage(c, dispLang); disp != "" {
		out = append(out, map[string]any{"name": "display", "valueString": disp})
	}
	if c.Definition != "" && wantProp("definition") {
		out = append(out, map[string]any{"name": "definition", "valueString": c.Definition})
	}
	if c.Abstract || hasExplicitProp("abstract") || (hasExplicitProp("*") && hasDeclaredPropCS("notSelectable")) {
		out = append(out, map[string]any{"name": "abstract", "valueBoolean": c.Abstract})
	}
	if c.System != "" {
		out = append(out, map[string]any{"name": "system", "valueUri": c.System})
	}
	out = append(out, map[string]any{"name": "code", "valueCode": c.Code})
	for _, us := range usedSupplements {
		out = append(out, map[string]any{"name": "used-supplement", "valueCanonical": us})
	}

	if dispLang != "" {
		langLow := strings.ToLower(strings.TrimSpace(dispLang))
		baseLang, _, _ := strings.Cut(langLow, "-")
		matchedLang := csMeta.Language != "" && (strings.EqualFold(csMeta.Language, langLow) || strings.EqualFold(csMeta.Language, baseLang))
		if !matchedLang {
			for _, d := range c.Designations {
				dl := strings.ToLower(strings.TrimSpace(d.Language))
				if dl != "" && (dl == langLow || dl == baseLang || strings.HasPrefix(dl, langLow+"-")) {
					matchedLang = true
					break
				}
			}
		}
		if !matchedLang {
			out = append(out, map[string]any{"name": "warning", "valueString": fmt.Sprintf("Unable to find display for language '%s'", dispLang)})
		}
	}

	// Designations (unless property filter explicitly excludes designation)
	if len(requestedProps) == 0 || wantProp("designation") {
		desigs := append([]txDesignation(nil), c.Designations...)
		if csMeta.Language != "" && c.Display != "" {
			hasPrimary := false
			for _, d := range desigs {
				if strings.EqualFold(firstNonEmpty(d.Language, csMeta.Language), csMeta.Language) && d.Value == c.Display {
					hasPrimary = true
					break
				}
			}
			if !hasPrimary {
				desigs = append(desigs, txDesignation{
					Language: csMeta.Language,
					Value:    c.Display,
				})
			}
		}
		for _, d := range desigs {
			parts := []map[string]any{}
			if d.Language != "" {
				parts = append(parts, map[string]any{"name": "language", "valueCode": d.Language})
			} else if csMeta.Language != "" {
				parts = append(parts, map[string]any{"name": "language", "valueCode": csMeta.Language})
			}
			if len(d.Use) > 0 {
				parts = append(parts, map[string]any{"name": "use", "valueCoding": d.Use})
			}
			if d.Source != "" {
				parts = append(parts, map[string]any{"name": "source", "valueCanonical": d.Source})
			}
			parts = append(parts, map[string]any{"name": "value", "valueString": d.Value})
			out = append(out, map[string]any{"name": "designation", "part": parts})
		}
	}

	// Standard inactive & notSelectable properties (if not overridden by TypedProps)
	emittedInactive := false
	emittedNotSelectable := false
	emittedParent := make(map[string]bool)
	emittedChild := make(map[string]bool)

	for _, tp := range c.TypedProps {
		if tp.ExpandOnly && !hasExplicitProp(tp.Code) {
			continue
		}
		if strings.EqualFold(tp.Code, "inactive") {
			emittedInactive = true
		}
		if strings.EqualFold(tp.Code, "notSelectable") {
			emittedNotSelectable = true
		}
		if strings.EqualFold(tp.Code, "parent") {
			emittedParent[tp.StrValue] = true
		}
		if strings.EqualFold(tp.Code, "child") {
			emittedChild[tp.StrValue] = true
		}
		wantThis := wantProp(tp.Code)
		if !wantThis && (strings.EqualFold(tp.Code, "inactive") || strings.EqualFold(tp.Code, "notSelectable")) {
			if b, ok := tp.RawValue.(bool); ok && b {
				wantThis = true
			}
		}
		if !wantThis {
			continue
		}
		part := []map[string]any{
			{"name": "code", "valueCode": tp.Code},
			{"name": "value", tp.ValueType: tp.RawValue},
		}
		if target, ok := byCode[tp.StrValue]; ok && target.Display != "" && (strings.EqualFold(tp.Code, "parent") || strings.EqualFold(tp.Code, "child")) {
			part = append(part, map[string]any{"name": "description", "valueString": target.Display})
		}
		out = append(out, map[string]any{"name": "property", "part": part})
	}
	for _, ch := range c.ChildCodes {
		if !emittedChild[ch] && wantProp("child") {
			part := []map[string]any{
				{"name": "code", "valueCode": "child"},
				{"name": "value", "valueCode": ch},
			}
			if tc, ok := byCode[ch]; ok && tc.Display != "" {
				part = append(part, map[string]any{"name": "description", "valueString": tc.Display})
			}
			out = append(out, map[string]any{"name": "property", "part": part})
		}
	}
	for _, pa := range c.Parents {
		if !emittedParent[pa] && wantProp("parent") {
			part := []map[string]any{
				{"name": "code", "valueCode": "parent"},
				{"name": "value", "valueCode": pa},
			}
			if tc, ok := byCode[pa]; ok && tc.Display != "" {
				part = append(part, map[string]any{"name": "description", "valueString": tc.Display})
			}
			out = append(out, map[string]any{"name": "property", "part": part})
		}
	}
	if !emittedInactive && wantProp("inactive") {
		out = append(out, map[string]any{
			"name": "property",
			"part": []map[string]any{
				{"name": "code", "valueCode": "inactive"},
				{"name": "value", "valueBoolean": c.Inactive},
			},
		})
	}
	if !emittedNotSelectable && (c.Abstract || hasExplicitProp("notSelectable") || (hasExplicitProp("*") && hasDeclaredPropCS("notSelectable"))) {
		out = append(out, map[string]any{
			"name": "property",
			"part": []map[string]any{
				{"name": "code", "valueCode": "notSelectable"},
				{"name": "value", "valueBoolean": c.Abstract},
			},
		})
	}

	sortValidateParams(out)
	return map[string]any{
		"resourceType": "Parameters",
		"parameter":    out,
	}
}

func r5ToR4Equivalence(eq string) string {
	switch strings.ToLower(strings.TrimSpace(eq)) {
	case "", "related-to":
		return "relatedto"
	case "source-is-narrower-than-target":
		return "wider"
	case "source-is-broader-than-target":
		return "narrower"
	case "not-related-to":
		return "disjoint"
	default:
		return strings.ToLower(strings.TrimSpace(eq))
	}
}

func invertEquivalence(eq string) string {
	switch strings.ToLower(strings.TrimSpace(eq)) {
	case "wider":
		return "narrower"
	case "narrower":
		return "wider"
	case "subsumes":
		return "specializes"
	case "specializes":
		return "subsumes"
	default:
		return strings.ToLower(strings.TrimSpace(eq))
	}
}

func cmCanonical(cmMap map[string]any) string {
	u := strField(cmMap, "url")
	v := strField(cmMap, "version")
	if u != "" && v != "" {
		return u + "|" + v
	}
	return u
}

func conceptMapMatchesURLVer(cmMap map[string]any, baseURL, reqVer string) bool {
	if baseURL == "" {
		return true
	}
	u := strField(cmMap, "url")
	v := strField(cmMap, "version")
	if !strings.EqualFold(u, baseURL) {
		return false
	}
	if reqVer != "" && v != "" && v != reqVer {
		return false
	}
	return true
}

// handleConceptMapTranslateFull handles HL7 R4/R5-parameter ConceptMap/$translate with
// tx-resource overlays, source/target comments, noMap, unmapped fixed/other-map chaining,
// sourceScope membership checks, targetcode lookup, and reverse translation.
func (s *Server) handleConceptMapTranslateFull(w http.ResponseWriter, r *http.Request, tenant, cmID string, req txRequestParams) {
	ctx := withTxEvalContext(r.Context(), req.evalContext())
	params := req.Values
	cmURL := firstNonEmpty(params["url"])
	baseCMURL, reqCMVer := canonicalSplit(cmURL)
	if reqCMVer == "" {
		reqCMVer = params["conceptMapVersion"]
	}

	reverse := strings.EqualFold(params["reverse"], "true")
	targetCode := firstNonEmpty(params["targetcode"], params["targetCode"])
	targetSystem := firstNonEmpty(params["targetsystem"], params["targetSystem"])

	type translateCoding struct {
		System  string
		Version string
		Code    string
		Display string
	}
	var srcCodings []translateCoding
	if req.CodeableConcept != nil {
		if rawCodings, ok := req.CodeableConcept["coding"].([]any); ok {
			for _, rc := range rawCodings {
				if cm, ok := rc.(map[string]any); ok {
					c := strField(cm, "code")
					if c != "" {
						srcCodings = append(srcCodings, translateCoding{
							System:  strField(cm, "system"),
							Version: strField(cm, "version"),
							Code:    c,
							Display: strField(cm, "display"),
						})
					}
				}
			}
		}
	} else if req.Coding != nil {
		c := strField(req.Coding, "code")
		if c != "" {
			srcCodings = append(srcCodings, translateCoding{
				System:  strField(req.Coding, "system"),
				Version: strField(req.Coding, "version"),
				Code:    c,
				Display: strField(req.Coding, "display"),
			})
		}
	} else if params["code"] != "" {
		srcCodings = append(srcCodings, translateCoding{
			System:  params["system"],
			Version: params["version"],
			Code:    params["code"],
			Display: params["display"],
		})
	}

	if len(srcCodings) == 0 && targetCode == "" {
		writeOperationOutcome(w, http.StatusBadRequest, "required", "ConceptMap/$translate requires 'code' (or 'coding') parameter")
		return
	}

	// Collect candidate ConceptMap maps
	var cmMaps []map[string]any
	explicitSource := false
	if req.InlineResource != nil && req.InlineResource["resourceType"] == "ConceptMap" {
		cmMaps = append(cmMaps, req.InlineResource)
		explicitSource = true
	} else if len(req.TxResources) > 0 {
		for _, txRes := range req.TxResources {
			if txRes != nil && txRes["resourceType"] == "ConceptMap" {
				if cmURL == "" || conceptMapMatchesURLVer(txRes, baseCMURL, reqCMVer) {
					cmMaps = append(cmMaps, txRes)
					explicitSource = true
				}
			}
		}
	}

	if !explicitSource && cmID != "" {
		if s.store != nil {
			if rec, err := s.store.ReadResourceWithMeta(ctx, tenant, "ConceptMap", cmID); err == nil {
				if cmMap, mErr := s.protoToFHIRMapWithMeta("ConceptMap", rec.ResourceProto, rec.ResVersion, rec.LastUpdated); mErr == nil {
					cmMaps = append(cmMaps, cmMap)
					explicitSource = true
				}
			}
		}
		if !explicitSource {
			if igMaps, explicit := s.lookupIGConceptMaps(cmID, ""); explicit && len(igMaps) > 0 {
				cmMaps = append(cmMaps, igMaps...)
				explicitSource = true
			}
		}
		if !explicitSource {
			builtInCMByID := map[string]string{
				"loinc-to-snomed":    "http://hl7.org/fhir/ConceptMap/cm-loinc-to-snomed",
				"cm-loinc-to-snomed": "http://hl7.org/fhir/ConceptMap/cm-loinc-to-snomed",
				"snomed-to-icd10":    "http://hl7.org/fhir/ConceptMap/cm-snomed-to-icd10",
				"cm-snomed-to-icd10": "http://hl7.org/fhir/ConceptMap/cm-snomed-to-icd10",
			}
			if bURL, ok := builtInCMByID[strings.ToLower(strings.TrimSpace(cmID))]; ok {
				cmURL = bURL
				baseCMURL = bURL
			} else {
				writeOperationOutcome(w, http.StatusNotFound, "not-found", fmt.Sprintf("ConceptMap/%s not found", cmID))
				return
			}
		}
	}

	if !explicitSource && cmURL != "" {
		if s.store != nil {
			sr, err := s.store.Search(ctx, store.SearchParams{
				TenantID: tenant,
				ResType:  "ConceptMap",
				URIs:     map[string]string{"url": baseCMURL},
				Count:    10,
			})
			if err != nil || len(sr.Matches) == 0 {
				sr, err = s.store.Search(ctx, store.SearchParams{
					TenantID: tenant,
					ResType:  "ConceptMap",
					Tokens:   map[string]string{"url": baseCMURL},
					Count:    10,
				})
			}
			if err == nil && len(sr.Matches) > 0 {
				for _, m := range sr.Matches {
					if cmMap, mErr := s.protoToFHIRMapWithMeta("ConceptMap", m.ResourceProto, m.ResVersion, m.LastUpdated); mErr == nil {
						if conceptMapMatchesURLVer(cmMap, baseCMURL, reqCMVer) {
							cmMaps = append(cmMaps, cmMap)
							explicitSource = true
						}
					}
				}
			}
		}
		if !explicitSource {
			if igMaps, explicit := s.lookupIGConceptMaps("", cmURL); explicit && len(igMaps) > 0 {
				cmMaps = append(cmMaps, igMaps...)
				explicitSource = true
			}
		}
	}

	if !explicitSource && cmURL == "" && cmID == "" {
		if igMaps, _ := s.lookupIGConceptMaps("", ""); len(igMaps) > 0 {
			cmMaps = append(cmMaps, igMaps...)
		}
		if s.store != nil {
			if sr, err := s.store.Search(ctx, store.SearchParams{
				TenantID: tenant,
				ResType:  "ConceptMap",
				Count:    100,
			}); err == nil && sr != nil {
				for _, m := range sr.Matches {
					if cmMap, mErr := s.protoToFHIRMapWithMeta("ConceptMap", m.ResourceProto, m.ResVersion, m.LastUpdated); mErr == nil {
						cmMaps = append(cmMaps, cmMap)
					}
				}
			}
		}
	}

	// Build full pool of all available ConceptMaps (needed for unmapped other-map resolution)
	allMapsByURL := make(map[string]map[string]any)
	registerPoolMap := func(m map[string]any) {
		if m == nil {
			return
		}
		if u := strField(m, "url"); u != "" {
			allMapsByURL[u] = m
			if c := cmCanonical(m); c != "" {
				allMapsByURL[c] = m
			}
		}
	}
	for _, txRes := range req.TxResources {
		if txRes != nil && txRes["resourceType"] == "ConceptMap" {
			registerPoolMap(txRes)
		}
	}
	for _, m := range cmMaps {
		registerPoolMap(m)
	}

	// Identify ConceptMaps referenced as secondary other-map targets when url is omitted
	secondaryURLs := make(map[string]bool)
	if cmURL == "" && cmID == "" && len(cmMaps) > 1 {
		for _, m := range cmMaps {
			groups, _ := m["group"].([]any)
			for _, rawG := range groups {
				if gm, ok := rawG.(map[string]any); ok {
					if unm, ok := gm["unmapped"].(map[string]any); ok && strings.EqualFold(strField(unm, "mode"), "other-map") {
						otherRef := firstNonEmpty(strField(unm, "url"), strField(unm, "otherMap"))
						otherBase, _ := canonicalSplit(otherRef)
						if otherBase != "" {
							secondaryURLs[otherBase] = true
						}
					}
				}
			}
		}
	}

	var errorMsgs []string
	errorSeen := make(map[string]bool)
	addErrorMsg := func(msg string) {
		if msg != "" && !errorSeen[msg] {
			errorSeen[msg] = true
			errorMsgs = append(errorMsgs, msg)
		}
	}
	var usedConceptMaps []string
	addUsedCM := func(c string) {
		if c != "" {
			usedConceptMaps = appendUniqueString(usedConceptMaps, c)
		}
	}

	validateTargetInCS := func(tgtSys, tgtCode string, currentDisp string) string {
		if tgtSys == "" || tgtCode == "" {
			return currentDisp
		}
		csMeta, csConcepts, csErr := s.resolveCodeSystemFull(ctx, tenant, "", tgtSys, nil)
		if csErr != nil {
			return currentDisp
		}
		foundCS, ok := codeExistsInCS(csConcepts, tgtCode, csMeta.isCaseSensitive())
		if !ok {
			addErrorMsg(fmt.Sprintf("Target code '%s' is not in CodeSystem '%s'", tgtCode, tgtSys))
			return currentDisp
		}
		if currentDisp == "" && foundCS.Display != "" {
			return foundCS.Display
		}
		return currentDisp
	}

	var matchParts []map[string]any
	hasPositiveMatch := false

	appendMatch := func(originCanon, grpSrc, srcCode, srcDisp, srcComment, grpTgt, tgtCode, tgtDisp, tgtComment, eqR4 string, isNoMap, isReverse bool) {
		if isNoMap || eqR4 == "unmatched" {
			parts := []map[string]any{
				{"name": "noMap", "valueBoolean": true},
			}
			if originCanon != "" {
				parts = append(parts,
					map[string]any{"name": "originMap", "valueCanonical": originCanon},
					map[string]any{"name": "source", "valueCanonical": originCanon},
				)
			}
			if srcComment != "" {
				parts = append(parts, map[string]any{"name": "sourceComment", "valueString": srcComment})
			}
			srcConcept := map[string]any{"code": srcCode}
			if grpSrc != "" {
				srcConcept["system"] = grpSrc
			}
			parts = append(parts, map[string]any{"name": "sourceConcept", "valueCoding": srcConcept})
			matchParts = append(matchParts, map[string]any{"name": "match", "part": parts})
			return
		}

		if isReverse {
			// Emit target concept and sourceConcept per HL7 txTests R4 reverse expectations
			tgtConcept := map[string]any{"code": tgtCode}
			if grpTgt != "" {
				tgtConcept["system"] = grpTgt
			}
			if tgtDisp != "" {
				tgtConcept["display"] = tgtDisp
			}
			parts := []map[string]any{
				{"name": "concept", "valueCoding": tgtConcept},
				{"name": "equivalence", "valueCode": invertEquivalence(eqR4)},
			}
			if originCanon != "" {
				parts = append(parts,
					map[string]any{"name": "originMap", "valueCanonical": originCanon},
					map[string]any{"name": "source", "valueCanonical": originCanon},
				)
			}
			if srcComment != "" {
				parts = append(parts, map[string]any{"name": "sourceComment", "valueString": srcComment})
			}
			srcConcept := map[string]any{"code": srcCode}
			if grpSrc != "" {
				srcConcept["system"] = grpSrc
			}
			parts = append(parts, map[string]any{"name": "sourceConcept", "valueCoding": srcConcept})
			if tgtComment != "" {
				parts = append(parts, map[string]any{"name": "targetComment", "valueString": tgtComment})
			}
			matchParts = append(matchParts, map[string]any{"name": "match", "part": parts})
			if eqR4 != "disjoint" && eqR4 != "unmatched" {
				hasPositiveMatch = true
			}
			return
		}

		disp := validateTargetInCS(grpTgt, tgtCode, tgtDisp)
		tgtConcept := map[string]any{"code": tgtCode}
		if grpTgt != "" {
			tgtConcept["system"] = grpTgt
		}
		if disp != "" {
			tgtConcept["display"] = disp
		}
		parts := []map[string]any{
			{"name": "concept", "valueCoding": tgtConcept},
			{"name": "equivalence", "valueCode": eqR4},
		}
		if originCanon != "" {
			parts = append(parts,
				map[string]any{"name": "originMap", "valueCanonical": originCanon},
				map[string]any{"name": "source", "valueCanonical": originCanon},
			)
		}
		if srcComment != "" {
			parts = append(parts, map[string]any{"name": "sourceComment", "valueString": srcComment})
		}
		srcConcept := map[string]any{"code": srcCode}
		if grpSrc != "" {
			srcConcept["system"] = grpSrc
		}
		parts = append(parts, map[string]any{"name": "sourceConcept", "valueCoding": srcConcept})
		if tgtComment != "" {
			parts = append(parts, map[string]any{"name": "targetComment", "valueString": tgtComment})
		}
		matchParts = append(matchParts, map[string]any{"name": "match", "part": parts})
		if eqR4 != "disjoint" && eqR4 != "unmatched" {
			hasPositiveMatch = true
		}
	}

	isCodeInSourceScope := func(cmMap map[string]any, sys, code string) bool {
		srcScope := firstNonEmpty(strField(cmMap, "sourceUri"), strField(cmMap, "sourceCanonical"), strField(cmMap, "sourceScopeUri"), strField(cmMap, "sourceScopeCanonical"))
		if srcScope == "" {
			return true
		}
		_, vsConcepts, vsErr := s.evaluateValueSetFull(ctx, tenant, "", srcScope, nil, 0, false)
		if vsErr != nil {
			return true
		}
		return findConceptMatchInSlice(vsConcepts, sys, code, true) != nil
	}

	var translateWithMap func(cmMap map[string]any, originCanon string, depth int, isChained bool)
	translateWithMap = func(cmMap map[string]any, originCanon string, depth int, isChained bool) {
		if cmMap == nil || depth > 4 {
			return
		}
		thisCanon := cmCanonical(cmMap)
		if originCanon == "" {
			originCanon = thisCanon
		}
		if isChained && thisCanon != "" {
			addUsedCM(thisCanon)
		}
		groups, _ := cmMap["group"].([]any)
		for _, rawG := range groups {
			gm, ok := rawG.(map[string]any)
			if !ok {
				continue
			}
			grpSrc := strField(gm, "source")
			grpTgt := strField(gm, "target")
			elements, _ := gm["element"].([]any)

			// 1. targetcode lookup mode (reverse=false with targetcode)
			if targetCode != "" && len(srcCodings) == 0 && !reverse {
				reqSys := params["system"]
				if reqSys != "" && grpSrc != "" && !strings.EqualFold(reqSys, grpSrc) {
					continue
				}
				if targetSystem != "" && grpTgt != "" && !strings.EqualFold(targetSystem, grpTgt) {
					continue
				}
				for _, rawEl := range elements {
					elm, ok := rawEl.(map[string]any)
					if !ok {
						continue
					}
					elCode := strField(elm, "code")
					elDisp := strField(elm, "display")
					srcComment := extractElementComment(elm)
					targets, _ := elm["target"].([]any)
					for _, rawTgt := range targets {
						tm, ok := rawTgt.(map[string]any)
						if !ok {
							continue
						}
						tCode := strField(tm, "code")
						if !strings.EqualFold(tCode, targetCode) {
							continue
						}
						eqR4 := r5ToR4Equivalence(firstNonEmpty(strField(tm, "equivalence"), strField(tm, "relationship"), "equivalent"))
						appendMatch(originCanon, grpSrc, elCode, elDisp, srcComment, grpTgt, tCode, strField(tm, "display"), strField(tm, "comment"), eqR4, false, false)
					}
				}
				continue
			}

			for _, cand := range srcCodings {
				if reverse {
					// Reverse translates from cand.System (target) -> targetSystem (source)
					if cand.System != "" && grpTgt != "" && !strings.EqualFold(cand.System, grpTgt) {
						continue
					}
					if targetSystem != "" && grpSrc != "" && !strings.EqualFold(targetSystem, grpSrc) {
						continue
					}
					for _, rawEl := range elements {
						elm, ok := rawEl.(map[string]any)
						if !ok {
							continue
						}
						elCode := strField(elm, "code")
						elDisp := strField(elm, "display")
						srcComment := extractElementComment(elm)
						targets, _ := elm["target"].([]any)
						for _, rawTgt := range targets {
							tm, ok := rawTgt.(map[string]any)
							if !ok {
								continue
							}
							tCode := strField(tm, "code")
							if !strings.EqualFold(tCode, cand.Code) {
								continue
							}
							eqR4 := r5ToR4Equivalence(firstNonEmpty(strField(tm, "equivalence"), strField(tm, "relationship"), "equivalent"))
							appendMatch(originCanon, grpSrc, elCode, elDisp, srcComment, grpTgt, tCode, strField(tm, "display"), strField(tm, "comment"), eqR4, false, true)
						}
					}
					continue
				}

				// Forward mode
				if cand.System != "" && grpSrc != "" && !strings.EqualFold(cand.System, grpSrc) {
					continue
				}
				if targetSystem != "" && grpTgt != "" && !strings.EqualFold(targetSystem, grpTgt) {
					continue
				}
				matchedElement := false
				for _, rawEl := range elements {
					elm, ok := rawEl.(map[string]any)
					if !ok {
						continue
					}
					elCode := strField(elm, "code")
					if !strings.EqualFold(elCode, cand.Code) {
						continue
					}
					matchedElement = true
					elDisp := strField(elm, "display")
					srcComment := extractElementComment(elm)
					isNoMap, _ := elm["noMap"].(bool)
					targets, _ := elm["target"].([]any)
					if isNoMap || len(targets) == 0 {
						appendMatch(originCanon, grpSrc, elCode, elDisp, srcComment, grpTgt, "", "", "", "unmatched", true, false)
						continue
					}
					for _, rawTgt := range targets {
						tm, ok := rawTgt.(map[string]any)
						if !ok {
							continue
						}
						tCode := strField(tm, "code")
						eqR4 := r5ToR4Equivalence(firstNonEmpty(strField(tm, "equivalence"), strField(tm, "relationship"), "equivalent"))
						appendMatch(originCanon, grpSrc, elCode, elDisp, srcComment, grpTgt, tCode, strField(tm, "display"), strField(tm, "comment"), eqR4, eqR4 == "unmatched" || tCode == "", false)
					}
				}

				if !matchedElement {
					if unm, ok := gm["unmapped"].(map[string]any); ok {
						if !isCodeInSourceScope(cmMap, grpSrc, cand.Code) {
							continue
						}
						mode := strings.ToLower(strField(unm, "mode"))
						switch mode {
						case "fixed":
							uCode := strField(unm, "code")
							uDisp := strField(unm, "display")
							uEqRaw := firstNonEmpty(extractUnmappedRelExt(unm), strField(unm, "equivalence"), strField(unm, "relationship"), "relatedto")
							uEqR4 := r5ToR4Equivalence(uEqRaw)
							if uCode != "" {
								appendMatch(originCanon, grpSrc, cand.Code, cand.Display, "", grpTgt, uCode, uDisp, "", uEqR4, false, false)
							}
						case "other-map":
							otherRef := firstNonEmpty(strField(unm, "url"), strField(unm, "otherMap"))
							otherBase, _ := canonicalSplit(otherRef)
							if nextMap := allMapsByURL[otherRef]; nextMap != nil {
								translateWithMap(nextMap, originCanon, depth+1, true)
							} else if nextMap := allMapsByURL[otherBase]; nextMap != nil {
								translateWithMap(nextMap, originCanon, depth+1, true)
							}
						}
					}
				}
			}
		}
	}

	for _, cmMap := range cmMaps {
		if cmURL == "" && cmID == "" && secondaryURLs[strField(cmMap, "url")] {
			continue
		}
		translateWithMap(cmMap, cmCanonical(cmMap), 0, false)
	}

	// Fallback to built-in ConceptMap entries if no dynamic ConceptMap resource matched
	if len(matchParts) == 0 && len(cmMaps) == 0 {
		for _, cand := range srcCodings {
			for _, entry := range builtInConceptMaps {
				if cmURL != "" && !strings.EqualFold(entry.MapURL, baseCMURL) {
					continue
				}
				srcSys, srcCode := entry.SourceSystem, entry.SourceCode
				tgtSys, tgtCode, tgtDisp := entry.TargetSystem, entry.TargetCode, entry.TargetDisp
				if reverse {
					srcSys, srcCode = entry.TargetSystem, entry.TargetCode
					tgtSys, tgtCode, tgtDisp = entry.SourceSystem, entry.SourceCode, entry.SourceDisp
				}
				if !strings.EqualFold(srcCode, cand.Code) {
					continue
				}
				if cand.System != "" && srcSys != "" && !strings.EqualFold(cand.System, srcSys) {
					continue
				}
				if targetSystem != "" && tgtSys != "" && !strings.EqualFold(tgtSys, targetSystem) {
					continue
				}
				eq := entry.Equivalence
				if reverse {
					eq = invertEquivalence(eq)
				}
				conceptCoding := map[string]any{"code": tgtCode}
				if tgtSys != "" {
					conceptCoding["system"] = tgtSys
				}
				if tgtDisp != "" {
					conceptCoding["display"] = tgtDisp
				}
				parts := []map[string]any{
					{"name": "concept", "valueCoding": conceptCoding},
					{"name": "equivalence", "valueCode": eq},
				}
				if entry.MapURL != "" {
					parts = append(parts,
						map[string]any{"name": "originMap", "valueCanonical": entry.MapURL},
						map[string]any{"name": "source", "valueCanonical": entry.MapURL},
					)
				}
				if !reverse {
					sc := map[string]any{"code": srcCode}
					if srcSys != "" {
						sc["system"] = srcSys
					}
					parts = append(parts, map[string]any{"name": "sourceConcept", "valueCoding": sc})
				}
				matchParts = append(matchParts, map[string]any{"name": "match", "part": parts})
				hasPositiveMatch = true
			}
		}
	}

	var outParams []map[string]any
	for _, em := range errorMsgs {
		outParams = append(outParams, map[string]any{"name": "error", "valueString": em})
	}
	outParams = append(outParams, matchParts...)
	if len(matchParts) == 0 {
		dispCode := targetCode
		dispSys := params["system"]
		if len(srcCodings) > 0 {
			dispCode = srcCodings[0].Code
			dispSys = srcCodings[0].System
		}
		msg := fmt.Sprintf("No translation found for code '%s' from '%s' to '%s'", dispCode, firstNonEmpty(dispSys, "unknown"), firstNonEmpty(targetSystem, "unknown"))
		outParams = append(outParams, map[string]any{"name": "message", "valueString": msg})
	}
	outParams = append(outParams, map[string]any{"name": "result", "valueBoolean": hasPositiveMatch})
	for _, u := range usedConceptMaps {
		outParams = append(outParams, map[string]any{"name": "used-conceptmap", "valueUri": u})
	}

	s.writeTerminologyResourceResponse(w, r, "Parameters", map[string]any{
		"resourceType": "Parameters",
		"parameter":    outParams,
	})
}

func extractElementComment(elm map[string]any) string {
	rawExt, ok := elm["extension"].([]any)
	if !ok {
		return ""
	}
	for _, re := range rawExt {
		if em, ok := re.(map[string]any); ok {
			if strings.HasSuffix(strField(em, "url"), "ConceptMap.group.element.comment") {
				if v := strField(em, "valueString"); v != "" {
					return v
				}
			}
		}
	}
	return ""
}

func extractUnmappedRelExt(unm map[string]any) string {
	rawExt, ok := unm["extension"].([]any)
	if !ok {
		return ""
	}
	for _, re := range rawExt {
		if em, ok := re.(map[string]any); ok {
			if strings.HasSuffix(strField(em, "url"), "ConceptMap.group.unmapped.relationship") {
				if v := strField(em, "valueCode"); v != "" {
					return v
				}
			}
		}
	}
	return ""
}
