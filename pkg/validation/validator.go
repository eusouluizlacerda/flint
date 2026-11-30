package validation

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// Validator validates FHIR resources against StructureDefinitions and ValueSets.
type Validator interface {
	ValidateJSON(expectedResType string, rawJSON []byte) *Outcome
	ValidateResource(expectedResType string, resMap map[string]any) *Outcome
}

// ProfileValidator extends Validator with US Core / StructureDefinition profile and mode validation.
type ProfileValidator interface {
	Validator
	ValidateJSONWithProfiles(expectedResType string, rawJSON []byte, profiles []string, mode string) *Outcome
	ValidateResourceWithProfiles(expectedResType string, resMap map[string]any, profiles []string, mode string) *Outcome
}

// Options configures validation strictness.
type Options struct {
	DisallowUnknownFields   bool // If true, undeclared elements cause validation errors
	EnforceRequiredElements bool // If true, 1..1 minimum cardinality fields are mandatory
	EnforceValueSets        bool // If true, required ValueSet code bindings are enforced
	EnforcePrimitiveFormats bool // If true, id, date, dateTime, and instant formats are verified
}

// DefaultOptions returns standard production-grade validation options.
func DefaultOptions() Options {
	return Options{
		DisallowUnknownFields:   true,
		EnforceRequiredElements: true,
		EnforceValueSets:        true,
		EnforcePrimitiveFormats: true,
	}
}

// Engine implements the Validator interface.
type Engine struct {
	schemas               map[string]ResourceSchema
	opts                  Options
	customMu              sync.RWMutex
	customProfiles        map[string]map[string]any
	fhirPathEval          func(root map[string]any, expr string) []any
	valueSetValidator     func(vsCanonical, system, code string) (knownVS bool, valid bool)
	customProfileResolver func(profile string) map[string]any
}

// NewEngine creates a new validation engine with default Big 5 schemas.
func NewEngine(opts Options) *Engine {
	return &Engine{
		schemas:        DefaultSchemas(),
		opts:           opts,
		customProfiles: make(map[string]map[string]any),
	}
}

// SetFHIRPathEvaluator configures an optional HL7 FHIRPath R4 evaluator used to
// evaluate StructureDefinition constraint.expression invariants during validation.
func (e *Engine) SetFHIRPathEvaluator(fn func(root map[string]any, expr string) []any) {
	e.customMu.Lock()
	defer e.customMu.Unlock()
	e.fhirPathEval = fn
}

// SetValueSetValidator configures an optional terminology resolver used to enforce
// StructureDefinition ElementDefinition.binding (strength=="required") against
// IG-loaded, stored, or built-in ValueSets.
func (e *Engine) SetValueSetValidator(fn func(vsCanonical, system, code string) (knownVS bool, valid bool)) {
	e.customMu.Lock()
	defer e.customMu.Unlock()
	e.valueSetValidator = fn
}

// SetCustomProfileResolver configures an optional cluster-aware fallback resolver
// invoked when a custom StructureDefinition profile URL/ID is not yet cached locally.
func (e *Engine) SetCustomProfileResolver(fn func(profile string) map[string]any) {
	e.customMu.Lock()
	defer e.customMu.Unlock()
	e.customProfileResolver = fn
}

// RegisterStructureDefinition registers a custom HL7 FHIR R4 StructureDefinition
// resource map (by canonical url, versioned url|version, and/or id) for runtime profile validation.
func (e *Engine) RegisterStructureDefinition(sdMap map[string]any) {
	if e == nil || sdMap == nil {
		return
	}
	e.customMu.Lock()
	defer e.customMu.Unlock()
	if e.customProfiles == nil {
		e.customProfiles = make(map[string]map[string]any)
	}
	u := strings.TrimSpace(extractStringOrWrapped(sdMap["url"]))
	ver := strings.TrimSpace(extractStringOrWrapped(sdMap["version"]))
	if u != "" {
		e.customProfiles[u] = sdMap
		if ver != "" && !strings.Contains(u, "|") {
			e.customProfiles[u+"|"+ver] = sdMap
		}
	}
	if id := strings.TrimSpace(extractStringOrWrapped(sdMap["id"])); id != "" {
		e.customProfiles["StructureDefinition/"+id] = sdMap
		e.customProfiles[id] = sdMap
	}
}

// RegisterStructureDefinitionJSON parses and registers a custom HL7 FHIR R4
// StructureDefinition JSON document for runtime profile validation.
func (e *Engine) RegisterStructureDefinitionJSON(rawJSON []byte) error {
	var sdMap map[string]any
	if err := json.Unmarshal(rawJSON, &sdMap); err != nil {
		return fmt.Errorf("unmarshal StructureDefinition JSON: %w", err)
	}
	e.RegisterStructureDefinition(sdMap)
	return nil
}

func (e *Engine) lookupCustomStructureDefinition(profile string) (map[string]any, bool) {
	if e == nil {
		return nil, false
	}
	profile = strings.TrimSpace(profile)
	if profile == "" {
		return nil, false
	}
	if sd, ok := e.lookupCachedCustomStructureDefinition(profile); ok {
		return sd, true
	}
	e.customMu.RLock()
	resolver := e.customProfileResolver
	e.customMu.RUnlock()
	if resolver != nil {
		if resolved := resolver(profile); resolved != nil {
			e.RegisterStructureDefinition(resolved)
			if sd, ok := e.lookupCachedCustomStructureDefinition(profile); ok {
				return sd, true
			}
			return resolved, true
		}
	}
	return nil, false
}

func (e *Engine) lookupCachedCustomStructureDefinition(profile string) (map[string]any, bool) {
	e.customMu.RLock()
	defer e.customMu.RUnlock()
	if e.customProfiles == nil {
		return nil, false
	}
	if sd, ok := e.customProfiles[profile]; ok {
		return sd, true
	}
	if pipeIdx := strings.IndexByte(profile, '|'); pipeIdx != -1 {
		baseProf := strings.TrimSpace(profile[:pipeIdx])
		reqVer := strings.TrimSpace(profile[pipeIdx+1:])
		if sd, ok := e.customProfiles[baseProf]; ok {
			sdVer := strings.TrimSpace(extractStringOrWrapped(sd["version"]))
			if sdVer == "" || sdVer == reqVer {
				return sd, true
			}
		}
	}
	return nil, false
}

// RegisterSchema registers or overrides a ResourceSchema in the engine.
func (e *Engine) RegisterSchema(schema ResourceSchema) {
	e.schemas[schema.ResourceType] = schema
}

// ValidateJSON validates a raw JSON byte slice for a given FHIR resource type.
func (e *Engine) ValidateJSON(expectedResType string, rawJSON []byte) *Outcome {
	outcome := NewOutcome()

	if len(rawJSON) == 0 {
		outcome.AddError(CodeStructure, "Payload body is empty")
		return outcome
	}

	var resMap map[string]any
	if err := json.Unmarshal(rawJSON, &resMap); err != nil {
		outcome.AddError(CodeStructure, fmt.Sprintf("Malformed FHIR JSON: %v", err))
		return outcome
	}

	return e.ValidateResource(expectedResType, resMap)
}

// ValidateResource validates an unmarshaled JSON map.
func (e *Engine) ValidateResource(expectedResType string, resMap map[string]any) *Outcome {
	outcome := NewOutcome()

	// 1. Verify resourceType
	rawType, ok := resMap["resourceType"]
	if !ok || rawType == nil {
		outcome.AddError(CodeRequired, "Missing 'resourceType' in resource object", expectedResType)
		return outcome
	}

	resTypeStr, ok := rawType.(string)
	if !ok || resTypeStr == "" {
		outcome.AddError(CodeStructure, "'resourceType' must be a non-empty string", expectedResType)
		return outcome
	}

	if expectedResType != "" && resTypeStr != expectedResType {
		outcome.AddError(CodeInvariant,
			fmt.Sprintf("Resource type %q does not match expected endpoint type %q", resTypeStr, expectedResType),
			resTypeStr+".resourceType")
		return outcome
	}

	// 2. Lookup Schema
	schema, ok := e.schemas[resTypeStr]
	if !ok {
		// If unknown resource type
		outcome.AddWarning(CodeNotSupported,
			fmt.Sprintf("Resource type %q is not registered for full StructureDefinition validation", resTypeStr),
			resTypeStr)
		return outcome
	}

	// 3. Disallow unknown fields
	if e.opts.DisallowUnknownFields {
		for key := range resMap {
			cleanKey := strings.TrimPrefix(key, "_")
			if !schema.AllowedFields[cleanKey] {
				outcome.AddError(CodeStructure,
					fmt.Sprintf("Unrecognized element %q for resource %s", key, resTypeStr),
					resTypeStr+"."+key)
			}
		}
	}

	// 3b. Enforce polymorphic choice[x] mutual exclusion on top-level elements
	validateChoiceGroupMutualExclusion(resTypeStr, schema.ChoiceGroups, resMap, outcome)

	// 4. Required elements check (1..1 min cardinality)
	if e.opts.EnforceRequiredElements {
		for _, reqField := range schema.RequiredFields {
			val, present := resMap[reqField]
			if !present || val == nil || isEmptyValue(val) {
				switch reqField {
				case "class":
					val, present = resMap["classValue"]
				case "medication":
					if v, ok := resMap["medicationCodeableConcept"]; ok && v != nil && !isEmptyValue(v) {
						val, present = v, true
					} else if v, ok := resMap["medicationReference"]; ok && v != nil && !isEmptyValue(v) {
						val, present = v, true
					}
				case "occurrence":
					if v, ok := resMap["occurrenceDateTime"]; ok && v != nil && !isEmptyValue(v) {
						val, present = v, true
					} else if v, ok := resMap["occurrenceString"]; ok && v != nil && !isEmptyValue(v) {
						val, present = v, true
					}
				}
			}
			if !present || val == nil || isEmptyValue(val) {
				outcome.AddError(CodeRequired,
					fmt.Sprintf("Missing required element %q on %s", reqField, resTypeStr),
					resTypeStr+"."+reqField)
			}
		}
	}

	// 5. Primitive type format checks
	if e.opts.EnforcePrimitiveFormats {
		e.validatePrimitiveFormats(resTypeStr, schema, resMap, outcome)
	}

	// 6. ValueSet code bindings check
	if e.opts.EnforceValueSets {
		e.validateCodeBindings(resTypeStr, schema, resMap, outcome)
	}

	// 7. Recursive BackboneElement, complex datatype, and embedded ContainedResource validation
	e.validateNestedChildren(resTypeStr, schema.ChildDescriptors, resMap, outcome, 0)

	// 8. Core HL7 FHIR R4 cross-element invariants (obs-6, obs-7, pat-1, dom-3, bdl-3)
	e.validateR4CoreInvariants(resTypeStr, resMap, outcome)

	// 9. Enforce any custom StructureDefinition profiles declared in meta.profile
	if metaMap, ok := resMap["meta"].(map[string]any); ok {
		if profArr, ok := metaMap["profile"].([]any); ok {
			for _, item := range profArr {
				rawProf := strings.TrimSpace(extractStringOrWrapped(item))
				if rawProf == "" {
					continue
				}
				if sdMap, ok := e.lookupCustomStructureDefinition(rawProf); ok {
					e.validateAgainstCustomStructureDefinition(rawProf, sdMap, resTypeStr, resMap, outcome)
				}
			}
		}
	}

	return outcome
}

func (e *Engine) validatePrimitiveFormats(resType string, schema ResourceSchema, resMap map[string]any, outcome *Outcome) {
	// id format
	if idVal, ok := resMap["id"]; ok && idVal != nil {
		idStr := extractStringOrWrapped(idVal)
		if idStr != "" && !IDRegex.MatchString(idStr) {
			outcome.AddError(CodeValue,
				fmt.Sprintf("Invalid resource id format %q (must match regex %s)", idStr, IDRegex.String()),
				resType+".id")
		}
	}

	checkedDate := make(map[string]bool)
	for dField := range schema.DateFields {
		checkedDate[dField] = true
		if dVal, ok := resMap[dField]; ok && dVal != nil {
			dStr := extractStringOrWrapped(dVal)
			if dStr != "" && !DateRegex.MatchString(dStr) {
				outcome.AddError(CodeValue,
					fmt.Sprintf("Invalid %s format %q (must be YYYY, YYYY-MM, or YYYY-MM-DD)", dField, dStr),
					resType+"."+dField)
			}
		}
	}
	if !checkedDate["birthDate"] {
		if bVal, ok := resMap["birthDate"]; ok && bVal != nil {
			bStr := extractStringOrWrapped(bVal)
			if bStr != "" && !DateRegex.MatchString(bStr) {
				outcome.AddError(CodeValue,
					fmt.Sprintf("Invalid birthDate format %q (must be YYYY, YYYY-MM, or YYYY-MM-DD)", bStr),
					resType+".birthDate")
			}
		}
	}

	checkedDateTime := make(map[string]bool)
	for dtField := range schema.DateTimeFields {
		checkedDateTime[dtField] = true
		if dtVal, ok := resMap[dtField]; ok && dtVal != nil {
			dtStr := extractStringOrWrapped(dtVal)
			if dtStr != "" && !DateTimeRegex.MatchString(dtStr) {
				outcome.AddError(CodeValue,
					fmt.Sprintf("Invalid %s format %q", dtField, dtStr),
					resType+"."+dtField)
			}
		}
	}
	for _, dtField := range []string{"effectiveDateTime", "authoredOn", "recordedDate", "occurrenceDateTime", "performedDateTime", "receivedTime"} {
		if checkedDateTime[dtField] {
			continue
		}
		if dtVal, ok := resMap[dtField]; ok && dtVal != nil {
			dtStr := extractStringOrWrapped(dtVal)
			if dtStr != "" && !DateTimeRegex.MatchString(dtStr) {
				outcome.AddError(CodeValue,
					fmt.Sprintf("Invalid %s format %q", dtField, dtStr),
					resType+"."+dtField)
			}
		}
	}

	checkedInstant := make(map[string]bool)
	for instField := range schema.InstantFields {
		checkedInstant[instField] = true
		if instVal, ok := resMap[instField]; ok && instVal != nil {
			instStr := extractStringOrWrapped(instVal)
			if instStr != "" && !InstantRegex.MatchString(instStr) {
				outcome.AddError(CodeValue,
					fmt.Sprintf("Invalid %s instant format %q (requires full timestamp with timezone)", instField, instStr),
					resType+"."+instField)
			}
		}
	}
	if !checkedInstant["issued"] {
		if instVal, ok := resMap["issued"]; ok && instVal != nil {
			instStr := extractStringOrWrapped(instVal)
			if instStr != "" && !InstantRegex.MatchString(instStr) {
				outcome.AddError(CodeValue,
					fmt.Sprintf("Invalid issued instant format %q (requires full timestamp with timezone)", instStr),
					resType+".issued")
			}
		}
	}
}

func isValidCodeInSet(validCodes map[string]bool, code string) bool {
	if validCodes[code] {
		return true
	}
	normalized := strings.ToLower(strings.ReplaceAll(code, "_", "-"))
	return validCodes[normalized]
}

func (e *Engine) validateCodeBindings(resType string, schema ResourceSchema, resMap map[string]any, outcome *Outcome) {
	for field, validCodes := range schema.CodeBindings {
		val, present := resMap[field]
		if !present || val == nil {
			continue
		}

		path := resType + "." + field
		uri := schema.ValueSetURIs[field]

		switch v := val.(type) {
		case string:
			if !isValidCodeInSet(validCodes, v) {
				outcome.AddError(CodeInvalid,
					fmt.Sprintf("Code %q is not in required ValueSet %s", v, uri),
					path)
			}
		case map[string]any:
			// Check protojson wrapped value: {"value": "male"} or {"value": "MALE"}
			if wrappedVal, ok := v["value"].(string); ok {
				if !isValidCodeInSet(validCodes, wrappedVal) {
					outcome.AddError(CodeInvalid,
						fmt.Sprintf("Code %q is not in required ValueSet %s", wrappedVal, uri),
						path)
				}
				continue
			}
			// Handle CodeableConcept with coding array
			if codingList, ok := v["coding"].([]any); ok && len(codingList) > 0 {
				foundValid := false
				for _, cItem := range codingList {
					if cMap, ok := cItem.(map[string]any); ok {
						codeStr := extractStringOrWrapped(cMap["code"])
						if codeStr != "" && isValidCodeInSet(validCodes, codeStr) {
							foundValid = true
							break
						}
					}
				}
				if !foundValid {
					outcome.AddError(CodeInvalid,
						fmt.Sprintf("None of the provided codings match required ValueSet %s", uri),
						path)
				}
			} else {
				codeStr := extractStringOrWrapped(v["code"])
				if codeStr != "" && !isValidCodeInSet(validCodes, codeStr) {
					outcome.AddError(CodeInvalid,
						fmt.Sprintf("Code %q is not in required ValueSet %s", codeStr, uri),
						path)
				}
			}
		}
	}
}

