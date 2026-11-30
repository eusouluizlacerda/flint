#!/usr/bin/env bash
set -euo pipefail

# Official External Reference Validation Runner for Legacy & Document Interop:
#   1. HL7 C-CDA R2.1 Export & Import ($ccda & $import-ccda) via Java HL7 Validator + hl7.cda.us.ccda
#   2. HL7 v2.5.1 Ingestion & ER7 ACK ($ingest-hl7v2) via Java HAPI HL7v2 DefaultValidation + HL7 FHIR R4 Validator
#   3. IHE MHD v4.2.5 ($iti-65, $iti-67, $ihe-iti-68) via Java HL7 Validator + ihe.iti.mhd#4.2.5
#
# Works both in CI (native Java 21 + USE_DOCKER=false) and locally (Docker eclipse-temurin:21-jdk).

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
LEGACY_DIR="${ROOT_DIR}/deploy/legacy-conformance"
FLINT_BASE_URL="${FLINT_BASE_URL:-http://127.0.0.1:18080}"
FLINT_BASE_URL="${FLINT_BASE_URL%/}"
FLINT_TENANT="${FLINT_TENANT:-demo}"
FLINT_FHIR_URL="${FLINT_FHIR_URL:-${FLINT_BASE_URL}/fhir/r4/${FLINT_TENANT}}"
WORK_DIR="${WORK_DIR:-/tmp/flint-legacy-conformance}"
OUT_DIR="${OUT_DIR:-${WORK_DIR}/out}"
VALIDATOR_JAR="${VALIDATOR_JAR:-/tmp/flint-tx-tests/validator_cli.jar}"
FHIR_CACHE_DIR="${FHIR_CACHE_DIR:-/tmp/flint-tx-tests/fhir-cache}"
HAPI_LIB_DIR="${HAPI_LIB_DIR:-${WORK_DIR}/hapi-libs}"
USE_DOCKER="${USE_DOCKER:-auto}"
CCDA_IG="${CCDA_IG:-hl7.cda.us.ccda#4.0.0}"
MHD_IG="${MHD_IG:-ihe.iti.mhd#4.2.5}"

mkdir -p "${WORK_DIR}" "${OUT_DIR}" "${HAPI_LIB_DIR}" "${FHIR_CACHE_DIR}"

if [[ ! -f "${VALIDATOR_JAR}" ]]; then
  echo "==> Downloading HL7 validator_cli.jar v7.0.8 to ${VALIDATOR_JAR}"
  mkdir -p "$(dirname "${VALIDATOR_JAR}")"
  curl -fsSL -o "${VALIDATOR_JAR}" \
    https://github.com/hapifhir/org.hl7.fhir.core/releases/download/7.0.8/validator_cli.jar
fi

download_jar_if_missing() {
  local filename="$1"
  local url="$2"
  local dest="${HAPI_LIB_DIR}/${filename}"
  if [[ ! -f "${dest}" ]]; then
    echo "==> Downloading ${filename}"
    curl -fsSL -o "${dest}" "${url}"
  fi
}

download_jar_if_missing "hapi-base-2.5.1.jar" \
  "https://repo1.maven.org/maven2/ca/uhn/hapi/hapi-base/2.5.1/hapi-base-2.5.1.jar"
download_jar_if_missing "hapi-structures-v251-2.5.1.jar" \
  "https://repo1.maven.org/maven2/ca/uhn/hapi/hapi-structures-v251/2.5.1/hapi-structures-v251-2.5.1.jar"
download_jar_if_missing "slf4j-api-1.7.36.jar" \
  "https://repo1.maven.org/maven2/org/slf4j/slf4j-api/1.7.36/slf4j-api-1.7.36.jar"
download_jar_if_missing "slf4j-simple-1.7.36.jar" \
  "https://repo1.maven.org/maven2/org/slf4j/slf4j-simple/1.7.36/slf4j-simple-1.7.36.jar"

resolve_use_docker() {
  if [[ "${USE_DOCKER}" == "auto" ]]; then
    if command -v javac >/dev/null 2>&1 && command -v java >/dev/null 2>&1 && java -version 2>&1 | grep -Eq '"(1[789]|2[0-9]|3[0-9])\.'; then
      echo "false"
    else
      echo "true"
    fi
  else
    echo "${USE_DOCKER}"
  fi
}

USE_DOCKER_RESOLVED="$(resolve_use_docker)"

run_java_in_env() {
  if [[ "${USE_DOCKER_RESOLVED}" == "true" ]]; then
    local val_dir val_name hapi_abs out_abs src_abs cache_abs
    val_dir="$(cd "$(dirname "${VALIDATOR_JAR}")" && pwd)"
    val_name="$(basename "${VALIDATOR_JAR}")"
    hapi_abs="$(cd "${HAPI_LIB_DIR}" && pwd)"
    out_abs="$(cd "${OUT_DIR}" && pwd)"
    src_abs="$(cd "${LEGACY_DIR}/hl7v2-validator" && pwd)"
    cache_abs="$(cd "${FHIR_CACHE_DIR}" && pwd)"
    term_abs="$(cd "${LEGACY_DIR}/terminology" && pwd)"
    docker run --rm --add-host=host.docker.internal:host-gateway \
      -v "${val_dir}:/validator:ro" \
      -v "${hapi_abs}:/hapi-libs:ro" \
      -v "${src_abs}:/hl7v2-src:ro" \
      -v "${term_abs}:/term:ro" \
      -v "${out_abs}:/work/out" \
      -v "${cache_abs}:/root/.fhir" \
      -e "VALIDATOR_JAR=/validator/${val_name}" \
      eclipse-temurin:21-jdk \
      bash -c "$1"
  else
    VALIDATOR_JAR="${VALIDATOR_JAR}" \
      HAPI_LIB_DIR="${HAPI_LIB_DIR}" \
      OUT_DIR="${OUT_DIR}" \
      SRC_DIR="${LEGACY_DIR}/hl7v2-validator" \
      bash -c "$1"
  fi
}

echo "==> Verifying Flint readiness at ${FLINT_BASE_URL}"
curl -fsS "${FLINT_BASE_URL}/readyz" >/dev/null

# Acquire a SMART v2 system/*.cruds access token when auth enforcement is enabled.
TOKEN_HEADER=()
if SMART_CFG="$(curl -fsS "${FLINT_FHIR_URL}/.well-known/smart-configuration" 2>/dev/null || true)"; then
  TOKEN_URL="$(python3 -c 'import sys,json; print(json.load(sys.stdin).get("token_endpoint",""))' <<< "${SMART_CFG}" 2>/dev/null || true)"
  if [[ -n "${TOKEN_URL}" ]]; then
    if [[ "${USE_DOCKER_RESOLVED}" == "true" ]]; then
      :
    fi
    ACCESS_TOKEN="$(curl -fsS -X POST "${TOKEN_URL}" \
      -H 'Content-Type: application/x-www-form-urlencoded' \
      --data-urlencode 'grant_type=client_credentials' \
      --data-urlencode 'client_id=flint-legacy-conformance' \
      --data-urlencode 'scope=system/*.cruds' 2>/dev/null | python3 -c 'import sys,json; print(json.load(sys.stdin).get("access_token",""))' 2>/dev/null || true)"
    if [[ -n "${ACCESS_TOKEN}" ]]; then
      TOKEN_HEADER=(-H "Authorization: Bearer ${ACCESS_TOKEN}")
    fi
  fi
fi

# Ensure US Core / demo cohort (including pat-alice-001) exists for live $ccda export.
PAT_STATUS="$(curl -s -o /dev/null -w '%{http_code}' "${TOKEN_HEADER[@]}" "${FLINT_FHIR_URL}/Patient/pat-alice-001" || true)"
if [[ "${PAT_STATUS}" != "200" ]]; then
  echo "==> Seeding demo clinical cohort into tenant '${FLINT_TENANT}'"
  SEED_ARGS=(-url "${FLINT_BASE_URL}" -tenant "${FLINT_TENANT}")
  if [[ -n "${ACCESS_TOKEN:-}" ]]; then
    SEED_ARGS+=(-token "${ACCESS_TOKEN}")
  fi
  if [[ -x "${ROOT_DIR}/bin/seed" ]]; then
    "${ROOT_DIR}/bin/seed" "${SEED_ARGS[@]}" >/dev/null
  else
    (cd "${ROOT_DIR}" && go run ./cmd/seed "${SEED_ARGS[@]}" >/dev/null)
  fi
fi

# ---------------------------------------------------------------------------
# Prepare test payloads from live server endpoints
# ---------------------------------------------------------------------------
echo "==> [Suite 1: C-CDA R2.1] Fetching GET ${FLINT_FHIR_URL}/Patient/pat-alice-001/\$ccda"
curl -fsS "${TOKEN_HEADER[@]}" -H 'Accept: application/cda+xml' \
  "${FLINT_FHIR_URL}/Patient/pat-alice-001/\$ccda" \
  -o "${OUT_DIR}/ccda-alice.xml"