func extractStringOrWrapped(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if m, ok := v.(map[string]any); ok {
		if s, ok := m["value"].(string); ok {
			return s
		}
	}
	return ""
}

func isEmptyValue(v any) bool {
	switch val := v.(type) {
	case string:
		return val == ""
	case []any:
		return len(val) == 0
	case map[string]any:
		return len(val) == 0
	default:
		return false
	}
}

var (
	nestedDetailsMu    sync.RWMutex
	nestedDetailsCache = make(map[protoreflect.FullName]protoSchemaDetails)
)

func validateChoiceGroupMutualExclusion(
	elementPath string,
	choiceGroups map[string][]string,
	elemMap map[string]any,
	outcome *Outcome,
) {
	if len(choiceGroups) == 0 || len(elemMap) == 0 {
		return
	}
	for baseGroup, candidates := range choiceGroups {
		var present []string
		for _, cand := range candidates {
			v, hasV := elemMap[cand]
			ext, hasExt := elemMap["_"+cand]
			if (hasV && v != nil) || (hasExt && ext != nil) {
				present = append(present, cand)
			}
		}
		if len(present) > 1 {
			outcome.AddError(CodeStructure,
				fmt.Sprintf("Polymorphic choice element %s.%s[x] cannot specify multiple types simultaneously (%s)",
					elementPath, baseGroup, strings.Join(present, ", ")),
				fmt.Sprintf("%s.%s[x]", elementPath, baseGroup))
		}
	}
}

func cachedProtoSchemaDetails(md protoreflect.MessageDescriptor) protoSchemaDetails {
	if md == nil {
		return protoSchemaDetails{}
	}
	fn := md.FullName()
	nestedDetailsMu.RLock()
	det, ok := nestedDetailsCache[fn]
	nestedDetailsMu.RUnlock()
	if ok {
		return det
	}
	det = deriveProtoSchemaDetails(md)
	nestedDetailsMu.Lock()
	nestedDetailsCache[fn] = det
	nestedDetailsMu.Unlock()
	return det
}

func (e *Engine) validateNestedChildren(
	parentPath string,
	childDescs map[string]protoreflect.MessageDescriptor,
	parentMap map[string]any,
	outcome *Outcome,
	depth int,
) {
	if depth > 6 || len(childDescs) == 0 {
		return
	}
	for key, val := range parentMap {
		if val == nil {
			continue
		}
		cleanKey := strings.TrimPrefix(key, "_")
		childMD, ok := childDescs[cleanKey]
		if !ok || childMD == nil {
			continue
		}
		fieldPath := parentPath + "." + key
		if string(childMD.FullName()) == "google.fhir.r4.core.ContainedResource" || string(childMD.FullName()) == "google.protobuf.Any" {
			// Skip full resource schema check on PATCH entry payloads inside Bundles
			if reqMap, hasReq := parentMap["request"].(map[string]any); hasReq {
				if strings.EqualFold(extractStringOrWrapped(reqMap["method"]), "PATCH") {
					continue
				}
			}
			switch v := val.(type) {
			case map[string]any:
				e.validateEmbeddedResource(fieldPath, v, outcome)
			case []any:
				for idx, item := range v {
					if itemMap, ok := item.(map[string]any); ok {
						e.validateEmbeddedResource(fmt.Sprintf("%s[%d]", fieldPath, idx), itemMap, outcome)
					}
				}
			}
			continue
		}

		switch v := val.(type) {
		case map[string]any:
			e.validateComplexElement(fieldPath, childMD, v, outcome, depth+1)
		case []any:
			for idx, item := range v {
				if itemMap, ok := item.(map[string]any); ok {
					e.validateComplexElement(fmt.Sprintf("%s[%d]", fieldPath, idx), childMD, itemMap, outcome, depth+1)
				}
			}
		}
	}
}

func (e *Engine) validateEmbeddedResource(fieldPath string, resMap map[string]any, outcome *Outcome) {
	subOutcome := e.ValidateResource("", resMap)
	for _, iss := range subOutcome.Issues {
		exprs := make([]string, 0, len(iss.Expression))
		for _, ex := range iss.Expression {
			if dotIdx := strings.IndexByte(ex, '.'); dotIdx != -1 {
				exprs = append(exprs, fieldPath+ex[dotIdx:])
			} else {
				exprs = append(exprs, fieldPath)
			}
		}
		if len(exprs) == 0 {
			exprs = []string{fieldPath}
		}
		outcome.Issues = append(outcome.Issues, Issue{
			Severity:    iss.Severity,
			Code:        iss.Code,
			Diagnostics: iss.Diagnostics,
			Expression:  exprs,
		})
	}
}

func (e *Engine) validateComplexElement(
	elementPath string,
	md protoreflect.MessageDescriptor,
	elemMap map[string]any,
	outcome *Outcome,
	depth int,
) {
	if md == nil || depth > 6 {
		return
	}
	det := cachedProtoSchemaDetails(md)

	validateChoiceGroupMutualExclusion(elementPath, det.choiceGroups, elemMap, outcome)

	if e.opts.DisallowUnknownFields {
		for key := range elemMap {
			cleanKey := strings.TrimPrefix(key, "_")
			if !det.allowedFields[cleanKey] {
				outcome.AddError(CodeStructure,
					fmt.Sprintf("Unrecognized nested element %q at %s", key, elementPath),
					elementPath+"."+key)
			}
		}
	}

	if e.opts.EnforcePrimitiveFormats {
		for dField := range det.dateFields {
			if dVal, ok := elemMap[dField]; ok && dVal != nil {
				dStr := extractStringOrWrapped(dVal)
				if dStr != "" && !DateRegex.MatchString(dStr) {
					outcome.AddError(CodeValue,
						fmt.Sprintf("Invalid %s format %q at %s.%s (must be YYYY, YYYY-MM, or YYYY-MM-DD)", dField, dStr, elementPath, dField),
						elementPath+"."+dField)
				}
			}
		}
		for dtField := range det.dateTimeFields {
			if dtVal, ok := elemMap[dtField]; ok && dtVal != nil {
				dtStr := extractStringOrWrapped(dtVal)
				if dtStr != "" && !DateTimeRegex.MatchString(dtStr) {
					outcome.AddError(CodeValue,
						fmt.Sprintf("Invalid %s format %q at %s.%s", dtField, dtStr, elementPath, dtField),
						elementPath+"."+dtField)
				}
			}
		}
		for instField := range det.instantFields {
			if instVal, ok := elemMap[instField]; ok && instVal != nil {
				instStr := extractStringOrWrapped(instVal)
				if instStr != "" && !InstantRegex.MatchString(instStr) {
					outcome.AddError(CodeValue,
						fmt.Sprintf("Invalid %s instant format %q at %s.%s (requires full timestamp with timezone)", instField, instStr, elementPath, instField),
						elementPath+"."+instField)
				}
			}
		}
	}

	e.validateNestedChildren(elementPath, det.childDescriptors, elemMap, outcome, depth)
}

// ValidateJSONWithProfiles validates a raw JSON byte slice against base FHIR R4 rules,
// optional $validate operation mode ("create", "update", "delete"), and explicit or
// meta.profile-declared US Core v6.1.0 / v7.0.0 StructureDefinition profiles.
func (e *Engine) ValidateJSONWithProfiles(expectedResType string, rawJSON []byte, profiles []string, mode string) *Outcome {
	outcome := NewOutcome()
	if len(rawJSON) == 0 {
		outcome.AddError(CodeStructure, "Payload body is empty")
		return outcome
	}
	var resMap map[string]any
	if err := json.Unmarshal(rawJSON, &resMap); err != nil {
		outcome.AddError(CodeStructure, fmt.Sprintf("Malformed FHIR JSON: %v", err))
		return outcome
	}
	return e.ValidateResourceWithProfiles(expectedResType, resMap, profiles, mode)
}

// ValidateResourceWithProfiles validates an unmarshaled JSON map against base FHIR R4 rules,
// optional $validate operation mode ("create", "update", "delete"), and explicit or
// meta.profile-declared US Core v6.1.0 / v7.0.0 StructureDefinition profiles.
func (e *Engine) ValidateResourceWithProfiles(expectedResType string, resMap map[string]any, profiles []string, mode string) *Outcome {
	if expectedResType == "" && (resMap == nil || resMap["resourceType"] == nil) {
		if lmOutcome, handled := e.validateCRDLogicalModels(resMap, profiles); handled {
			return lmOutcome
		}
	}
	outcome := e.ValidateResource(expectedResType, resMap)
	resTypeStr, _ := resMap["resourceType"].(string)
	if resTypeStr == "" {
		return outcome
	}

	if trimmedMode := strings.ToLower(strings.TrimSpace(mode)); trimmedMode != "" {
		switch trimmedMode {
		case "create":
		case "update", "delete":
			if extractStringOrWrapped(resMap["id"]) == "" {
				outcome.AddError(CodeRequired,
					fmt.Sprintf("Resource id is required when $validate mode is %q", trimmedMode),
					resTypeStr+".id")
			}
		default:
			outcome.AddError(CodeValue,
				fmt.Sprintf("Unsupported $validate mode %q (expected create, update, or delete)", mode),
				resTypeStr)
		}
	}

	var allProfiles []string
	seen := make(map[string]bool)
	metaProfileSeen := make(map[string]bool)
	addProf := func(p string) {
		p = strings.TrimSpace(p)
		if p != "" && !seen[p] {
			seen[p] = true
			allProfiles = append(allProfiles, p)
		}
	}
	for _, p := range profiles {
		for part := range strings.SplitSeq(p, ",") {
			addProf(part)
		}
	}
	if metaMap, ok := resMap["meta"].(map[string]any); ok {
		if profArr, ok := metaMap["profile"].([]any); ok {
			for _, item := range profArr {
				rawMetaProf := strings.TrimSpace(extractStringOrWrapped(item))
				if rawMetaProf != "" {
					metaProfileSeen[rawMetaProf] = true
					addProf(rawMetaProf)
				}
			}
		}
	}

	for _, rawProf := range allProfiles {
		baseProf := rawProf
		profVer := ""
		if pipeIdx := strings.IndexByte(rawProf, '|'); pipeIdx != -1 {
			baseProf = strings.TrimSpace(rawProf[:pipeIdx])
			profVer = strings.TrimSpace(rawProf[pipeIdx+1:])
		}
		spec, known := usCoreProfileSpecs[baseProf]
		if !known {
			spec, known = resolveUSQualityCoreProfileSpec(baseProf)
		}
		if !known {
			if after, ok := strings.CutPrefix(baseProf, "http://hl7.org/fhir/StructureDefinition/"); ok {
				targetRT := strings.TrimSpace(after)
				if targetRT == "" || targetRT == "Resource" || targetRT == "DomainResource" {
					continue
				}
				if _, isBaseRT := e.schemas[targetRT]; isBaseRT {
					if targetRT != resTypeStr {
						outcome.AddError(CodeInvariant,
							fmt.Sprintf("Resource of type %q does not conform to profile %q (expected resourceType %q)", resTypeStr, rawProf, targetRT),
							resTypeStr+".resourceType")
					}
					continue
				}
			}
			if sdMap, ok := e.lookupCustomStructureDefinition(rawProf); ok {
				if !metaProfileSeen[rawProf] {
					e.validateAgainstCustomStructureDefinition(rawProf, sdMap, resTypeStr, resMap, outcome)
				}
				continue
			}
			outcome.AddWarning(CodeNotSupported,
				fmt.Sprintf("Profile %q is not registered in the US Core StructureDefinition registry; validated against base %s schema", rawProf, resTypeStr),
				resTypeStr+".meta.profile")
			continue
		}

		if spec.ResourceType != resTypeStr {
			outcome.AddError(CodeInvariant,
				fmt.Sprintf("Resource of type %q does not conform to %s profile %q", resTypeStr, spec.ResourceType, rawProf),
				resTypeStr+".resourceType")
			continue
		}

		for _, reqField := range spec.RequiredFields {
			// US Core v8.0.0 relaxed Patient.gender from mandatory (1..1) to optional (0..1) in favor of us-core-sex.
			if spec.Slug == "us-core-patient" && reqField == "gender" && strings.HasPrefix(profVer, "8.") {
				continue
			}
			if !hasUSCoreRequiredElement(resMap, reqField) {
				exprField := strings.TrimSuffix(reqField, "[x]")
				if idx := strings.IndexByte(exprField, '|'); idx != -1 {
					exprField = exprField[:idx]
				}
				outcome.AddError(CodeRequired,
					fmt.Sprintf("US Core profile %s requires element %q on %s", spec.Slug, reqField, resTypeStr),
					resTypeStr+"."+exprField)
			}
		}

		if spec.CustomCheck != nil {
			spec.CustomCheck(resTypeStr, resMap, outcome)
		}
		if sdMap, ok := e.lookupCustomStructureDefinition(rawProf); ok && !metaProfileSeen[rawProf] {
			e.validateAgainstCustomStructureDefinition(rawProf, sdMap, resTypeStr, resMap, outcome)
		}
	}

	return outcome
}

type usCoreProfileSpec struct {
	Slug           string
	ResourceType   string
	RequiredFields []string
	CustomCheck    func(resType string, resMap map[string]any, outcome *Outcome)
}

func hasUSCoreRequiredElement(resMap map[string]any, fieldSpec string) bool {
	for candidate := range strings.SplitSeq(fieldSpec, "|") {
		candidate = strings.TrimSpace(candidate)
		switch candidate {
		case "effective[x]":
			for _, k := range []string{"effectiveDateTime", "effectivePeriod", "effectiveTiming", "effectiveInstant"} {
				if v, ok := resMap[k]; ok && v != nil && !isEmptyValue(v) {
					return true
				}
			}
		case "value[x]":
			for _, k := range []string{
				"valueQuantity", "valueCodeableConcept", "valueString", "valueBoolean",
				"valueInteger", "valueRange", "valueRatio", "valueSampledData",
				"valueTime", "valueDateTime", "valuePeriod",
			} {
				if v, ok := resMap[k]; ok && v != nil && !isEmptyValue(v) {
					return true
				}
			}
		case "medication[x]":
			for _, k := range []string{"medicationCodeableConcept", "medicationReference"} {
				if v, ok := resMap[k]; ok && v != nil && !isEmptyValue(v) {
					return true
				}
			}
		case "code[x]":
			for _, k := range []string{"codeCodeableConcept", "codeReference"} {
				if v, ok := resMap[k]; ok && v != nil && !isEmptyValue(v) {
					return true
				}
			}
		case "occurrence[x]":
			for _, k := range []string{"occurrenceDateTime", "occurrencePeriod", "occurrenceString"} {
				if v, ok := resMap[k]; ok && v != nil && !isEmptyValue(v) {
					return true
				}
			}
		case "performed[x]":
			for _, k := range []string{"performedDateTime", "performedPeriod", "performedString", "performedAge", "performedRange"} {
				if v, ok := resMap[k]; ok && v != nil && !isEmptyValue(v) {
					return true
				}
			}
		case "class":
			for _, k := range []string{"class", "classValue"} {
				if v, ok := resMap[k]; ok && v != nil && !isEmptyValue(v) {
					return true
				}
			}
		default:
			if v, ok := resMap[candidate]; ok && v != nil && !isEmptyValue(v) {
				return true
			}
		}
	}
	return false
}