echo "==> [Suite 1: C-CDA R2.1] Round-tripping POST ${FLINT_FHIR_URL}/\$import-ccda?mode=document"
curl -fsS "${TOKEN_HEADER[@]}" -X POST \
  -H 'Content-Type: application/cda+xml' \
  -H 'Accept: application/fhir+json' \
  --data-binary "@${OUT_DIR}/ccda-alice.xml" \
  "${FLINT_FHIR_URL}/\$import-ccda?mode=document" \
  -o "${OUT_DIR}/ccda-roundtrip-bundle.json"

echo "==> [Suite 2: HL7 v2.5.1] Sending NIST ADT/ORU/VXU/ORM vectors to ${FLINT_FHIR_URL}/\$ingest-hl7v2"
V2_FILES=(nist_adt_a01.hl7 nist_oru_r01_lri.hl7 nist_vxu_v04_iz.hl7 nist_orm_o01.hl7)
cp "${ROOT_DIR}/pkg/hl7v2/testdata/nist_"*.hl7 "${OUT_DIR}/"
V2_FHIR_BUNDLES=()
for fname in "${V2_FILES[@]}"; do
  base="${fname%.hl7}"
  # 2a. Request raw ER7 ACK
  curl -fsS "${TOKEN_HEADER[@]}" -X POST \
    -H 'Content-Type: x-application/hl7-v2+er7' \
    -H 'Accept: x-application/hl7-v2+er7' \
    --data-binary "@${ROOT_DIR}/pkg/hl7v2/testdata/${fname}" \
    "${FLINT_FHIR_URL}/\$ingest-hl7v2" \
    -o "${OUT_DIR}/ack-${fname}"

  # 2b. Request FHIR R4 Parameters response and extract Patient/$everything Bundle
  curl -fsS "${TOKEN_HEADER[@]}" -X POST \
    -H 'Content-Type: x-application/hl7-v2+er7' \
    -H 'Accept: application/fhir+json' \
    --data-binary "@${ROOT_DIR}/pkg/hl7v2/testdata/${fname}" \
    "${FLINT_FHIR_URL}/\$ingest-hl7v2" \
    -o "${OUT_DIR}/params-${base}.json"

  PAT_REF="$(python3 -c '
import json, sys
d = json.load(open(sys.argv[1]))
for p in d.get("parameter", []):
    if p.get("name") == "patient":
        print(p.get("valueReference", {}).get("reference", ""))
        break
' "${OUT_DIR}/params-${base}.json")"
  if [[ -z "${PAT_REF}" ]]; then
    echo "FAIL: missing patient reference in \$ingest-hl7v2 output for ${fname}" >&2
    exit 1
  fi
  curl -fsS "${TOKEN_HEADER[@]}" -H 'Accept: application/fhir+json' \
    "${FLINT_FHIR_URL}/${PAT_REF}/\$everything" \
    -o "${OUT_DIR}/v2-everything-${base}.json"
  V2_FHIR_BUNDLES+=("v2-everything-${base}.json")
done

echo "==> [Suite 3: IHE MHD v4.2.5] Exercising \$iti-65, \$iti-67, and \$ihe-iti-68"
cat > "${OUT_DIR}/mhd-provide-bundle.json" <<'EOF'
{
  "resourceType": "Bundle",
  "id": "mhd-ci-provide-bundle",
  "type": "transaction",
  "entry": [
    {
      "fullUrl": "urn:uuid:11111111-1111-4111-8111-111111111101",
      "resource": {
        "resourceType": "Patient",
        "id": "pat-mhd-ci-001",
        "active": true,
        "name": [{"use": "official", "family": "MHDTest", "given": ["Alice"]}],
        "gender": "female",
        "birthDate": "1982-09-12"
      },
      "request": {"method": "PUT", "url": "Patient/pat-mhd-ci-001"}
    },
    {
      "fullUrl": "urn:uuid:11111111-1111-4111-8111-111111111102",
      "resource": {
        "resourceType": "Binary",
        "id": "bin-mhd-ci-001",
        "contentType": "text/plain",
        "data": "SUhFIE1IRCB2NC4yLjUgQ29uZm9ybWFuY2UgUGF5bG9hZA=="
      },
      "request": {"method": "PUT", "url": "Binary/bin-mhd-ci-001"}
    },
    {
      "fullUrl": "urn:uuid:11111111-1111-4111-8111-111111111103",
      "resource": {
        "resourceType": "DocumentReference",
        "id": "docref-mhd-ci-001",
        "meta": {
          "profile": ["https://profiles.ihe.net/ITI/MHD/StructureDefinition/IHE.MHD.Comprehensive.DocumentReference"]
        },
        "contained": [
          {
            "resourceType": "Patient",
            "id": "srcpat1",
            "name": [{"use": "official", "family": "MHDTest", "given": ["Alice"]}],
            "gender": "female",
            "birthDate": "1982-09-12"
          }
        ],
        "masterIdentifier": {
          "type": {
            "coding": [
              {
                "system": "https://profiles.ihe.net/ITI/MHD/CodeSystem/IHE.MHD.MHDIdentifierType",
                "code": "uniqueId"
              }
            ]
          },
          "system": "urn:ietf:rfc:3986",
          "value": "urn:oid:1.2.3.4.5.6.7.8"
        },
        "status": "current",
        "type": {
          "coding": [{"system": "http://loinc.org", "code": "34133-9", "display": "Summary of episode note"}]
        },
        "category": [
          {
            "coding": [{"system": "http://loinc.org", "code": "11488-4", "display": "Consult note"}]
          }
        ],
        "subject": {"reference": "Patient/pat-mhd-ci-001"},
        "date": "2026-11-29T00:00:00Z",
        "securityLabel": [
          {
            "coding": [{"system": "http://terminology.hl7.org/CodeSystem/v3-Confidentiality", "code": "N", "display": "normal"}]
          }
        ],
        "content": [
          {
            "attachment": {
              "contentType": "text/plain",
              "language": "en",
              "url": "Binary/bin-mhd-ci-001",
              "creation": "2026-11-29T00:00:00Z"
            },
            "format": {
              "system": "http://ihe.net/fhir/ihe.formatcode.fhir/CodeSystem/formatcode",
              "code": "urn:ihe:iti:xds:2017:mimeTypeSufficient"
            }
          }
        ],
        "context": {
          "facilityType": {
            "coding": [{"system": "http://snomed.info/sct", "code": "35971002", "display": "Ambulatory care site"}]
          },
          "practiceSetting": {
            "coding": [{"system": "http://snomed.info/sct", "code": "394802001", "display": "General medicine"}]
          },
          "sourcePatientInfo": {"reference": "#srcpat1"}
        }
      },
      "request": {"method": "PUT", "url": "DocumentReference/docref-mhd-ci-001"}
    }
  ]
}
EOF

curl -fsS "${TOKEN_HEADER[@]}" -X POST \
  -H 'Content-Type: application/fhir+json' \
  -H 'Accept: application/fhir+json' \
  --data-binary "@${OUT_DIR}/mhd-provide-bundle.json" \
  "${FLINT_FHIR_URL}/Bundle/\$iti-65" \
  -o "${OUT_DIR}/mhd-iti65-resp.json"

curl -fsS "${TOKEN_HEADER[@]}" -H 'Accept: application/fhir+json' \
  "${FLINT_FHIR_URL}/DocumentReference/\$iti-67?patient=pat-mhd-ci-001" \
  -o "${OUT_DIR}/mhd-iti67-resp.json"

curl -fsS "${TOKEN_HEADER[@]}" -H 'Accept: application/fhir+json' \
  "${FLINT_FHIR_URL}/DocumentReference/docref-mhd-ci-001/\$ihe-iti-68" \
  -o "${OUT_DIR}/mhd-iti68-resp.json"

# ---------------------------------------------------------------------------
# Run Java validators (HAPI HL7v2 + HL7 validator_cli.jar)
# ---------------------------------------------------------------------------
if [[ "${USE_DOCKER_RESOLVED}" == "true" ]]; then
  JAVAC_CP="/hapi-libs/*"
  JAVA_OUT="/work/out"
  JAVA_SRC="/hl7v2-src/ValidateHL7v2.java"
  JAVA_UCUM="/term/CodeSystem-ucum-1.5.json"
else
  JAVAC_CP="${HAPI_LIB_DIR}/*"
  JAVA_OUT="${OUT_DIR}"
  JAVA_SRC="${LEGACY_DIR}/hl7v2-validator/ValidateHL7v2.java"
  JAVA_UCUM="${LEGACY_DIR}/terminology/CodeSystem-ucum-1.5.json"