func extractCodesFromElement(v any) []string {
	switch val := v.(type) {
	case string:
		if val != "" {
			return []string{val}
		}
	case map[string]any:
		var out []string
		if s := extractStringOrWrapped(val["code"]); s != "" {
			out = append(out, s)
		} else if s := extractStringOrWrapped(val["value"]); s != "" {
			out = append(out, s)
		}
		if codings, ok := val["coding"].([]any); ok {
			for _, item := range codings {
				if cm, ok := item.(map[string]any); ok {
					if c := extractStringOrWrapped(cm["code"]); c != "" {
						out = append(out, c)
					}
				}
			}
		}
		return out
	}
	return nil
}

func categoryContainsCode(resMap map[string]any, wantCode string) bool {
	cats, ok := resMap["category"].([]any)
	if !ok {
		return false
	}
	for _, item := range cats {
		cc, ok := item.(map[string]any)
		if !ok {
			continue
		}
		for _, code := range extractCodesFromElement(cc) {
			if strings.EqualFold(code, wantCode) {
				return true
			}
		}
	}
	return false
}

func verificationStatusIsEnteredInError(resMap map[string]any) bool {
	vs, ok := resMap["verificationStatus"]
	if !ok || vs == nil {
		return false
	}
	for _, c := range extractCodesFromElement(vs) {
		if strings.EqualFold(c, "entered-in-error") {
			return true
		}
	}
	return false
}