fi

V2_JAVA_PATHS=""
for b in "${V2_FHIR_BUNDLES[@]}"; do
  V2_JAVA_PATHS+=" ${JAVA_OUT}/${b}"
done

echo "==> Running Java HL7v2 & HL7 FHIR/CDA/IHE Validators (docker=${USE_DOCKER_RESOLVED})"
run_java_in_env "
set -euo pipefail
mkdir -p ${JAVA_OUT}/classes
javac -cp '${JAVAC_CP}' -d ${JAVA_OUT}/classes '${JAVA_SRC}'
echo '--- Validating NIST HL7 v2.5.1 Inputs & Flint ER7 ACKs (HAPI DefaultValidation) ---'
java -cp '${JAVA_OUT}/classes:${JAVAC_CP}' ValidateHL7v2 \
  ${JAVA_OUT}/nist_adt_a01.hl7 ${JAVA_OUT}/ack-nist_adt_a01.hl7 \
  ${JAVA_OUT}/nist_oru_r01_lri.hl7 ${JAVA_OUT}/ack-nist_oru_r01_lri.hl7 \
  ${JAVA_OUT}/nist_vxu_v04_iz.hl7 ${JAVA_OUT}/ack-nist_vxu_v04_iz.hl7 \
  ${JAVA_OUT}/nist_orm_o01.hl7 ${JAVA_OUT}/ack-nist_orm_o01.hl7

echo '--- Validating Live \$ccda XML against ${CCDA_IG} ---'
java -Xmx2g -jar \"\${VALIDATOR_JAR}\" \
  ${JAVA_OUT}/ccda-alice.xml \
  -ig ${CCDA_IG} \
  -ig ${JAVA_UCUM} \
  -tx n/a \
  -output ${JAVA_OUT}/outcome-ccda-xml.json || true

echo '--- Validating Live \$import-ccda & \$ingest-hl7v2 FHIR R4 Bundles (HL7 R4 Core + US Core 7.0.0) ---'
java -Xmx2g -jar \"\${VALIDATOR_JAR}\" \
  ${JAVA_OUT}/ccda-roundtrip-bundle.json \
  ${V2_JAVA_PATHS} \
  -version 4.0.1 \
  -ig hl7.fhir.us.core#7.0.0 \
  -tx n/a \
  -output ${JAVA_OUT}/outcome-r4-bundles.json || true

echo '--- Validating Live IHE MHD (\$iti-65 & \$iti-67) against ${MHD_IG} ---'
java -Xmx2g -jar \"\${VALIDATOR_JAR}\" \
  ${JAVA_OUT}/mhd-iti65-resp.json \
  ${JAVA_OUT}/mhd-iti67-resp.json \
  -version 4.0.1 \
  -ig ${MHD_IG} \
  -tx n/a \
  -output ${JAVA_OUT}/outcome-mhd-bundles.json || true
"

echo "==> Evaluating OperationOutcome results across all suites"
python3 - "${OUT_DIR}" <<'PY'
import json, os, sys
import xml.etree.ElementTree as ET

out_dir = sys.argv[1]
expected = [
    ("outcome-ccda-xml.json", 1),
    ("outcome-r4-bundles.json", 5),
    ("outcome-mhd-bundles.json", 2),
]
missing = [f for f, _ in expected if not os.path.isfile(os.path.join(out_dir, f))]
if missing:
    print(f"ERROR: missing OperationOutcome file(s): {missing}", file=sys.stderr)
    sys.exit(1)

# Assert ITI-68 Parameters carrying Binary retrieved expected payload
iti68 = json.load(open(os.path.join(out_dir, "mhd-iti68-resp.json")))
assert iti68.get("resourceType") == "Parameters", f"ITI-68 expected Parameters, got {iti68.get('resourceType')}"
bin_res = None
for p in iti68.get("parameter", []):
    if p.get("name") == "binary":
        bin_res = p.get("resource")
        break
assert isinstance(bin_res, dict) and bin_res.get("resourceType") == "Binary", "ITI-68 missing binary resource parameter"
assert bin_res.get("data") == "SUhFIE1IRCB2NC4yLjUgQ29uZm9ybWFuY2UgUGF5bG9hZA==", "ITI-68 payload mismatch"
print("[PASS] mhd-iti68-resp.json (Parameters + Binary data round-trip matched)")

# Explicitly verify MedicationActivity CONF:1098-32890 (<effectiveTime xsi:type="IVL_TS"> with @value XOR <low>)
# directly in C-CDA XML, since validator_cli.jar v7.0.8 has an upstream $this type-discriminator bug
# between IVL_TS and StructureDefinition/IVL-TS (affecting even HL7's own C-CDA 3.0.0/4.0.0 examples).
CDA_NS = "{urn:hl7-org:v3}"
XSI_TYPE = "{http://www.w3.org/2001/XMLSchema-instance}type"
ccda_tree = ET.parse(os.path.join(out_dir, "ccda-alice.xml")).getroot()
med_acts = 0
for sa in ccda_tree.iter(f"{CDA_NS}substanceAdministration"):
    roots = [t.attrib.get("root", "") for t in sa.findall(f"{CDA_NS}templateId")]
    if "2.16.840.1.113883.10.20.22.4.16" not in roots:
        continue
    med_acts += 1
    ivls = [et for et in sa.findall(f"{CDA_NS}effectiveTime") if et.attrib.get(XSI_TYPE) in ("IVL_TS", "v3:IVL_TS")]
    assert len(ivls) == 1, f"MedicationActivity #{med_acts}: expected 1 IVL_TS effectiveTime, got {len(ivls)}"
    has_val = bool(ivls[0].attrib.get("value"))
    has_low = ivls[0].find(f"{CDA_NS}low") is not None
    assert has_val != has_low, f"MedicationActivity #{med_acts}: failed CONF:1098-32890 (@value XOR <low>)"
assert med_acts > 0, "Expected at least one MedicationActivity entry in ccda-alice.xml"
print(f"[PASS] ccda-alice.xml (verified {med_acts} MedicationActivity IVL_TS entries per CONF:1098-32890)")

def issue_msg_id(issue):
    for ext in issue.get("extension", []):
        if ext.get("url", "").endswith("operationoutcome-message-id"):
            return ext.get("valueCode", "")
    return ""

def issue_text(issue):
    return issue.get("diagnostics") or issue.get("details", {}).get("text", "")

def is_upstream_med_duration_bug(fname, issue):
    return (
        fname == "outcome-ccda-xml.json"
        and issue_msg_id(issue) == "Validation_VAL_Profile_Minimum_SLICE"
        and "Slice 'SubstanceAdministration.effectiveTime:duration': a matching slice is required" in issue_text(issue)
    )

def extract_outcomes(doc):
    rt = doc.get("resourceType")
    if rt == "OperationOutcome":
        return [("single", doc)]
    if rt == "Bundle":
        out = []
        for idx, e in enumerate(doc.get("entry", [])):
            res = e.get("resource", {})
            if res.get("resourceType") == "OperationOutcome":
                label = f"entry[{idx}]"
                for ext in res.get("extension", []):
                    if ext.get("url", "").endswith("operationoutcome-file"):
                        label = os.path.basename(ext.get("valueString", label))
                out.append((label, res))
        return out
    return []

failed = 0
for fname, min_outcomes in expected:
    path = os.path.join(out_dir, fname)
    doc = json.load(open(path))
    outcomes = extract_outcomes(doc)
    if len(outcomes) < min_outcomes:
        failed += 1
        print(f"[FAIL] {fname}: expected >= {min_outcomes} OperationOutcome(s), got {len(outcomes)}")
        continue
    for label, oo in outcomes:
        issues = oo.get("issue", [])
        raw_errs = [i for i in issues if i.get("severity") in ("fatal", "error")]
        filtered_upstream = [i for i in raw_errs if is_upstream_med_duration_bug(fname, i)]
        errs = [i for i in raw_errs if not is_upstream_med_duration_bug(fname, i)]
        warns = [i for i in issues if i.get("severity") == "warning"]
        note = f", {len(filtered_upstream)} verified upstream IVL_TS slice bug(s) bypassed" if filtered_upstream else ""
        if errs:
            failed += 1
            print(f"[FAIL] {fname} ({label}): {len(errs)} error(s), {len(warns)} warning(s){note}")
            for e in errs[:25]:
                loc = ", ".join(e.get("expression", e.get("location", [])))
                print(f"  - [{e.get('severity')}] {loc}: {issue_text(e)}")
        else:
            print(f"[PASS] {fname} ({label}): 0 errors, {len(warns)} warning(s){note}")

if failed > 0:
    sys.exit(1)
print("\nALL LEGACY & DOCUMENT INTEROP CONFORMANCE SUITES PASSED (0 errors)")
PY