var usCoreProfileSpecs = map[string]usCoreProfileSpec{
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-patient": {
		Slug:           "us-core-patient",
		ResourceType:   "Patient",
		RequiredFields: []string{"identifier", "name", "gender"},
		CustomCheck: func(resType string, resMap map[string]any, outcome *Outcome) {
			if ids, ok := resMap["identifier"].([]any); ok {
				hasSysAndVal := false
				for _, it := range ids {
					if m, ok := it.(map[string]any); ok {
						if extractStringOrWrapped(m["system"]) != "" && extractStringOrWrapped(m["value"]) != "" {
							hasSysAndVal = true
							break
						}
					}
				}
				if !hasSysAndVal {
					outcome.AddError(CodeRequired,
						"US Core profile us-core-patient requires at least one identifier with both system and value",
						"Patient.identifier")
				}
			}
			if names, ok := resMap["name"].([]any); ok {
				hasNamePart := false
				for _, it := range names {
					if m, ok := it.(map[string]any); ok {
						if extractStringOrWrapped(m["family"]) != "" || (m["given"] != nil && !isEmptyValue(m["given"])) {
							hasNamePart = true
							break
						}
					}
				}
				if !hasNamePart {
					outcome.AddError(CodeRequired,
						"US Core profile us-core-patient requires at least one name with family or given",
						"Patient.name")
				}
			}
		},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-vital-signs":                                               vitalSignsSpec("us-core-vital-signs", nil),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-heart-rate":                                                vitalSignsSpec("us-core-heart-rate", nil),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-respiratory-rate":                                          vitalSignsSpec("us-core-respiratory-rate", nil),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-body-temperature":                                          vitalSignsSpec("us-core-body-temperature", nil),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-body-weight":                                               vitalSignsSpec("us-core-body-weight", nil),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-body-height":                                               vitalSignsSpec("us-core-body-height", nil),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-head-circumference":                                        vitalSignsSpec("us-core-head-circumference", nil),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-bmi":                                                       vitalSignsSpec("us-core-bmi", nil),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-pulse-oximetry":                                            vitalSignsSpec("us-core-pulse-oximetry", nil),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-pediatric-weight-for-height":                               vitalSignsSpec("us-core-pediatric-weight-for-height", nil),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-pediatric-bmi-for-age":                                     vitalSignsSpec("us-core-pediatric-bmi-for-age", nil),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-pediatric-head-occipital-frontal-circumference-percentile": vitalSignsSpec("us-core-pediatric-head-occipital-frontal-circumference-percentile", nil),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-head-circumference-percentile":                             vitalSignsSpec("us-core-head-circumference-percentile", nil),
	"http://hl7.org/fhir/us/core/StructureDefinition/pediatric-weight-for-height":                                       vitalSignsSpec("pediatric-weight-for-height", nil),
	"http://hl7.org/fhir/us/core/StructureDefinition/pediatric-bmi-for-age":                                             vitalSignsSpec("pediatric-bmi-for-age", nil),
	"http://hl7.org/fhir/us/core/StructureDefinition/head-occipital-frontal-circumference-percentile":                   vitalSignsSpec("head-occipital-frontal-circumference-percentile", nil),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-blood-pressure":                                            vitalSignsSpec("us-core-blood-pressure", checkBloodPressureComponents),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-average-blood-pressure":                                    vitalSignsSpec("us-core-average-blood-pressure", checkAverageBloodPressureComponents),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-observation-lab": {
		Slug:           "us-core-observation-lab",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "value[x]|dataAbsentReason|hasMember|component"},
		CustomCheck: func(resType string, resMap map[string]any, outcome *Outcome) {
			if _, ok := resMap["category"]; ok && !categoryContainsCode(resMap, "laboratory") {
				outcome.AddError(CodeInvalid,
					"US Core profile us-core-observation-lab requires category code 'laboratory'",
					"Observation.category")
			}
		},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-smokingstatus": {
		Slug:           "us-core-smokingstatus",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject", "valueCodeableConcept"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-care-experience-preference": {
		Slug:           "us-core-care-experience-preference",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject", "effective[x]", "value[x]|dataAbsentReason"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-treatment-intervention-preference": {
		Slug:           "us-core-treatment-intervention-preference",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject", "effective[x]", "value[x]|dataAbsentReason"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-simple-observation": {
		Slug:           "us-core-simple-observation",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-observation-screening-assessment": {
		Slug:           "us-core-observation-screening-assessment",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-observation-clinical-result": {
		Slug:           "us-core-observation-clinical-result",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-observation-sdoh-assessment": {
		Slug:           "us-core-observation-sdoh-assessment",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-observation-occupation": {
		Slug:           "us-core-observation-occupation",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-observation-pregnancyintent": {
		Slug:           "us-core-observation-pregnancyintent",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject", "effective[x]", "value[x]|dataAbsentReason"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-observation-pregnancystatus": {
		Slug:           "us-core-observation-pregnancystatus",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject", "effective[x]", "value[x]|dataAbsentReason"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-observation-sexual-orientation": {
		Slug:           "us-core-observation-sexual-orientation",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject", "value[x]|dataAbsentReason"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-adi-documentreference": {
		Slug:           "us-core-adi-documentreference",
		ResourceType:   "DocumentReference",
		RequiredFields: []string{"status", "type", "category", "subject", "content"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-observation-adi-documentation": {
		Slug:           "us-core-observation-adi-documentation",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "value[x]|dataAbsentReason"},
	},
	// HL7 Subscriptions R5 Backport IG v1.1.0 FHIR R4 profiles
	"http://hl7.org/fhir/uv/subscriptions-backport/StructureDefinition/backport-subscription": {
		Slug:           "backport-subscription",
		ResourceType:   "Subscription",
		RequiredFields: []string{"status", "reason", "criteria", "channel"},
	},
	"http://hl7.org/fhir/uv/subscriptions-backport/StructureDefinition/backport-subscription-status-r4": {
		Slug:           "backport-subscription-status-r4",
		ResourceType:   "Parameters",
		RequiredFields: []string{"parameter"},
	},
	"http://hl7.org/fhir/uv/subscriptions-backport/StructureDefinition/backport-subscription-notification-r4": {
		Slug:           "backport-subscription-notification-r4",
		ResourceType:   "Bundle",
		RequiredFields: []string{"type", "entry"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-condition":                          conditionV311ProfileSpec("us-core-condition"),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-condition-problems-health-concerns": conditionProfileSpec("us-core-condition-problems-health-concerns"),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-condition-encounter-diagnosis":      conditionProfileSpec("us-core-condition-encounter-diagnosis"),
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-encounter": {
		Slug:           "us-core-encounter",
		ResourceType:   "Encounter",
		RequiredFields: []string{"status", "class", "type", "subject"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-medicationrequest": {
		Slug:           "us-core-medicationrequest",
		ResourceType:   "MedicationRequest",
		RequiredFields: []string{"status", "intent", "medication[x]", "subject", "requester"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-allergyintolerance": {
		Slug:           "us-core-allergyintolerance",
		ResourceType:   "AllergyIntolerance",
		RequiredFields: []string{"code", "patient"},
		CustomCheck: func(resType string, resMap map[string]any, outcome *Outcome) {
			if !verificationStatusIsEnteredInError(resMap) && !hasUSCoreRequiredElement(resMap, "clinicalStatus") {
				outcome.AddError(CodeRequired,
					"US Core profile us-core-allergyintolerance requires element \"clinicalStatus\" unless verificationStatus is entered-in-error",
					"AllergyIntolerance.clinicalStatus")
			}
		},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-procedure": {
		Slug:           "us-core-procedure",
		ResourceType:   "Procedure",
		RequiredFields: []string{"status", "code", "subject", "performed[x]"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-diagnosticreport-lab": {
		Slug:           "us-core-diagnosticreport-lab",
		ResourceType:   "DiagnosticReport",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]|issued"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-diagnosticreport-note": {
		Slug:           "us-core-diagnosticreport-note",
		ResourceType:   "DiagnosticReport",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]|issued"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-immunization": {
		Slug:           "us-core-immunization",
		ResourceType:   "Immunization",
		RequiredFields: []string{"status", "vaccineCode", "patient", "occurrence[x]"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-practitioner": {
		Slug:           "us-core-practitioner",
		ResourceType:   "Practitioner",
		RequiredFields: []string{"identifier", "name"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-organization": {
		Slug:           "us-core-organization",
		ResourceType:   "Organization",
		RequiredFields: []string{"active", "name"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-documentreference": {
		Slug:           "us-core-documentreference",
		ResourceType:   "DocumentReference",
		RequiredFields: []string{"status", "type", "category", "subject", "content"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-provenance": {
		Slug:           "us-core-provenance",
		ResourceType:   "Provenance",
		RequiredFields: []string{"target", "recorded", "agent"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-careplan": {
		Slug:           "us-core-careplan",
		ResourceType:   "CarePlan",
		RequiredFields: []string{"status", "intent", "category", "subject"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-careteam": {
		Slug:           "us-core-careteam",
		ResourceType:   "CareTeam",
		RequiredFields: []string{"status", "subject", "participant"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-goal": {
		Slug:           "us-core-goal",
		ResourceType:   "Goal",
		RequiredFields: []string{"lifecycleStatus", "description", "subject"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-servicerequest": {
		Slug:           "us-core-servicerequest",
		ResourceType:   "ServiceRequest",
		RequiredFields: []string{"status", "intent", "code", "subject"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-coverage": {
		Slug:           "us-core-coverage",
		ResourceType:   "Coverage",
		RequiredFields: []string{"status", "beneficiary", "payor"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-questionnaireresponse": {
		Slug:           "us-core-questionnaireresponse",
		ResourceType:   "QuestionnaireResponse",
		RequiredFields: []string{"status", "questionnaire", "subject"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-medicationdispense": {
		Slug:           "us-core-medicationdispense",
		ResourceType:   "MedicationDispense",
		RequiredFields: []string{"status", "medication[x]", "subject"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-medication": {
		Slug:           "us-core-medication",
		ResourceType:   "Medication",
		RequiredFields: []string{"code"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-implantable-device": {
		Slug:           "us-core-implantable-device",
		ResourceType:   "Device",
		RequiredFields: []string{"type", "patient"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-practitionerrole": {
		Slug:           "us-core-practitionerrole",
		ResourceType:   "PractitionerRole",
		RequiredFields: []string{"practitioner|organization|code|specialty"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-relatedperson": {
		Slug:           "us-core-relatedperson",
		ResourceType:   "RelatedPerson",
		RequiredFields: []string{"patient", "relationship", "name"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-specimen": {
		Slug:           "us-core-specimen",
		ResourceType:   "Specimen",
		RequiredFields: []string{"type", "subject"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-location": {
		Slug:           "us-core-location",
		ResourceType:   "Location",
		RequiredFields: []string{"name"},
	},
	// Base FHIR R4 vital-signs profiles (referenced by HL7 IPA v1.0.0 & US Core)
	"http://hl7.org/fhir/StructureDefinition/vitalsigns": vitalSignsSpec("vitalsigns", nil),
	"http://hl7.org/fhir/StructureDefinition/bp":         vitalSignsSpec("bp", checkBloodPressureComponents),
	"http://hl7.org/fhir/StructureDefinition/bodyweight": vitalSignsSpec("bodyweight", nil),
	"http://hl7.org/fhir/StructureDefinition/bodyheight": vitalSignsSpec("bodyheight", nil),
	"http://hl7.org/fhir/StructureDefinition/bodytemp":   vitalSignsSpec("bodytemp", nil),
	"http://hl7.org/fhir/StructureDefinition/heartrate":  vitalSignsSpec("heartrate", nil),
	"http://hl7.org/fhir/StructureDefinition/resprate":   vitalSignsSpec("resprate", nil),
	"http://hl7.org/fhir/StructureDefinition/bmi":        vitalSignsSpec("bmi", nil),
	"http://hl7.org/fhir/StructureDefinition/oxygensat":  vitalSignsSpec("oxygensat", nil),
	"http://hl7.org/fhir/StructureDefinition/headcircum": vitalSignsSpec("headcircum", nil),
	// HL7 International Patient Access (IPA) v1.0.0 profiles
	"http://hl7.org/fhir/uv/ipa/StructureDefinition/ipa-patient": {
		Slug:           "ipa-patient",
		ResourceType:   "Patient",
		RequiredFields: []string{"identifier"},
	},
	"http://hl7.org/fhir/uv/ipa/StructureDefinition/ipa-allergyintolerance": {
		Slug:           "ipa-allergyintolerance",
		ResourceType:   "AllergyIntolerance",
		RequiredFields: []string{"code", "patient"},
	},
	"http://hl7.org/fhir/uv/ipa/StructureDefinition/ipa-condition":         conditionProfileSpec("ipa-condition"),
	"http://hl7.org/fhir/uv/ipa/StructureDefinition/ipa-problem-list-item": conditionProfileSpec("ipa-problem-list-item"),
	"http://hl7.org/fhir/uv/ipa/StructureDefinition/ipa-documentreference": {
		Slug:           "ipa-documentreference",
		ResourceType:   "DocumentReference",
		RequiredFields: []string{"status", "type", "subject", "content"},
	},
	"http://hl7.org/fhir/uv/ipa/StructureDefinition/ipa-immunization": {
		Slug:           "ipa-immunization",
		ResourceType:   "Immunization",
		RequiredFields: []string{"status", "vaccineCode", "patient", "occurrence[x]"},
	},
	"http://hl7.org/fhir/uv/ipa/StructureDefinition/ipa-medication": {
		Slug:           "ipa-medication",
		ResourceType:   "Medication",
		RequiredFields: []string{"code"},
	},
	"http://hl7.org/fhir/uv/ipa/StructureDefinition/ipa-medicationrequest": {
		Slug:           "ipa-medicationrequest",
		ResourceType:   "MedicationRequest",
		RequiredFields: []string{"status", "intent", "medication[x]", "subject"},
	},
	"http://hl7.org/fhir/uv/ipa/StructureDefinition/ipa-medicationstatement": {
		Slug:           "ipa-medicationstatement",
		ResourceType:   "MedicationStatement",
		RequiredFields: []string{"status", "medication[x]", "subject"},
	},
	"http://hl7.org/fhir/uv/ipa/StructureDefinition/ipa-observation": {
		Slug:           "ipa-observation",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject"},
	},
	"http://hl7.org/fhir/uv/ipa/StructureDefinition/ipa-practitioner": {
		Slug:           "ipa-practitioner",
		ResourceType:   "Practitioner",
		RequiredFields: []string{"name"},
	},
	"http://hl7.org/fhir/uv/ipa/StructureDefinition/ipa-practitionerrole": {
		Slug:           "ipa-practitionerrole",
		ResourceType:   "PractitionerRole",
		RequiredFields: []string{"practitioner|organization|code|specialty"},
	},
	// HL7 International Patient Summary (IPS) v1.1.0 profiles
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Bundle-uv-ips": {
		Slug:           "Bundle-uv-ips",
		ResourceType:   "Bundle",
		RequiredFields: []string{"identifier", "type", "timestamp", "entry"},
		CustomCheck: func(resType string, resMap map[string]any, outcome *Outcome) {
			if bType, _ := resMap["type"].(string); bType != "document" {
				outcome.AddError(CodeInvalid, "IPS Bundle-uv-ips requires Bundle.type = 'document'", "Bundle.type")
			}
			entries, _ := resMap["entry"].([]any)
			if len(entries) == 0 {
				outcome.AddError(CodeRequired, "IPS Bundle-uv-ips requires Composition as first entry", "Bundle.entry")
				return
			}
			firstEntry, _ := entries[0].(map[string]any)
			firstRes, _ := firstEntry["resource"].(map[string]any)
			if rt, _ := firstRes["resourceType"].(string); rt != "Composition" {
				outcome.AddError(CodeInvalid, "IPS Bundle-uv-ips first entry must be a Composition resource", "Bundle.entry[0].resource")
			}
		},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Composition-uv-ips": {
		Slug:           "Composition-uv-ips",
		ResourceType:   "Composition",
		RequiredFields: []string{"status", "type", "subject", "date", "author", "title", "section"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Patient-uv-ips": {
		Slug:           "Patient-uv-ips",
		ResourceType:   "Patient",
		RequiredFields: []string{"name", "birthDate"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/AllergyIntolerance-uv-ips": {
		Slug:           "AllergyIntolerance-uv-ips",
		ResourceType:   "AllergyIntolerance",
		RequiredFields: []string{"patient"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Condition-uv-ips": {
		Slug:           "Condition-uv-ips",
		ResourceType:   "Condition",
		RequiredFields: []string{"clinicalStatus", "code", "subject"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/MedicationStatement-uv-ips": {
		Slug:           "MedicationStatement-uv-ips",
		ResourceType:   "MedicationStatement",
		RequiredFields: []string{"status", "medication[x]", "subject", "effective[x]"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/MedicationRequest-uv-ips": {
		Slug:           "MedicationRequest-uv-ips",
		ResourceType:   "MedicationRequest",
		RequiredFields: []string{"status", "intent", "medication[x]", "subject"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Medication-uv-ips": {
		Slug:           "Medication-uv-ips",
		ResourceType:   "Medication",
		RequiredFields: []string{"code"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Immunization-uv-ips": {
		Slug:           "Immunization-uv-ips",
		ResourceType:   "Immunization",
		RequiredFields: []string{"status", "vaccineCode", "patient", "occurrence[x]"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Procedure-uv-ips": {
		Slug:           "Procedure-uv-ips",
		ResourceType:   "Procedure",
		RequiredFields: []string{"status", "code", "subject", "performed[x]"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/DiagnosticReport-uv-ips": {
		Slug:           "DiagnosticReport-uv-ips",
		ResourceType:   "DiagnosticReport",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Device-uv-ips": {
		Slug:           "Device-uv-ips",
		ResourceType:   "Device",
		RequiredFields: []string{"type"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Device-observer-uv-ips": {
		Slug:           "Device-observer-uv-ips",
		ResourceType:   "Device",
		RequiredFields: []string{"type"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/DeviceUseStatement-uv-ips": {
		Slug:           "DeviceUseStatement-uv-ips",
		ResourceType:   "DeviceUseStatement",
		RequiredFields: []string{"status", "subject", "device"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/ImagingStudy-uv-ips": {
		Slug:           "ImagingStudy-uv-ips",
		ResourceType:   "ImagingStudy",
		RequiredFields: []string{"status", "subject"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Media-observation-uv-ips": {
		Slug:           "Media-observation-uv-ips",
		ResourceType:   "Media",
		RequiredFields: []string{"status", "subject", "content"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Observation-alcoholuse-uv-ips": {
		Slug:           "Observation-alcoholuse-uv-ips",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject", "effective[x]"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Observation-pregnancy-edd-uv-ips": {
		Slug:           "Observation-pregnancy-edd-uv-ips",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject", "effective[x]"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Observation-pregnancy-outcome-uv-ips": {
		Slug:           "Observation-pregnancy-outcome-uv-ips",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject", "effective[x]"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Observation-pregnancy-status-uv-ips": {
		Slug:           "Observation-pregnancy-status-uv-ips",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject", "effective[x]"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Observation-tobaccouse-uv-ips": {
		Slug:           "Observation-tobaccouse-uv-ips",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject", "effective[x]"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Observation-results-uv-ips": {
		Slug:           "Observation-results-uv-ips",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Observation-results-laboratory-uv-ips": {
		Slug:           "Observation-results-laboratory-uv-ips",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Observation-results-pathology-uv-ips": {
		Slug:           "Observation-results-pathology-uv-ips",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Observation-results-radiology-uv-ips": {
		Slug:           "Observation-results-radiology-uv-ips",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Organization-uv-ips": {
		Slug:           "Organization-uv-ips",
		ResourceType:   "Organization",
		RequiredFields: []string{"name"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Practitioner-uv-ips": {
		Slug:           "Practitioner-uv-ips",
		ResourceType:   "Practitioner",
		RequiredFields: []string{"name"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/PractitionerRole-uv-ips": {
		Slug:           "PractitionerRole-uv-ips",
		ResourceType:   "PractitionerRole",
		RequiredFields: []string{"practitioner|organization"},
	},
	"http://hl7.org/fhir/uv/ips/StructureDefinition/Specimen-uv-ips": {
		Slug:           "Specimen-uv-ips",
		ResourceType:   "Specimen",
		RequiredFields: []string{"type", "subject"},
	},
	// HL7 Da Vinci PDex Plan-Net v1.1.0 profiles
	"http://hl7.org/fhir/us/davinci-pdex-plan-net/StructureDefinition/plannet-Endpoint": {
		Slug:           "plannet-Endpoint",
		ResourceType:   "Endpoint",
		RequiredFields: []string{"status", "connectionType", "payloadType", "address"},
	},
	"http://hl7.org/fhir/us/davinci-pdex-plan-net/StructureDefinition/plannet-HealthcareService": {
		Slug:           "plannet-HealthcareService",
		ResourceType:   "HealthcareService",
		RequiredFields: []string{"active", "category"},
	},
	"http://hl7.org/fhir/us/davinci-pdex-plan-net/StructureDefinition/plannet-InsurancePlan": {
		Slug:           "plannet-InsurancePlan",
		ResourceType:   "InsurancePlan",
		RequiredFields: []string{"status", "type", "ownedBy"},
	},
	"http://hl7.org/fhir/us/davinci-pdex-plan-net/StructureDefinition/plannet-Location": {
		Slug:           "plannet-Location",
		ResourceType:   "Location",
		RequiredFields: []string{"status", "name"},
	},
	"http://hl7.org/fhir/us/davinci-pdex-plan-net/StructureDefinition/plannet-Network": {
		Slug:           "plannet-Network",
		ResourceType:   "Organization",
		RequiredFields: []string{"active", "type", "name"},
	},
	"http://hl7.org/fhir/us/davinci-pdex-plan-net/StructureDefinition/plannet-Organization": {
		Slug:           "plannet-Organization",
		ResourceType:   "Organization",
		RequiredFields: []string{"active", "name"},
	},
	"http://hl7.org/fhir/us/davinci-pdex-plan-net/StructureDefinition/plannet-OrganizationAffiliation": {
		Slug:           "plannet-OrganizationAffiliation",
		ResourceType:   "OrganizationAffiliation",
		RequiredFields: []string{"active"},
	},
	"http://hl7.org/fhir/us/davinci-pdex-plan-net/StructureDefinition/plannet-Practitioner": {
		Slug:           "plannet-Practitioner",
		ResourceType:   "Practitioner",
		RequiredFields: []string{"active", "name"},
	},
	"http://hl7.org/fhir/us/davinci-pdex-plan-net/StructureDefinition/plannet-PractitionerRole": {
		Slug:           "plannet-PractitionerRole",
		ResourceType:   "PractitionerRole",
		RequiredFields: []string{"active"},
	},
	// HL7 Da Vinci PDex US Drug Formulary v2.0.1 profiles
	"http://hl7.org/fhir/us/davinci-drug-formulary/StructureDefinition/usdf-PayerInsurancePlan": {
		Slug:           "usdf-PayerInsurancePlan",
		ResourceType:   "InsurancePlan",
		RequiredFields: []string{"identifier", "status", "type", "coverage", "plan"},
	},
	"http://hl7.org/fhir/us/davinci-drug-formulary/StructureDefinition/usdf-Formulary": {
		Slug:           "usdf-Formulary",
		ResourceType:   "InsurancePlan",
		RequiredFields: []string{"identifier", "status", "type"},
	},
	"http://hl7.org/fhir/us/davinci-drug-formulary/StructureDefinition/usdf-FormularyItem": {
		Slug:           "usdf-FormularyItem",
		ResourceType:   "Basic",
		RequiredFields: []string{"code", "subject", "extension"},
	},
	"http://hl7.org/fhir/us/davinci-drug-formulary/StructureDefinition/usdf-FormularyDrug": {
		Slug:           "usdf-FormularyDrug",
		ResourceType:   "MedicationKnowledge",
		RequiredFields: []string{"code", "status"},
	},
	"http://hl7.org/fhir/us/davinci-drug-formulary/StructureDefinition/usdf-InsurancePlanLocation": {
		Slug:           "usdf-InsurancePlanLocation",
		ResourceType:   "Location",
		RequiredFields: []string{"address|extension"},
	},
	// HL7 CARIN IG for Blue Button (C4BB) v2.0.0 profiles
	"http://hl7.org/fhir/us/carin-bb/StructureDefinition/C4BB-Patient": {
		Slug:           "C4BB-Patient",
		ResourceType:   "Patient",
		RequiredFields: []string{"identifier", "name", "gender"},
	},
	"http://hl7.org/fhir/us/carin-bb/StructureDefinition/C4BB-Coverage": {
		Slug:           "C4BB-Coverage",
		ResourceType:   "Coverage",
		RequiredFields: []string{"status", "subscriberId", "beneficiary", "relationship", "payor"},
	},
	"http://hl7.org/fhir/us/carin-bb/StructureDefinition/C4BB-Organization": {
		Slug:           "C4BB-Organization",
		ResourceType:   "Organization",
		RequiredFields: []string{"active", "name"},
	},
	"http://hl7.org/fhir/us/carin-bb/StructureDefinition/C4BB-Practitioner": {
		Slug:           "C4BB-Practitioner",
		ResourceType:   "Practitioner",
		RequiredFields: []string{"identifier", "name"},
	},
	"http://hl7.org/fhir/us/carin-bb/StructureDefinition/C4BB-RelatedPerson": {
		Slug:           "C4BB-RelatedPerson",
		ResourceType:   "RelatedPerson",
		RequiredFields: []string{"active", "patient", "relationship", "name"},
	},
	"http://hl7.org/fhir/us/carin-bb/StructureDefinition/C4BB-ExplanationOfBenefit":                           c4bbEOBProfileSpec("C4BB-ExplanationOfBenefit", "", ""),
	"http://hl7.org/fhir/us/carin-bb/StructureDefinition/C4BB-ExplanationOfBenefit-Inpatient-Institutional":   c4bbEOBProfileSpec("C4BB-ExplanationOfBenefit-Inpatient-Institutional", "institutional", "inpatient"),
	"http://hl7.org/fhir/us/carin-bb/StructureDefinition/C4BB-ExplanationOfBenefit-Outpatient-Institutional":  c4bbEOBProfileSpec("C4BB-ExplanationOfBenefit-Outpatient-Institutional", "institutional", "outpatient"),
	"http://hl7.org/fhir/us/carin-bb/StructureDefinition/C4BB-ExplanationOfBenefit-Oral":                      c4bbEOBProfileSpec("C4BB-ExplanationOfBenefit-Oral", "oral", ""),
	"http://hl7.org/fhir/us/carin-bb/StructureDefinition/C4BB-ExplanationOfBenefit-Pharmacy":                  c4bbEOBProfileSpec("C4BB-ExplanationOfBenefit-Pharmacy", "pharmacy", ""),
	"http://hl7.org/fhir/us/carin-bb/StructureDefinition/C4BB-ExplanationOfBenefit-Professional-NonClinician": c4bbEOBProfileSpec("C4BB-ExplanationOfBenefit-Professional-NonClinician", "professional", ""),
	// HL7 Da Vinci HRex v1.0.0 & Payer Data Exchange (PDex) v2.0.0 profiles
	"http://hl7.org/fhir/us/davinci-hrex/StructureDefinition/hrex-parameters-member-match-in": {
		Slug:           "hrex-parameters-member-match-in",
		ResourceType:   "Parameters",
		RequiredFields: []string{"parameter"},
		CustomCheck: func(resType string, resMap map[string]any, outcome *Outcome) {
			params, _ := resMap["parameter"].([]any)
			hasMP := false
			hasCTM := false
			for _, rawP := range params {
				if pm, ok := rawP.(map[string]any); ok {
					switch extractStringOrWrapped(pm["name"]) {
					case "MemberPatient":
						hasMP = true
					case "CoverageToMatch":
						hasCTM = true
					}
				}
			}
			if !hasMP || !hasCTM {
				outcome.AddError(CodeRequired, "HRex hrex-parameters-member-match-in requires MemberPatient and CoverageToMatch parameters", "Parameters.parameter")
			}
		},
	},
	"http://hl7.org/fhir/us/davinci-hrex/StructureDefinition/hrex-parameters-member-match-out": {
		Slug:           "hrex-parameters-member-match-out",
		ResourceType:   "Parameters",
		RequiredFields: []string{"parameter"},
		CustomCheck: func(resType string, resMap map[string]any, outcome *Outcome) {
			params, _ := resMap["parameter"].([]any)
			if len(params) != 1 {
				outcome.AddError(CodeInvalid, "HRex hrex-parameters-member-match-out requires exactly 1 MemberIdentifier parameter", "Parameters.parameter")
				return
			}
			pm, _ := params[0].(map[string]any)
			if extractStringOrWrapped(pm["name"]) != "MemberIdentifier" || pm["valueIdentifier"] == nil {
				outcome.AddError(CodeRequired, "HRex hrex-parameters-member-match-out parameter must be MemberIdentifier with valueIdentifier", "Parameters.parameter[0]")
			}
		},
	},
	"http://hl7.org/fhir/us/davinci-hrex/StructureDefinition/hrex-coverage": {
		Slug:           "hrex-coverage",
		ResourceType:   "Coverage",
		RequiredFields: []string{"status", "beneficiary", "payor"},
	},
	"http://hl7.org/fhir/us/davinci-hrex/StructureDefinition/hrex-consent": {
		Slug:           "hrex-consent",
		ResourceType:   "Consent",
		RequiredFields: []string{"status", "scope", "category", "patient", "provision"},
	},
	"http://hl7.org/fhir/us/davinci-pdex/StructureDefinition/pdex-consent": {
		Slug:           "pdex-consent",
		ResourceType:   "Consent",
		RequiredFields: []string{"status", "scope", "category", "patient", "provision"},
	},
	"http://hl7.org/fhir/us/davinci-pdex/StructureDefinition/pdex-priorauthorization": {
		Slug:           "pdex-priorauthorization",
		ResourceType:   "ExplanationOfBenefit",
		RequiredFields: []string{"status", "type", "use", "patient", "created", "insurer", "provider", "outcome", "insurance", "item"},
		CustomCheck: func(resType string, resMap map[string]any, outcome *Outcome) {
			if use := extractStringOrWrapped(resMap["use"]); use != "" && use != "preauthorization" {
				outcome.AddError(CodeInvalid, "PDex pdex-priorauthorization requires ExplanationOfBenefit.use = 'preauthorization'", "ExplanationOfBenefit.use")
			}
		},
	},
	"http://hl7.org/fhir/us/davinci-pdex/StructureDefinition/pdex-device": {
		Slug:           "pdex-device",
		ResourceType:   "Device",
		RequiredFields: []string{"type", "patient"},
	},
	"http://hl7.org/fhir/us/davinci-pdex/StructureDefinition/pdex-medicationdispense": {
		Slug:           "pdex-medicationdispense",
		ResourceType:   "MedicationDispense",
		RequiredFields: []string{"status", "medication[x]", "subject"},
	},
	"http://hl7.org/fhir/us/davinci-pdex/StructureDefinition/pdex-provenance": {
		Slug:           "pdex-provenance",
		ResourceType:   "Provenance",
		RequiredFields: []string{"target", "recorded", "agent"},
	},
	// HL7 Da Vinci Prior Authorization Support (PAS) v2.0.1 / v2.2.1 profiles
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-subscription": {
		Slug:           "profile-subscription",
		ResourceType:   "Subscription",
		RequiredFields: []string{"status", "reason", "criteria", "channel"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-pas-request-bundle":          pasBundleProfileSpec("profile-pas-request-bundle", true),
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-pas-response-bundle":         pasBundleProfileSpec("profile-pas-response-bundle", false),
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-pas-inquiry-request-bundle":  pasBundleProfileSpec("profile-pas-inquiry-request-bundle", true),
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-pas-inquiry-response-bundle": pasBundleProfileSpec("profile-pas-inquiry-response-bundle", false),
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-claim": {
		Slug:           "profile-claim",
		ResourceType:   "Claim",
		RequiredFields: []string{"identifier", "status", "type", "use", "patient", "created", "insurer", "provider", "priority", "insurance", "item"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-claim-update": {
		Slug:           "profile-claim-update",
		ResourceType:   "Claim",
		RequiredFields: []string{"identifier", "status", "type", "use", "patient", "created", "insurer", "provider", "priority", "insurance"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-claim-inquiry": {
		Slug:           "profile-claim-inquiry",
		ResourceType:   "Claim",
		RequiredFields: []string{"status", "type", "use", "patient", "created", "insurer", "provider", "priority", "insurance"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-claimresponse": {
		Slug:           "profile-claimresponse",
		ResourceType:   "ClaimResponse",
		RequiredFields: []string{"identifier", "status", "type", "use", "patient", "created", "insurer", "outcome"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-claiminquiryresponse": {
		Slug:           "profile-claiminquiryresponse",
		ResourceType:   "ClaimResponse",
		RequiredFields: []string{"identifier", "status", "type", "use", "patient", "created", "insurer", "outcome"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-communicationrequest": {
		Slug:           "profile-communicationrequest",
		ResourceType:   "CommunicationRequest",
		RequiredFields: []string{"status", "category", "payload"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-task": {
		Slug:           "profile-task",
		ResourceType:   "Task",
		RequiredFields: []string{"status", "intent", "code"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-insurer": {
		Slug:           "profile-insurer",
		ResourceType:   "Organization",
		RequiredFields: []string{"identifier", "active", "type", "name"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-requestor": {
		Slug:           "profile-requestor",
		ResourceType:   "Organization",
		RequiredFields: []string{"identifier", "active", "type", "name"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-beneficiary": {
		Slug:           "profile-beneficiary",
		ResourceType:   "Patient",
		RequiredFields: []string{"identifier", "name"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-subscriber": {
		Slug:           "profile-subscriber",
		ResourceType:   "Patient",
		RequiredFields: []string{"identifier", "name"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-coverage": {
		Slug:           "profile-coverage",
		ResourceType:   "Coverage",
		RequiredFields: []string{"status", "beneficiary", "payor"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-encounter": {
		Slug:           "profile-encounter",
		ResourceType:   "Encounter",
		RequiredFields: []string{"status", "class", "subject"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-practitioner": {
		Slug:           "profile-practitioner",
		ResourceType:   "Practitioner",
		RequiredFields: []string{"identifier", "name"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-practitionerrole": {
		Slug:           "profile-practitionerrole",
		ResourceType:   "PractitionerRole",
		RequiredFields: []string{"practitioner|organization|code|specialty"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-location": {
		Slug:           "profile-location",
		ResourceType:   "Location",
		RequiredFields: []string{"name|address"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-servicerequest": {
		Slug:           "profile-servicerequest",
		ResourceType:   "ServiceRequest",
		RequiredFields: []string{"status", "intent", "code", "subject"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-devicerequest": {
		Slug:           "profile-devicerequest",
		ResourceType:   "DeviceRequest",
		RequiredFields: []string{"status", "intent", "subject"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-medicationrequest": {
		Slug:           "profile-medicationrequest",
		ResourceType:   "MedicationRequest",
		RequiredFields: []string{"status", "intent", "medication[x]", "subject"},
	},
	"http://hl7.org/fhir/us/davinci-pas/StructureDefinition/profile-nutritionorder": {
		Slug:           "profile-nutritionorder",
		ResourceType:   "NutritionOrder",
		RequiredFields: []string{"status", "intent", "patient", "dateTime"},
	},
	// HL7 Da Vinci HRex v1.1.0 / v1.2.0 additional profiles
	"http://hl7.org/fhir/us/davinci-hrex/StructureDefinition/hrex-practitioner": {
		Slug:           "hrex-practitioner",
		ResourceType:   "Practitioner",
		RequiredFields: []string{"identifier", "name"},
	},
	"http://hl7.org/fhir/us/davinci-hrex/StructureDefinition/hrex-practitionerrole": {
		Slug:           "hrex-practitionerrole",
		ResourceType:   "PractitionerRole",
		RequiredFields: []string{"practitioner|organization|code|specialty"},
	},
	"http://hl7.org/fhir/us/davinci-hrex/StructureDefinition/hrex-organization": {
		Slug:           "hrex-organization",
		ResourceType:   "Organization",
		RequiredFields: []string{"active", "name"},
	},
	"http://hl7.org/fhir/us/davinci-hrex/StructureDefinition/hrex-patient-demographics": {
		Slug:           "hrex-patient-demographics",
		ResourceType:   "Patient",
		RequiredFields: []string{"name"},
	},
	"http://hl7.org/fhir/us/davinci-hrex/StructureDefinition/hrex-task-data-request": {
		Slug:           "hrex-task-data-request",
		ResourceType:   "Task",
		RequiredFields: []string{"status", "intent", "code"},
	},
	// HL7 Da Vinci Coverage Requirements Discovery (CRD) v2.0.1 / v2.2.1 profiles
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-appointment": {
		Slug:           "crd-profile-appointment",
		ResourceType:   "Appointment",
		RequiredFields: []string{"status", "participant"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-appointment-no-order": {
		Slug:           "crd-profile-appointment-no-order",
		ResourceType:   "Appointment",
		RequiredFields: []string{"status", "participant"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-appointment-with-order": {
		Slug:           "crd-profile-appointment-with-order",
		ResourceType:   "Appointment",
		RequiredFields: []string{"status", "basedOn", "participant"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-communicationrequest": {
		Slug:           "crd-profile-communicationrequest",
		ResourceType:   "CommunicationRequest",
		RequiredFields: []string{"status", "payload"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-coverage": {
		Slug:           "crd-profile-coverage",
		ResourceType:   "Coverage",
		RequiredFields: []string{"status", "beneficiary", "payor"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-device": {
		Slug:           "crd-profile-device",
		ResourceType:   "Device",
		RequiredFields: []string{"type"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-devicerequest": {
		Slug:           "crd-profile-devicerequest",
		ResourceType:   "DeviceRequest",
		RequiredFields: []string{"status", "intent", "code[x]", "subject"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-encounter": {
		Slug:           "crd-profile-encounter",
		ResourceType:   "Encounter",
		RequiredFields: []string{"status", "class", "subject"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-location": {
		Slug:           "crd-profile-location",
		ResourceType:   "Location",
		RequiredFields: []string{"status|name|address"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-medication": {
		Slug:           "crd-profile-medication",
		ResourceType:   "Medication",
		RequiredFields: []string{"code"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-medicationrequest": {
		Slug:           "crd-profile-medicationrequest",
		ResourceType:   "MedicationRequest",
		RequiredFields: []string{"status", "intent", "medication[x]", "subject"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-nutritionorder": {
		Slug:           "crd-profile-nutritionorder",
		ResourceType:   "NutritionOrder",
		RequiredFields: []string{"status", "intent", "patient", "dateTime"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-organization": {
		Slug:           "crd-profile-organization",
		ResourceType:   "Organization",
		RequiredFields: []string{"active", "name"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-patient": {
		Slug:           "crd-profile-patient",
		ResourceType:   "Patient",
		RequiredFields: []string{"identifier", "name"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-practitioner": {
		Slug:           "crd-profile-practitioner",
		ResourceType:   "Practitioner",
		RequiredFields: []string{"identifier", "name"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-practitionerrole": {
		Slug:           "crd-profile-practitionerrole",
		ResourceType:   "PractitionerRole",
		RequiredFields: []string{"practitioner|organization|code|specialty"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-servicerequest": {
		Slug:           "crd-profile-servicerequest",
		ResourceType:   "ServiceRequest",
		RequiredFields: []string{"status", "intent", "code", "subject"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-task": {
		Slug:           "crd-profile-task",
		ResourceType:   "Task",
		RequiredFields: []string{"status", "intent", "code"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-taskdispatch": {
		Slug:           "crd-profile-taskdispatch",
		ResourceType:   "Task",
		RequiredFields: []string{"status", "intent", "code"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-taskquestionnaire": {
		Slug:           "crd-profile-taskquestionnaire",
		ResourceType:   "Task",
		RequiredFields: []string{"status", "intent", "code"},
	},
	"http://hl7.org/fhir/us/davinci-crd/StructureDefinition/profile-visionprescription": {
		Slug:           "crd-profile-visionprescription",
		ResourceType:   "VisionPrescription",
		RequiredFields: []string{"status", "created", "patient", "dateWritten", "prescriber", "lensSpecification"},
	},
	// HL7 Da Vinci Documentation Templates and Rules (DTR) v2.0.1 / v2.2.0 & HL7 SDC profiles
	"http://hl7.org/fhir/us/davinci-dtr/StructureDefinition/dtr-qpackage-input-parameters": {
		Slug:           "dtr-qpackage-input-parameters",
		ResourceType:   "Parameters",
		RequiredFields: []string{"parameter"},
	},
	"http://hl7.org/fhir/us/davinci-dtr/StructureDefinition/dtr-qpackage-output-parameters": {
		Slug:           "dtr-qpackage-output-parameters",
		ResourceType:   "Parameters",
		RequiredFields: []string{"parameter"},
	},
	"http://hl7.org/fhir/us/davinci-dtr/StructureDefinition/DTR-QPackageBundle": {
		Slug:           "DTR-QPackageBundle",
		ResourceType:   "Bundle",
		RequiredFields: []string{"type", "timestamp", "entry"},
	},
	"http://hl7.org/fhir/us/davinci-dtr/StructureDefinition/dtr-qpackage-bundle": {
		Slug:           "dtr-qpackage-bundle",
		ResourceType:   "Bundle",
		RequiredFields: []string{"type", "timestamp", "entry"},
	},
	"http://hl7.org/fhir/us/davinci-dtr/StructureDefinition/dtr-base-questionnaire": {
		Slug:           "dtr-base-questionnaire",
		ResourceType:   "Questionnaire",
		RequiredFields: []string{"url", "version", "title", "status", "subjectType"},
	},
	"http://hl7.org/fhir/us/davinci-dtr/StructureDefinition/dtr-std-questionnaire": {
		Slug:           "dtr-std-questionnaire",
		ResourceType:   "Questionnaire",
		RequiredFields: []string{"url", "version", "title", "status", "subjectType", "item"},
	},
	"http://hl7.org/fhir/us/davinci-dtr/StructureDefinition/dtr-questionnaire-adapt": {
		Slug:           "dtr-questionnaire-adapt",
		ResourceType:   "Questionnaire",
		RequiredFields: []string{"url", "status"},
	},
	"http://hl7.org/fhir/us/davinci-dtr/StructureDefinition/dtr-questionnaire-adapt-search": {
		Slug:           "dtr-questionnaire-adapt-search",
		ResourceType:   "Questionnaire",
		RequiredFields: []string{"url", "version", "title", "status", "subjectType"},
	},
	"http://hl7.org/fhir/us/davinci-dtr/StructureDefinition/dtr-questionnaireresponse": {
		Slug:           "dtr-questionnaireresponse",
		ResourceType:   "QuestionnaireResponse",
		RequiredFields: []string{"questionnaire", "status", "subject"},
	},
	"http://hl7.org/fhir/us/davinci-dtr/StructureDefinition/dtr-questionnaireresponse-adapt": {
		Slug:           "dtr-questionnaireresponse-adapt",
		ResourceType:   "QuestionnaireResponse",
		RequiredFields: []string{"questionnaire", "status", "subject"},
	},
	"http://hl7.org/fhir/us/davinci-dtr/StructureDefinition/dtr-next-question-input-parameters": {
		Slug:           "dtr-next-question-input-parameters",
		ResourceType:   "Parameters",
		RequiredFields: []string{"parameter"},
	},
	"http://hl7.org/fhir/us/davinci-dtr/StructureDefinition/dtr-next-question-output-parameters": {
		Slug:           "dtr-next-question-output-parameters",
		ResourceType:   "Parameters",
		RequiredFields: []string{"parameter"},
	},
	"http://hl7.org/fhir/us/davinci-dtr/StructureDefinition/dtr-log-errors-input-parameters": {
		Slug:           "dtr-log-errors-input-parameters",
		ResourceType:   "Parameters",
		RequiredFields: []string{"parameter"},
	},
	"http://hl7.org/fhir/uv/sdc/StructureDefinition/sdc-questionnaire": {
		Slug:           "sdc-questionnaire",
		ResourceType:   "Questionnaire",
		RequiredFields: []string{"status"},
	},
	"http://hl7.org/fhir/uv/sdc/StructureDefinition/sdc-questionnaire-adapt": {
		Slug:           "sdc-questionnaire-adapt",
		ResourceType:   "Questionnaire",
		RequiredFields: []string{"status"},
	},
	"http://hl7.org/fhir/uv/sdc/StructureDefinition/sdc-questionnaire-adapt-srch": {
		Slug:           "sdc-questionnaire-adapt-srch",
		ResourceType:   "Questionnaire",
		RequiredFields: []string{"status"},
	},
	"http://hl7.org/fhir/uv/sdc/StructureDefinition/sdc-questionnaire-populate-exp": {
		Slug:           "sdc-questionnaire-populate-exp",
		ResourceType:   "Questionnaire",
		RequiredFields: []string{"status"},
	},
	"http://hl7.org/fhir/uv/sdc/StructureDefinition/sdc-questionnaireresponse": {
		Slug:           "sdc-questionnaireresponse",
		ResourceType:   "QuestionnaireResponse",
		RequiredFields: []string{"status"},
	},
	"http://hl7.org/fhir/uv/sdc/StructureDefinition/sdc-questionnaireresponse-adapt": {
		Slug:           "sdc-questionnaireresponse-adapt",
		ResourceType:   "QuestionnaireResponse",
		RequiredFields: []string{"questionnaire", "status"},
	},
	"http://hl7.org/fhir/uv/sdc/StructureDefinition/parameters-questionnaire-next-question-in": {
		Slug:           "parameters-questionnaire-next-question-in",
		ResourceType:   "Parameters",
		RequiredFields: []string{"parameter"},
	},
	"http://hl7.org/fhir/uv/sdc/StructureDefinition/parameters-questionnaire-next-question-out": {
		Slug:           "parameters-questionnaire-next-question-out",
		ResourceType:   "Parameters",
		RequiredFields: []string{"parameter"},
	},
	// US Core v5.0.1 & v9.0.0 additional profile URLs
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-observation-social-history": {
		Slug:           "us-core-observation-social-history",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-observation-imaging": {
		Slug:           "us-core-observation-imaging",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-observation-clinical-test": {
		Slug:           "us-core-observation-clinical-test",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-device": {
		Slug:           "us-core-device",
		ResourceType:   "Device",
		RequiredFields: []string{"type", "patient"},
	},
	"http://hl7.org/fhir/us/core/StructureDefinition/us-core-familymemberhistory": {
		Slug:           "us-core-familymemberhistory",
		ResourceType:   "FamilyMemberHistory",
		RequiredFields: []string{"status", "patient", "relationship"},
	},
	// SMART Scheduling Links IG profiles
	"http://fhir-registry.smarthealthit.org/StructureDefinition/vaccine-location": {
		Slug:           "vaccine-location",
		ResourceType:   "Location",
		RequiredFields: []string{"name", "telecom", "address"},
	},
	"http://fhir-registry.smarthealthit.org/StructureDefinition/vaccine-schedule": {
		Slug:           "vaccine-schedule",
		ResourceType:   "Schedule",
		RequiredFields: []string{"actor", "serviceType"},
	},
	"http://fhir-registry.smarthealthit.org/StructureDefinition/vaccine-slot": {
		Slug:           "vaccine-slot",
		ResourceType:   "Slot",
		RequiredFields: []string{"schedule", "status", "start", "end"},
	},
	// SMART Health Cards: Vaccination & Testing IG profiles
	"http://hl7.org/fhir/uv/smarthealthcards-vaccination/StructureDefinition/vaccination-credential-bundle": {
		Slug:           "vaccination-credential-bundle",
		ResourceType:   "Bundle",
		RequiredFields: []string{"type", "entry"},
	},
	"http://hl7.org/fhir/uv/smarthealthcards-vaccination/StructureDefinition/vaccination-credential-bundle-dm": {
		Slug:           "vaccination-credential-bundle-dm",
		ResourceType:   "Bundle",
		RequiredFields: []string{"type", "entry"},
	},
	"http://hl7.org/fhir/uv/smarthealthcards-vaccination/StructureDefinition/covid19-laboratory-bundle": {
		Slug:           "covid19-laboratory-bundle",
		ResourceType:   "Bundle",
		RequiredFields: []string{"type", "entry"},
	},
	"http://hl7.org/fhir/uv/smarthealthcards-vaccination/StructureDefinition/covid19-laboratory-bundle-dm": {
		Slug:           "covid19-laboratory-bundle-dm",
		ResourceType:   "Bundle",
		RequiredFields: []string{"type", "entry"},
	},
	// HRSA Uniform Data System (UDS+) IG v2.0.0 profiles
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-import-manifest": {
		Slug:           "uds-plus-import-manifest",
		ResourceType:   "Parameters",
		RequiredFields: []string{"parameter"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/de-identified-uds-plus-patient": {
		Slug:           "de-identified-uds-plus-patient",
		ResourceType:   "Patient",
		RequiredFields: []string{"gender"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/de-identified-uds-plus-relatedperson": {
		Slug:           "de-identified-uds-plus-relatedperson",
		ResourceType:   "RelatedPerson",
		RequiredFields: []string{"patient", "relationship"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-coverage": {
		Slug:           "uds-plus-coverage",
		ResourceType:   "Coverage",
		RequiredFields: []string{"status", "type", "beneficiary", "payor"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-diagnosis": {
		Slug:           "uds-plus-diagnosis",
		ResourceType:   "Condition",
		RequiredFields: []string{"code", "subject"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-encounter": {
		Slug:           "uds-plus-encounter",
		ResourceType:   "Encounter",
		RequiredFields: []string{"status", "class", "type", "subject"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-procedure": {
		Slug:           "uds-plus-procedure",
		ResourceType:   "Procedure",
		RequiredFields: []string{"status", "code", "subject"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-immunization": {
		Slug:           "uds-plus-immunization",
		ResourceType:   "Immunization",
		RequiredFields: []string{"status", "vaccineCode", "patient", "occurrence[x]"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-location": {
		Slug:           "uds-plus-location",
		ResourceType:   "Location",
		RequiredFields: []string{"name"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-allergyintolerance": {
		Slug:           "uds-plus-allergyintolerance",
		ResourceType:   "AllergyIntolerance",
		RequiredFields: []string{"code", "patient"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-adverseevent": {
		Slug:           "uds-plus-adverseevent",
		ResourceType:   "AdverseEvent",
		RequiredFields: []string{"actuality", "subject"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/de-identified-uds-plus-income-observation": {
		Slug:           "de-identified-uds-plus-income-observation",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-lab-observation": {
		Slug:           "uds-plus-lab-observation",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-clinical-result-observation": {
		Slug:           "uds-plus-clinical-result-observation",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-observation": {
		Slug:           "uds-plus-observation",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-medicationrequest": {
		Slug:           "uds-plus-medicationrequest",
		ResourceType:   "MedicationRequest",
		RequiredFields: []string{"status", "intent", "medication[x]", "subject"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-medicationstatement": {
		Slug:           "uds-plus-medicationstatement",
		ResourceType:   "MedicationStatement",
		RequiredFields: []string{"status", "medication[x]", "subject"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-servicerequest": {
		Slug:           "uds-plus-servicerequest",
		ResourceType:   "ServiceRequest",
		RequiredFields: []string{"status", "intent", "code", "subject"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-deidentify-operation-data-urls-parameter": {
		Slug:           "uds-plus-deidentify-operation-data-urls-parameter",
		ResourceType:   "Parameters",
		RequiredFields: []string{"parameter"},
	},
	"http://fhir.org/guides/hrsa/uds-plus/StructureDefinition/uds-plus-patient-reporting-parameters": {
		Slug:           "uds-plus-patient-reporting-parameters",
		ResourceType:   "Parameters",
		RequiredFields: []string{"parameter"},
	},
	// HL7 mCODE v3.0.0, Central Cancer Registry Reporting (CCRR) v1.0.0, ODH & US PH Library profiles
	"http://hl7.org/fhir/us/mcode/StructureDefinition/mcode-cancer-patient": {
		Slug:           "mcode-cancer-patient",
		ResourceType:   "Patient",
		RequiredFields: []string{"identifier", "name"},
	},
	"http://hl7.org/fhir/us/mcode/StructureDefinition/mcode-primary-cancer-condition": {
		Slug:           "mcode-primary-cancer-condition",
		ResourceType:   "Condition",
		RequiredFields: []string{"code", "subject"},
	},
	"http://hl7.org/fhir/us/mcode/StructureDefinition/mcode-secondary-cancer-condition": {
		Slug:           "mcode-secondary-cancer-condition",
		ResourceType:   "Condition",
		RequiredFields: []string{"code", "subject"},
	},
	"http://hl7.org/fhir/us/mcode/StructureDefinition/mcode-cancer-related-medication-request": {
		Slug:           "mcode-cancer-related-medication-request",
		ResourceType:   "MedicationRequest",
		RequiredFields: []string{"status", "intent", "medication[x]", "subject"},
	},
	"http://hl7.org/fhir/us/mcode/StructureDefinition/mcode-cancer-related-medication-administration": {
		Slug:           "mcode-cancer-related-medication-administration",
		ResourceType:   "MedicationAdministration",
		RequiredFields: []string{"status", "medication[x]", "subject", "effective[x]"},
	},
	"http://hl7.org/fhir/us/mcode/StructureDefinition/mcode-tnm-stage-group": {
		Slug:           "mcode-tnm-stage-group",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject"},
	},
	"http://hl7.org/fhir/us/mcode/StructureDefinition/mcode-tnm-primary-tumor-category": {
		Slug:           "mcode-tnm-primary-tumor-category",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject"},
	},
	"http://hl7.org/fhir/us/mcode/StructureDefinition/mcode-tnm-regional-nodes-category": {
		Slug:           "mcode-tnm-regional-nodes-category",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject"},
	},
	"http://hl7.org/fhir/us/mcode/StructureDefinition/mcode-tnm-distant-metastases-category": {
		Slug:           "mcode-tnm-distant-metastases-category",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject"},
	},
	"http://hl7.org/fhir/us/mcode/StructureDefinition/mcode-radiotherapy-course-summary": {
		Slug:           "mcode-radiotherapy-course-summary",
		ResourceType:   "Procedure",
		RequiredFields: []string{"status", "code", "subject", "performed[x]"},
	},
	"http://hl7.org/fhir/us/central-cancer-registry-reporting/StructureDefinition/ccrr-content-bundle": {
		Slug:           "ccrr-content-bundle",
		ResourceType:   "Bundle",
		RequiredFields: []string{"type", "entry"},
	},
	"http://hl7.org/fhir/us/central-cancer-registry-reporting/StructureDefinition/ccrr-composition": {
		Slug:           "ccrr-composition",
		ResourceType:   "Composition",
		RequiredFields: []string{"identifier", "status", "type", "subject", "encounter", "date", "author", "title", "section"},
	},
	"http://hl7.org/fhir/us/central-cancer-registry-reporting/StructureDefinition/central-cancer-registry-primary-cancer-condition": {
		Slug:           "central-cancer-registry-primary-cancer-condition",
		ResourceType:   "Condition",
		RequiredFields: []string{"code", "subject"},
	},
	"http://hl7.org/fhir/us/central-cancer-registry-reporting/StructureDefinition/ccrr-medication-statement": {
		Slug:           "ccrr-medication-statement",
		ResourceType:   "MedicationStatement",
		RequiredFields: []string{"status", "medication[x]", "subject"},
	},
	"http://hl7.org/fhir/us/central-cancer-registry-reporting/StructureDefinition/ccrr-service-request": {
		Slug:           "ccrr-service-request",
		ResourceType:   "ServiceRequest",
		RequiredFields: []string{"status", "intent", "code", "subject"},
	},
	"http://hl7.org/fhir/us/odh/StructureDefinition/odh-UsualWork": {
		Slug:           "odh-UsualWork",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]", "value[x]", "component"},
	},
	"http://hl7.org/fhir/us/odh/StructureDefinition/odh-PastOrPresentJob": {
		Slug:           "odh-PastOrPresentJob",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject"},
	},
	"http://hl7.org/fhir/us/ph-library/StructureDefinition/us-ph-encounter": {
		Slug:           "us-ph-encounter",
		ResourceType:   "Encounter",
		RequiredFields: []string{"status", "class", "type", "subject"},
	},
	"http://hl7.org/fhir/us/ph-library/StructureDefinition/us-ph-organization": {
		Slug:           "us-ph-organization",
		ResourceType:   "Organization",
		RequiredFields: []string{"active", "name"},
	},
	// HL7 Cancer Pathology Data Sharing (CPDS) v1.0.1 profiles
	"http://hl7.org/fhir/us/cancer-reporting/StructureDefinition/us-pathology-exchange-bundle": {
		Slug:           "us-pathology-exchange-bundle",
		ResourceType:   "Bundle",
		RequiredFields: []string{"type", "timestamp", "entry"},
	},
	"http://hl7.org/fhir/us/cancer-reporting/StructureDefinition/us-pathology-diagnostic-report": {
		Slug:           "us-pathology-diagnostic-report",
		ResourceType:   "DiagnosticReport",
		RequiredFields: []string{"status", "category", "code", "subject"},
	},
	"http://hl7.org/fhir/us/cancer-reporting/StructureDefinition/us-pathology-specimen": {
		Slug:           "us-pathology-specimen",
		ResourceType:   "Specimen",
		RequiredFields: []string{"identifier", "accessionIdentifier", "type", "subject", "collection", "container"},
	},
	"http://hl7.org/fhir/us/cancer-reporting/StructureDefinition/us-pathology-service-request": {
		Slug:           "us-pathology-service-request",
		ResourceType:   "ServiceRequest",
		RequiredFields: []string{"status", "intent", "category", "code", "subject"},
	},
	"http://hl7.org/fhir/us/cancer-reporting/StructureDefinition/us-pathology-related-practitioner-role": {
		Slug:           "us-pathology-related-practitioner-role",
		ResourceType:   "PractitionerRole",
		RequiredFields: []string{"practitioner|organization|code|specialty"},
	},
	"http://hl7.org/fhir/us/cancer-reporting/StructureDefinition/us-pathology-related-practitioner": {
		Slug:           "us-pathology-related-practitioner",
		ResourceType:   "Practitioner",
		RequiredFields: []string{"identifier", "name"},
	},
	// HL7 At-Home In-Vitro Test Report v1.0.0 profiles
	"http://hl7.org/fhir/us/home-lab-report/StructureDefinition/Bundle-at-home-in-vitro-test": {
		Slug:           "Bundle-at-home-in-vitro-test",
		ResourceType:   "Bundle",
		RequiredFields: []string{"type", "entry"},
		CustomCheck: func(resType string, resMap map[string]any, outcome *Outcome) {
			if extractStringOrWrapped(resMap["type"]) != "message" {
				outcome.AddError(CodeInvalid, "Bundle-at-home-in-vitro-test requires Bundle.type == 'message'", "Bundle.type")
			}
		},
	},
	"http://hl7.org/fhir/us/home-lab-report/StructureDefinition/MessageHeader-at-home-in-vitro-test-results": {
		Slug:           "MessageHeader-at-home-in-vitro-test-results",
		ResourceType:   "MessageHeader",
		RequiredFields: []string{"source"},
	},
	"http://hl7.org/fhir/us/home-lab-report/StructureDefinition/DiagnosticReport-at-home-in-vitro-results": {
		Slug:           "DiagnosticReport-at-home-in-vitro-results",
		ResourceType:   "DiagnosticReport",
		RequiredFields: []string{"status", "category", "code", "subject"},
	},
	"http://hl7.org/fhir/us/home-lab-report/StructureDefinition/Patient-at-home-in-vitro-test": {
		Slug:           "Patient-at-home-in-vitro-test",
		ResourceType:   "Patient",
		RequiredFields: []string{"identifier", "name"},
	},
	"http://hl7.org/fhir/us/home-lab-report/StructureDefinition/Observation-at-home-in-vitro-test-result": {
		Slug:           "Observation-at-home-in-vitro-test-result",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject"},
	},
	"http://hl7.org/fhir/us/home-lab-report/StructureDefinition/Specimen-at-home-in-vitro-test": {
		Slug:           "Specimen-at-home-in-vitro-test",
		ResourceType:   "Specimen",
		RequiredFields: []string{"type", "subject"},
	},
	"http://hl7.org/fhir/us/home-lab-report/StructureDefinition/Device-at-home-in-vitro-test": {
		Slug:           "Device-at-home-in-vitro-test",
		ResourceType:   "Device",
		RequiredFields: []string{"deviceName"},
	},
	// HL7 SMART App Launch STU2.2 User-Access Brands profiles
	"http://hl7.org/fhir/smart-app-launch/StructureDefinition/user-access-brands-bundle": {
		Slug:           "user-access-brands-bundle",
		ResourceType:   "Bundle",
		RequiredFields: []string{"type", "timestamp", "entry"},
		CustomCheck: func(resType string, resMap map[string]any, outcome *Outcome) {
			if extractStringOrWrapped(resMap["type"]) != "collection" {
				outcome.AddError(CodeInvalid, "user-access-brands-bundle requires Bundle.type == 'collection'", "Bundle.type")
			}
		},
	},
	"http://hl7.org/fhir/smart-app-launch/StructureDefinition/user-access-brand": {
		Slug:           "user-access-brand",
		ResourceType:   "Organization",
		RequiredFields: []string{"active", "name"},
	},
	"http://hl7.org/fhir/smart-app-launch/StructureDefinition/user-access-endpoint": {
		Slug:           "user-access-endpoint",
		ResourceType:   "Endpoint",
		RequiredFields: []string{"status", "connectionType", "payloadType", "address"},
	},
	// HL7 AU Core v1.0.0 & v2.0.0 profiles
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-patient": {
		Slug:           "au-core-patient",
		ResourceType:   "Patient",
		RequiredFields: []string{"name"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-allergyintolerance": {
		Slug:           "au-core-allergyintolerance",
		ResourceType:   "AllergyIntolerance",
		RequiredFields: []string{"code", "patient"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-condition": {
		Slug:           "au-core-condition",
		ResourceType:   "Condition",
		RequiredFields: []string{"code", "subject"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-encounter": {
		Slug:           "au-core-encounter",
		ResourceType:   "Encounter",
		RequiredFields: []string{"status", "class", "subject"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-immunization": {
		Slug:           "au-core-immunization",
		ResourceType:   "Immunization",
		RequiredFields: []string{"status", "vaccineCode", "patient", "occurrence[x]"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-location": {
		Slug:           "au-core-location",
		ResourceType:   "Location",
		RequiredFields: []string{"name"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-medication": {
		Slug:           "au-core-medication",
		ResourceType:   "Medication",
		RequiredFields: []string{"code"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-medicationrequest": {
		Slug:           "au-core-medicationrequest",
		ResourceType:   "MedicationRequest",
		RequiredFields: []string{"status", "intent", "medication[x]", "subject"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-medicationstatement": {
		Slug:           "au-core-medicationstatement",
		ResourceType:   "MedicationStatement",
		RequiredFields: []string{"status", "medication[x]", "subject"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-organization": {
		Slug:           "au-core-organization",
		ResourceType:   "Organization",
		RequiredFields: []string{"name"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-practitioner": {
		Slug:           "au-core-practitioner",
		ResourceType:   "Practitioner",
		RequiredFields: []string{"name"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-practitionerrole": {
		Slug:           "au-core-practitionerrole",
		ResourceType:   "PractitionerRole",
		RequiredFields: []string{"practitioner|organization|code|specialty"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-procedure": {
		Slug:           "au-core-procedure",
		ResourceType:   "Procedure",
		RequiredFields: []string{"status", "code", "subject"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-relatedperson": {
		Slug:           "au-core-relatedperson",
		ResourceType:   "RelatedPerson",
		RequiredFields: []string{"patient"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-healthcareservice": {
		Slug:           "au-core-healthcareservice",
		ResourceType:   "HealthcareService",
		RequiredFields: []string{"name"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-bodyweight": {
		Slug:           "au-core-bodyweight",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-bloodpressure": {
		Slug:           "au-core-bloodpressure",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-bodyheight": {
		Slug:           "au-core-bodyheight",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-bodytemp": {
		Slug:           "au-core-bodytemp",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-heartrate": {
		Slug:           "au-core-heartrate",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-waistcircum": {
		Slug:           "au-core-waistcircum",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-resprate": {
		Slug:           "au-core-resprate",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-diagnosticresult": {
		Slug:           "au-core-diagnosticresult",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-diagnosticresult-path": {
		Slug:           "au-core-diagnosticresult-path",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject"},
	},
	"http://hl7.org.au/fhir/core/StructureDefinition/au-core-smokingstatus": {
		Slug:           "au-core-smokingstatus",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "code", "subject"},
	},
	"http://hl7.org.au/fhir/StructureDefinition/au-diagnosticreport": {
		Slug:           "au-diagnosticreport",
		ResourceType:   "DiagnosticReport",
		RequiredFields: []string{"status", "code", "subject"},
	},
	// HL7 AU Patient Summary (AU PS) v1.0.0 profiles
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-bundle": {
		Slug:           "au-ps-bundle",
		ResourceType:   "Bundle",
		RequiredFields: []string{"identifier", "type", "timestamp", "entry"},
		CustomCheck: func(resType string, resMap map[string]any, outcome *Outcome) {
			if bType, _ := resMap["type"].(string); bType != "document" {
				outcome.AddError(CodeInvalid, "AU PS au-ps-bundle requires Bundle.type = 'document'", "Bundle.type")
			}
			entries, _ := resMap["entry"].([]any)
			if len(entries) == 0 {
				outcome.AddError(CodeRequired, "AU PS au-ps-bundle requires Composition as first entry", "Bundle.entry")
				return
			}
			firstEntry, _ := entries[0].(map[string]any)
			firstRes, _ := firstEntry["resource"].(map[string]any)
			if rt, _ := firstRes["resourceType"].(string); rt != "Composition" {
				outcome.AddError(CodeInvalid, "AU PS au-ps-bundle first entry must be a Composition resource", "Bundle.entry[0].resource")
			}
		},
	},
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-composition": {
		Slug:           "au-ps-composition",
		ResourceType:   "Composition",
		RequiredFields: []string{"status", "type", "subject", "date", "author", "title", "section"},
	},
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-patient": {
		Slug:           "au-ps-patient",
		ResourceType:   "Patient",
		RequiredFields: []string{"name"},
	},
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-allergyintolerance": {
		Slug:           "au-ps-allergyintolerance",
		ResourceType:   "AllergyIntolerance",
		RequiredFields: []string{"code", "patient"},
	},
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-condition": {
		Slug:           "au-ps-condition",
		ResourceType:   "Condition",
		RequiredFields: []string{"code", "subject"},
	},
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-encounter": {
		Slug:           "au-ps-encounter",
		ResourceType:   "Encounter",
		RequiredFields: []string{"status", "class", "subject"},
	},
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-immunization": {
		Slug:           "au-ps-immunization",
		ResourceType:   "Immunization",
		RequiredFields: []string{"status", "vaccineCode", "patient", "occurrence[x]"},
	},
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-medication": {
		Slug:           "au-ps-medication",
		ResourceType:   "Medication",
		RequiredFields: []string{"code"},
	},
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-medicationrequest": {
		Slug:           "au-ps-medicationrequest",
		ResourceType:   "MedicationRequest",
		RequiredFields: []string{"status", "intent", "medication[x]", "subject"},
	},
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-medicationstatement": {
		Slug:           "au-ps-medicationstatement",
		ResourceType:   "MedicationStatement",
		RequiredFields: []string{"status", "medication[x]", "subject"},
	},
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-diagnosticresult-path": {
		Slug:           "au-ps-diagnosticresult-path",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject"},
	},
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-smokingstatus": {
		Slug:           "au-ps-smokingstatus",
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]"},
	},
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-organization": {
		Slug:           "au-ps-organization",
		ResourceType:   "Organization",
		RequiredFields: []string{"name"},
	},
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-practitioner": {
		Slug:           "au-ps-practitioner",
		ResourceType:   "Practitioner",
		RequiredFields: []string{"name"},
	},
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-practitionerrole": {
		Slug:           "au-ps-practitionerrole",
		ResourceType:   "PractitionerRole",
		RequiredFields: []string{"practitioner|organization|code|specialty"},
	},
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-procedure": {
		Slug:           "au-ps-procedure",
		ResourceType:   "Procedure",
		RequiredFields: []string{"status", "code", "subject"},
	},
	"http://hl7.org.au/fhir/ps/StructureDefinition/au-ps-relatedperson": {
		Slug:           "au-ps-relatedperson",
		ResourceType:   "RelatedPerson",
		RequiredFields: []string{"patient"},
	},
}

func resolveUSQualityCoreProfileSpec(baseProf string) (usCoreProfileSpec, bool) {
	var slug string
	if s, ok := strings.CutPrefix(baseProf, "http://fhir.org/guides/onc/us-quality-core/StructureDefinition/"); ok {
		slug = strings.TrimSpace(s)
	} else if s, ok := strings.CutPrefix(baseProf, "http://hl7.org/fhir/us/quality-core/StructureDefinition/"); ok {
		slug = strings.TrimSpace(s)
	} else {
		return usCoreProfileSpec{}, false
	}
	switch slug {
	case "us-quality-core-adverseevent":
		return usCoreProfileSpec{Slug: slug, ResourceType: "AdverseEvent", RequiredFields: []string{"actuality", "event", "subject"}}, true
	case "us-quality-core-allergyintolerance":
		return usCoreProfileSpec{Slug: slug, ResourceType: "AllergyIntolerance", RequiredFields: []string{"code", "patient"}}, true
	case "us-quality-core-careplan":
		return usCoreProfileSpec{Slug: slug, ResourceType: "CarePlan", RequiredFields: []string{"text", "status", "intent", "category", "subject"}}, true
	case "us-quality-core-careteam":
		return usCoreProfileSpec{Slug: slug, ResourceType: "CareTeam", RequiredFields: []string{"status", "subject", "participant"}}, true
	case "us-quality-core-communication", "us-quality-core-communicationdone":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Communication", RequiredFields: []string{"status", "subject"}}, true
	case "us-quality-core-communicationnotdone":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Communication", RequiredFields: []string{"status", "statusReason", "subject"}}, true
	case "us-quality-core-condition-encounter-diagnosis", "us-quality-core-condition-problems-health-concerns":
		return conditionProfileSpec(slug), true
	case "us-quality-core-coverage":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Coverage", RequiredFields: []string{"status", "beneficiary", "payor"}}, true
	case "us-quality-core-devicerequest", "us-quality-core-devicerequested", "us-quality-core-devicenotrequested", "us-quality-core-deviceprohibited":
		return usCoreProfileSpec{Slug: slug, ResourceType: "DeviceRequest", RequiredFields: []string{"intent", "code[x]", "subject"}}, true
	case "us-quality-core-diagnosticreport-lab", "us-quality-core-diagnosticreport-note":
		return usCoreProfileSpec{Slug: slug, ResourceType: "DiagnosticReport", RequiredFields: []string{"status", "category", "code", "subject"}}, true
	case "us-quality-core-encounter":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Encounter", RequiredFields: []string{"status", "class", "type", "subject"}}, true
	case "us-quality-core-familymemberhistory":
		return usCoreProfileSpec{Slug: slug, ResourceType: "FamilyMemberHistory", RequiredFields: []string{"status", "patient", "relationship"}}, true
	case "us-quality-core-goal":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Goal", RequiredFields: []string{"lifecycleStatus", "description", "subject"}}, true
	case "us-quality-core-imagingstudy":
		return usCoreProfileSpec{Slug: slug, ResourceType: "ImagingStudy", RequiredFields: []string{"status", "subject", "series"}}, true
	case "us-quality-core-immunization", "us-quality-core-immunizationdone":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Immunization", RequiredFields: []string{"status", "vaccineCode", "patient", "occurrence[x]"}}, true
	case "us-quality-core-immunizationnotdone":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Immunization", RequiredFields: []string{"status", "statusReason", "vaccineCode", "patient"}}, true
	case "us-quality-core-location":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Location", RequiredFields: []string{"name"}}, true
	case "us-quality-core-medicationadministration", "us-quality-core-medicationadministrationdone":
		return usCoreProfileSpec{Slug: slug, ResourceType: "MedicationAdministration", RequiredFields: []string{"status", "medication[x]", "subject", "effective[x]"}}, true
	case "us-quality-core-medicationadministrationnotdone":
		return usCoreProfileSpec{Slug: slug, ResourceType: "MedicationAdministration", RequiredFields: []string{"status", "statusReason", "medication[x]", "subject", "effective[x]"}}, true
	case "us-quality-core-medicationdispense", "us-quality-core-medicationdispensedone":
		return usCoreProfileSpec{Slug: slug, ResourceType: "MedicationDispense", RequiredFields: []string{"status", "medication[x]", "subject"}}, true
	case "us-quality-core-medicationdispensedeclined":
		return usCoreProfileSpec{Slug: slug, ResourceType: "MedicationDispense", RequiredFields: []string{"status", "medication[x]", "subject"}}, true
	case "us-quality-core-medicationrequest", "us-quality-core-medicationrequested", "us-quality-core-medicationnotrequested", "us-quality-core-medicationprohibited":
		return usCoreProfileSpec{Slug: slug, ResourceType: "MedicationRequest", RequiredFields: []string{"status", "intent", "medication[x]", "subject"}}, true
	case "us-quality-core-nutritionorder":
		return usCoreProfileSpec{Slug: slug, ResourceType: "NutritionOrder", RequiredFields: []string{"status", "intent", "patient", "dateTime"}}, true
	case "us-quality-core-observation-clinical-result", "us-quality-core-observation-lab", "us-quality-core-observation-screening-assessment", "us-quality-core-simple-observation":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Observation", RequiredFields: []string{"status", "category", "code", "subject"}}, true
	case "us-quality-core-observationcancelled":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Observation", RequiredFields: []string{"status", "code", "subject"}}, true
	case "us-quality-core-organization":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Organization", RequiredFields: []string{"active", "name"}}, true
	case "us-quality-core-patient":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Patient", RequiredFields: []string{"identifier", "name"}}, true
	case "us-quality-core-practitioner":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Practitioner", RequiredFields: []string{"identifier", "name"}}, true
	case "us-quality-core-practitionerrole":
		return usCoreProfileSpec{Slug: slug, ResourceType: "PractitionerRole", RequiredFields: []string{"practitioner|organization|code|specialty"}}, true
	case "us-quality-core-procedure", "us-quality-core-proceduredone":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Procedure", RequiredFields: []string{"status", "code", "subject", "performed[x]"}}, true
	case "us-quality-core-procedurenotdone":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Procedure", RequiredFields: []string{"status", "statusReason", "code", "subject"}}, true
	case "us-quality-core-questionnaireresponse":
		return usCoreProfileSpec{Slug: slug, ResourceType: "QuestionnaireResponse", RequiredFields: []string{"status", "questionnaire", "subject"}}, true
	case "us-quality-core-relatedperson":
		return usCoreProfileSpec{Slug: slug, ResourceType: "RelatedPerson", RequiredFields: []string{"patient", "relationship", "name"}}, true
	case "us-quality-core-servicerequest", "us-quality-core-servicerequested", "us-quality-core-servicenotrequested", "us-quality-core-serviceprohibited":
		return usCoreProfileSpec{Slug: slug, ResourceType: "ServiceRequest", RequiredFields: []string{"status", "intent", "code", "subject"}}, true
	case "us-quality-core-task", "us-quality-core-taskdone":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Task", RequiredFields: []string{"status", "intent", "code"}}, true
	case "us-quality-core-taskrejected":
		return usCoreProfileSpec{Slug: slug, ResourceType: "Task", RequiredFields: []string{"status", "statusReason", "intent", "code"}}, true
	default:
		return usCoreProfileSpec{}, false
	}
}

func (e *Engine) validateCRDLogicalModels(resMap map[string]any, profiles []string) (*Outcome, bool) {
	var matched []string
	for _, rawP := range profiles {
		for p := range strings.SplitSeq(rawP, ",") {
			p = strings.TrimSpace(p)
			if pipeIdx := strings.IndexByte(p, '|'); pipeIdx != -1 {
				p = strings.TrimSpace(p[:pipeIdx])
			}
			if strings.HasPrefix(p, "http://hl7.org/fhir/us/davinci-crd/StructureDefinition/CRDHooks") {
				matched = append(matched, p)
			}
		}
	}
	if len(matched) == 0 {
		return nil, false
	}
	outcome := NewOutcome()
	if resMap == nil {
		outcome.AddError(CodeRequired, "CRD Logical Model payload must be a JSON object")
		return outcome, true
	}
	for _, prof := range matched {
		slug := strings.TrimPrefix(prof, "http://hl7.org/fhir/us/davinci-crd/StructureDefinition/")
		switch slug {
		case "CRDHooksRequest":
			for _, reqKey := range []string{"hook", "hookInstance", "context"} {
				if v, ok := resMap[reqKey]; !ok || v == nil || isEmptyValue(v) {
					outcome.AddError(CodeRequired, fmt.Sprintf("CRDHooksRequest requires %q", reqKey), "CRDHooksRequest."+reqKey)
				}
			}
		case "CRDHooksResponseBase":
			_, hasCards := resMap["cards"].([]any)
			_, hasActions := resMap["systemActions"].([]any)
			if !hasCards && !hasActions {
				outcome.AddError(CodeRequired, "CRDHooksResponseBase requires \"cards\" or \"systemActions\" array", slug+".cards")
			}
		case "CRDHooksResponse-additionalOrders",
			"CRDHooksResponse-adjustCoverage",
			"CRDHooksResponse-alternateRequest",
			"CRDHooksResponse-externalReference",
			"CRDHooksResponse-formCompletion",
			"CRDHooksResponse-instructions",
			"CRDHooksResponse-launchSMART":
			if _, ok := resMap["cards"].([]any); !ok {
				outcome.AddError(CodeRequired, fmt.Sprintf("%s requires \"cards\" array", slug), slug+".cards")
			}
		case "CRDHooksResponse-coverageInformation":
			if rawCards, hasCards := resMap["cards"]; hasCards {
				if _, ok := rawCards.([]any); !ok {
					outcome.AddError(CodeRequired, "CRDHooksResponse-coverageInformation \"cards\" must be an array", slug+".cards")
				}
			}
			if v, ok := resMap["systemActions"]; !ok || v == nil || isEmptyValue(v) {
				outcome.AddError(CodeRequired, "CRDHooksResponse-coverageInformation requires non-empty \"systemActions\"", slug+".systemActions")
			}
		default:
			outcome.AddWarning(CodeNotSupported, fmt.Sprintf("Unrecognized CRD Logical Model %q", prof), slug)
		}
	}
	return outcome, true
}

func vitalSignsSpec(slug string, extra func(resType string, resMap map[string]any, outcome *Outcome)) usCoreProfileSpec {
	return usCoreProfileSpec{
		Slug:           slug,
		ResourceType:   "Observation",
		RequiredFields: []string{"status", "category", "code", "subject", "effective[x]", "value[x]|dataAbsentReason|component"},
		CustomCheck: func(resType string, resMap map[string]any, outcome *Outcome) {
			if _, ok := resMap["category"]; ok && !categoryContainsCode(resMap, "vital-signs") {
				outcome.AddError(CodeInvalid,
					fmt.Sprintf("US Core profile %s requires category code 'vital-signs'", slug),
					"Observation.category")
			}
			if extra != nil {
				extra(resType, resMap, outcome)
			}
		},
	}
}

func checkBloodPressureComponents(resType string, resMap map[string]any, outcome *Outcome) {
	comps, ok := resMap["component"].([]any)
	if !ok || len(comps) == 0 {
		outcome.AddError(CodeRequired,
			"US Core blood pressure profile requires systolic (8480-6) and diastolic (8462-4) components",
			"Observation.component")
		return
	}
	hasSystolic := false
	hasDiastolic := false
	for _, c := range comps {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		for _, code := range extractCodesFromElement(cm["code"]) {
			switch code {
			case "8480-6":
				hasSystolic = true
			case "8462-4":
				hasDiastolic = true
			}
		}
	}
	if !hasSystolic || !hasDiastolic {
		outcome.AddError(CodeRequired,
			"US Core blood pressure profile requires both systolic (8480-6) and diastolic (8462-4) components",
			"Observation.component")
	}
}

func checkAverageBloodPressureComponents(resType string, resMap map[string]any, outcome *Outcome) {
	comps, ok := resMap["component"].([]any)
	if !ok || len(comps) == 0 {
		outcome.AddError(CodeRequired,
			"US Core average blood pressure profile requires mean systolic (96608-5) and mean diastolic (96609-3) components",
			"Observation.component")
		return
	}
	hasMeanSystolic := false
	hasMeanDiastolic := false
	for _, c := range comps {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		for _, code := range extractCodesFromElement(cm["code"]) {
			switch code {
			case "96608-5":
				hasMeanSystolic = true
			case "96609-3":
				hasMeanDiastolic = true
			}
		}
	}
	if !hasMeanSystolic || !hasMeanDiastolic {
		outcome.AddError(CodeRequired,
			"US Core average blood pressure profile requires both mean systolic (96608-5) and mean diastolic (96609-3) components",
			"Observation.component")
	}
}

func conditionV311ProfileSpec(slug string) usCoreProfileSpec {
	return usCoreProfileSpec{
		Slug:           slug,
		ResourceType:   "Condition",
		RequiredFields: []string{"code", "subject"},
		CustomCheck: func(resType string, resMap map[string]any, outcome *Outcome) {
			if !verificationStatusIsEnteredInError(resMap) && !hasUSCoreRequiredElement(resMap, "clinicalStatus") {
				outcome.AddError(CodeRequired,
					fmt.Sprintf("US Core profile %s requires element \"clinicalStatus\" unless verificationStatus is entered-in-error", slug),
					"Condition.clinicalStatus")
			}
		},
	}
}

func c4bbEOBProfileSpec(slug, matchType, matchSubType string) usCoreProfileSpec {
	return usCoreProfileSpec{
		Slug:           slug,
		ResourceType:   "ExplanationOfBenefit",
		RequiredFields: []string{"identifier", "status", "type", "use", "patient", "created", "insurer", "outcome", "insurance"},
		CustomCheck: func(resType string, resMap map[string]any, outcome *Outcome) {
			if use := extractStringOrWrapped(resMap["use"]); use != "" && use != "claim" {
				outcome.AddError(CodeInvalid, fmt.Sprintf("C4BB profile %s requires ExplanationOfBenefit.use = 'claim'", slug), "ExplanationOfBenefit.use")
			}
			if out := extractStringOrWrapped(resMap["outcome"]); out != "" && out != "complete" {
				outcome.AddError(CodeInvalid, fmt.Sprintf("C4BB profile %s requires ExplanationOfBenefit.outcome = 'complete'", slug), "ExplanationOfBenefit.outcome")
			}
			if matchType == "" {
				return
			}
			hasType := false
			for _, c := range extractCodesFromElement(resMap["type"]) {
				if strings.EqualFold(c, matchType) || (matchType == "professional" && strings.EqualFold(c, "vision")) {
					hasType = true
					break
				}
			}
			if !hasType {
				return
			}
			if matchSubType != "" {
				hasSub := false
				for _, sc := range extractCodesFromElement(resMap["subType"]) {
					if strings.EqualFold(sc, matchSubType) {
						hasSub = true
						break
					}
				}
				if !hasSub {
					return
				}
			}
			if matchType == "institutional" && !hasUSCoreRequiredElement(resMap, "diagnosis") {
				outcome.AddError(CodeRequired, fmt.Sprintf("C4BB profile %s requires diagnosis", slug), "ExplanationOfBenefit.diagnosis")
			}
		},
	}
}

func pasBundleProfileSpec(slug string, requireIdentifier bool) usCoreProfileSpec {
	reqs := []string{"type", "timestamp", "entry"}
	if requireIdentifier {
		reqs = append([]string{"identifier"}, reqs...)
	}
	return usCoreProfileSpec{
		Slug:           slug,
		ResourceType:   "Bundle",
		RequiredFields: reqs,
		CustomCheck: func(resType string, resMap map[string]any, outcome *Outcome) {
			if bType := extractStringOrWrapped(resMap["type"]); bType != "collection" {
				outcome.AddError(CodeInvalid, fmt.Sprintf("PAS Bundle profile %s requires Bundle.type = 'collection'", slug), "Bundle.type")
			}
		},
	}
}

func conditionProfileSpec(slug string) usCoreProfileSpec {
	return usCoreProfileSpec{
		Slug:           slug,
		ResourceType:   "Condition",
		RequiredFields: []string{"category", "code", "subject"},
		CustomCheck: func(resType string, resMap map[string]any, outcome *Outcome) {
			if !verificationStatusIsEnteredInError(resMap) && !hasUSCoreRequiredElement(resMap, "clinicalStatus") {
				outcome.AddError(CodeRequired,
					fmt.Sprintf("US Core profile %s requires element \"clinicalStatus\" unless verificationStatus is entered-in-error", slug),
					"Condition.clinicalStatus")
			}
		},
	}
}

// validateR4CoreInvariants enforces high-value HL7 FHIR R4 cross-element invariants:
//   - obs-6: dataAbsentReason SHALL only be present if Observation.value[x] is not present
//   - obs-7: If Observation.code is the same as an Observation.component.code then Observation.value[x] SHALL NOT be present
//   - pat-1: Patient.contact SHALL at least contain a contact's details (name, telecom, address) or a reference to an organization
//   - dom-3: Contained resources SHALL be referenced from elsewhere in the resource or refer to the containing resource (#)
//   - bdl-3: Bundle.entry.request is prohibited for document, message, searchset, and collection bundles
func (e *Engine) validateR4CoreInvariants(resTypeStr string, resMap map[string]any, outcome *Outcome) {
	// dom-3 applies to any DomainResource with contained[]
	if containedArr, ok := resMap["contained"].([]any); ok && len(containedArr) > 0 {
		for i, item := range containedArr {
			cm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			cid := strings.TrimSpace(extractStringOrWrapped(cm["id"]))
			if cid == "" {
				continue
			}
			targetRef := "#" + cid
			referencedInOuter := containsReferenceStringOutsideContainedID(resMap, targetRef, i)
			refersToContainer := containsReferenceString(cm, "#")
			if !referencedInOuter && !refersToContainer {
				outcome.AddError(CodeInvariant,
					fmt.Sprintf("%s violated invariant dom-3: contained resource %s is neither referenced from elsewhere in the resource nor refers to the containing resource", resTypeStr, targetRef),
					fmt.Sprintf("%s.contained[%d]", resTypeStr, i))
			}
		}
	}

	switch resTypeStr {
	case "Observation":
		hasRootValue := hasAnyValueX(resMap)
		if resMap["dataAbsentReason"] != nil && hasRootValue {
			outcome.AddError(CodeInvariant,
				"Observation violated invariant obs-6: dataAbsentReason SHALL only be present if Observation.value[x] is not present",
				"Observation")
		}
		rootCodings := extractCodingPairsFromElement(resMap["code"])
		if comps, ok := resMap["component"].([]any); ok {
			obs7Triggered := false
			for i, compItem := range comps {
				compMap, ok := compItem.(map[string]any)
				if !ok {
					continue
				}
				if compMap["dataAbsentReason"] != nil && hasAnyValueX(compMap) {
					outcome.AddError(CodeInvariant,
						"Observation.component violated invariant obs-6: dataAbsentReason SHALL only be present if Observation.component.value[x] is not present",
						fmt.Sprintf("Observation.component[%d]", i))
				}
				if hasRootValue && !obs7Triggered && len(rootCodings) > 0 {
					compCodings := extractCodingPairsFromElement(compMap["code"])
					if codingPairsOverlap(rootCodings, compCodings) {
						obs7Triggered = true
						outcome.AddError(CodeInvariant,
							"Observation violated invariant obs-7: If Observation.code is the same as an Observation.component.code then Observation.value[x] SHALL NOT be present",
							"Observation")
					}
				}
			}
		}

	case "Patient":
		if contacts, ok := resMap["contact"].([]any); ok {
			for i, item := range contacts {
				cMap, ok := item.(map[string]any)
				if !ok {
					continue
				}
				hasDetails := hasUSCoreRequiredElement(cMap, "name") ||
					hasUSCoreRequiredElement(cMap, "telecom") ||
					hasUSCoreRequiredElement(cMap, "address") ||
					hasUSCoreRequiredElement(cMap, "organization")
				if !hasDetails {
					outcome.AddError(CodeInvariant,
						"Patient.contact violated invariant pat-1: SHALL at least contain a contact's details (name, telecom, or address) or a reference to an organization",
						fmt.Sprintf("Patient.contact[%d]", i))
				}
			}
		}

	case "Bundle":
		bType := strings.TrimSpace(extractStringOrWrapped(resMap["type"]))
		switch bType {
		case "document", "message", "searchset", "collection":
			if entries, ok := resMap["entry"].([]any); ok {
				for i, item := range entries {
					eMap, ok := item.(map[string]any)
					if !ok {
						continue
					}
					if eMap["request"] != nil {
						outcome.AddError(CodeInvariant,
							fmt.Sprintf("Bundle violated invariant bdl-3: entry.request is prohibited when Bundle.type is %q", bType),
							fmt.Sprintf("Bundle.entry[%d].request", i))
					}
				}
			}
		}
	}
}

func hasAnyValueX(m map[string]any) bool {
	for k, v := range m {
		if strings.HasPrefix(k, "value") && len(k) > len("value") && v != nil {
			return true
		}
	}
	return false
}

type codingPair struct {
	system string
	code   string
}

func extractCodingPairsFromElement(val any) []codingPair {
	m, ok := val.(map[string]any)
	if !ok {
		return nil
	}
	codings, ok := m["coding"].([]any)
	if !ok {
		return nil
	}
	var out []codingPair
	for _, item := range codings {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		code := strings.TrimSpace(extractStringOrWrapped(cm["code"]))
		if code == "" {
			continue
		}
		sys := strings.TrimSpace(extractStringOrWrapped(cm["system"]))
		out = append(out, codingPair{system: sys, code: code})
	}
	return out
}

func codingPairsOverlap(a, b []codingPair) bool {
	for _, pa := range a {
		for _, pb := range b {
			if pa.code == pb.code && (pa.system == pb.system || pa.system == "" || pb.system == "") {
				return true
			}
		}
	}
	return false
}

func containsReferenceStringOutsideContainedID(root map[string]any, targetRef string, containedIdx int) bool {
	for k, v := range root {
		if k == "contained" {
			if arr, ok := v.([]any); ok {
				for idx, item := range arr {
					if idx == containedIdx {
						continue
					}
					if containsReferenceString(item, targetRef) {
						return true
					}
				}
			}
			continue
		}
		if containsReferenceString(v, targetRef) {
			return true
		}
	}
	return false
}

func containsReferenceString(v any, targetRef string) bool {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val) == targetRef || strings.Contains(val, targetRef)
	case map[string]any:
		for k, child := range val {
			if k == "reference" || k == "url" || k == "valueUri" || k == "valueCanonical" {
				if s := strings.TrimSpace(extractStringOrWrapped(child)); s == targetRef {
					return true
				}
			}
			if containsReferenceString(child, targetRef) {
				return true
			}
		}
	case []any:
		for _, item := range val {
			if containsReferenceString(item, targetRef) {
				return true
			}
		}
	}
	return false
}

var ignoredBaseConstraintKeys = map[string]bool{
	"ele-1": true,
	"ext-1": true,
	"dom-1": true,
	"dom-2": true,
	"dom-3": true,
	"dom-4": true,
	"dom-5": true,
	"dom-6": true,
	"rng-2": true,
}

// validateAgainstCustomStructureDefinition validates a resource against a dynamically
// registered FHIR R4 StructureDefinition (snapshot/differential elements & FHIRPath constraints).
func (e *Engine) validateAgainstCustomStructureDefinition(rawProf string, sdMap map[string]any, resTypeStr string, resMap map[string]any, outcome *Outcome) {
	sdType := strings.TrimSpace(extractStringOrWrapped(sdMap["type"]))
	if sdType != "" && sdType != "Resource" && sdType != "DomainResource" && sdType != resTypeStr {
		outcome.AddError(CodeInvariant,
			fmt.Sprintf("Resource of type %q does not conform to profile %q (expected resourceType %q)", resTypeStr, rawProf, sdType),
			resTypeStr+".resourceType")
		return
	}

	var elements []map[string]any
	appendElements := func(containerKey string) {
		if container, ok := sdMap[containerKey].(map[string]any); ok {
			if arr, ok := container["element"].([]any); ok {
				for _, item := range arr {
					if em, ok := item.(map[string]any); ok {
						elements = append(elements, em)
					}
				}
			}
		}
	}
	// Prefer differential elements if present; also include snapshot elements if differential is absent.
	appendElements("differential")
	if len(elements) == 0 {
		appendElements("snapshot")
	}

	e.evaluateStructureDefinitionElements(rawProf, resTypeStr, resMap, elements, outcome)
}

func extractMinCardinality(v any) int {
	switch val := v.(type) {
	case float64:
		return int(val)
	case int:
		return val
	case int64:
		return int(val)
	case json.Number:
		if n, err := val.Int64(); err == nil {
			return int(n)
		}
	}
	return 0
}

func fhirPathResultTruthy(results []any) bool {
	if len(results) == 0 {
		return false
	}
	if len(results) == 1 {
		if b, ok := results[0].(bool); ok {
			return b
		}
	}
	return true
}

func extractExtensionSliceURL(elemMap map[string]any) string {
	if u := strings.TrimSpace(extractStringOrWrapped(elemMap["fixedUri"])); u != "" {
		return u
	}
	if types, ok := elemMap["type"].([]any); ok {
		for _, tItem := range types {
			tm, ok := tItem.(map[string]any)
			if !ok {
				continue
			}
			if profs, ok := tm["profile"].([]any); ok {
				for _, p := range profs {
					if u := strings.TrimSpace(extractStringOrWrapped(p)); u != "" {
						return u
					}
				}
			}
		}
	}
	return ""
}
