#!/usr/bin/env bash
set -euo pipefail

# Official AEGIS Touchstone Conformance Runner for Flint:
#   1. Unit tests for Touchstone REST API client (mock Touchstone API: /authenticate, /testExecution)
#   2. Local execution of all TestScript suites (server/testdata/testscripts-r4/ts-*.json)
#   3. HL7 Java validator_cli.jar v7.0.8 R4 schema verification of ts-09..ts-12 TestScripts + all TestReports
#   4. Optional live AEGIS Touchstone Cloud execution when TOUCHSTONE_TEST_SETUP & credentials are provided

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TOUCHSTONE_DIR="${ROOT_DIR}/deploy/touchstone"
FLINT_BASE_URL="${FLINT_BASE_URL:-http://127.0.0.1:18080}"
FLINT_BASE_URL="${FLINT_BASE_URL%/}"
WORK_DIR="${WORK_DIR:-/tmp/flint-touchstone}"
OUT_DIR="${OUT_DIR:-${WORK_DIR}/out}"
VALIDATOR_JAR="${VALIDATOR_JAR:-/tmp/flint-tx-tests/validator_cli.jar}"
FHIR_CACHE_DIR="${FHIR_CACHE_DIR:-/tmp/flint-tx-tests/fhir-cache}"
USE_DOCKER="${USE_DOCKER:-auto}"

mkdir -p "${WORK_DIR}" "${OUT_DIR}" "${FHIR_CACHE_DIR}"

echo "==> Running Touchstone REST API client unit tests"
python3 -m unittest discover -s "${TOUCHSTONE_DIR}" -p 'test_*.py' -v

echo "==> Verifying Flint readiness at ${FLINT_BASE_URL}"
curl -fsS "${FLINT_BASE_URL}/readyz" >/dev/null

RUN_SUFFIX="${TOUCHSTONE_RUN_ID:-$$}"
echo "==> Executing TestScript corpus (ts-01..ts-12) against live Flint server"
python3 "${TOUCHSTONE_DIR}/touchstone_client.py" \
  --mode local \
  --flint-base-url "${FLINT_BASE_URL}" \
  --scripts-dir "${ROOT_DIR}/server/testdata/testscripts-r4" \
  --tenant-prefix "touchstone-local-${RUN_SUFFIX}" \
  --out-dir "${OUT_DIR}"

if [[ ! -f "${VALIDATOR_JAR}" ]]; then
  echo "==> Downloading HL7 validator_cli.jar v7.0.8 to ${VALIDATOR_JAR}"
  mkdir -p "$(dirname "${VALIDATOR_JAR}")"
  curl -fsSL -o "${VALIDATOR_JAR}" \
    https://github.com/hapifhir/org.hl7.fhir.core/releases/download/7.0.8/validator_cli.jar
fi

resolve_use_docker() {
  if [[ "${USE_DOCKER}" == "auto" ]]; then
    if command -v java >/dev/null 2>&1 && java -version 2>&1 | grep -Eq '"(1[789]|2[0-9]|3[0-9])\.'; then
      echo "false"
    else
      echo "true"
    fi
  else
    echo "${USE_DOCKER}"
  fi
}

USE_DOCKER_RESOLVED="$(resolve_use_docker)"

# Stage ts-09..ts-12 scripts into OUT_DIR for a single batched validator_cli.jar run
cp "${ROOT_DIR}/server/testdata/testscripts-r4"/ts-09*.json \
   "${ROOT_DIR}/server/testdata/testscripts-r4"/ts-10*.json \
   "${ROOT_DIR}/server/testdata/testscripts-r4"/ts-11*.json \
   "${ROOT_DIR}/server/testdata/testscripts-r4"/ts-12*.json \
   "${OUT_DIR}/"

VAL_ARGS=()
for f in "${OUT_DIR}"/ts-*.json "${OUT_DIR}"/report-*.json; do
  if [[ "${USE_DOCKER_RESOLVED}" == "true" ]]; then
    VAL_ARGS+=("/work/out/$(basename "${f}")")
  else
    VAL_ARGS+=("${f}")
  fi
done

echo "==> Validating TestScripts (ts-09..ts-12) and all TestReports via HL7 validator_cli.jar (docker=${USE_DOCKER_RESOLVED})"
if [[ "${USE_DOCKER_RESOLVED}" == "true" ]]; then
  val_dir="$(cd "$(dirname "${VALIDATOR_JAR}")" && pwd)"
  val_name="$(basename "${VALIDATOR_JAR}")"
  out_abs="$(cd "${OUT_DIR}" && pwd)"
  cache_abs="$(cd "${FHIR_CACHE_DIR}" && pwd)"
  docker run --rm \
    -v "${val_dir}:/validator:ro" \
    -v "${out_abs}:/work/out" \
    -v "${cache_abs}:/root/.fhir" \
    eclipse-temurin:21-jdk \
    java -Xmx2g -jar "/validator/${val_name}" \
      "${VAL_ARGS[@]}" \
      -version 4.0.1 \
      -tx n/a \
      -output /work/out/outcome-touchstone.json || true
else
  java -Xmx2g -jar "${VALIDATOR_JAR}" \
    "${VAL_ARGS[@]}" \
    -version 4.0.1 \
    -tx n/a \
    -output "${OUT_DIR}/outcome-touchstone.json" || true
fi

python3 - "${OUT_DIR}/outcome-touchstone.json" "${#VAL_ARGS[@]}" <<'PY'
import json, os, sys

path = sys.argv[1]
expected_count = int(sys.argv[2])
if not os.path.isfile(path):
    print(f"ERROR: missing {path}", file=sys.stderr)
    sys.exit(1)

with open(path, encoding="utf-8") as f:
    doc = json.load(f)
entries = doc.get("entry", []) if doc.get("resourceType") == "Bundle" else [{"resource": doc}]
if len(entries) < expected_count:
    print(f"ERROR: expected >= {expected_count} OperationOutcomes, got {len(entries)}", file=sys.stderr)
    sys.exit(1)

failed = 0
for idx, e in enumerate(entries):
    oo = e.get("resource", {})
    if oo.get("resourceType") != "OperationOutcome":
        continue
    label = f"entry[{idx}]"
    for ext in oo.get("extension", []):
        if ext.get("url", "").endswith("operationoutcome-file"):
            label = os.path.basename(ext.get("valueString", label))
    issues = oo.get("issue", [])
    errs = [i for i in issues if i.get("severity") in ("fatal", "error")]
    warns = [i for i in issues if i.get("severity") == "warning"]
    if errs:
        failed += 1
        print(f"[FAIL] {label}: {len(errs)} error(s), {len(warns)} warning(s)")
        for err in errs[:20]:
            loc = ", ".join(err.get("expression", err.get("location", [])))
            msg = err.get("diagnostics") or err.get("details", {}).get("text", "")
            print(f"  - [{err.get('severity')}] {loc}: {msg}")
    else:
        print(f"[PASS] {label}: 0 errors, {len(warns)} warning(s)")

if failed > 0:
    sys.exit(1)
print(f"\nALL {len(entries)} TESTSCRIPT & TESTREPORT RESOURCES VALIDATED (0 errors)")
PY

if [[ -n "${TOUCHSTONE_TEST_SETUP:-}" ]] && { [[ -n "${TOUCHSTONE_API_KEY:-}" ]] || { [[ -n "${TOUCHSTONE_USERNAME:-}" ]] && [[ -n "${TOUCHSTONE_PASSWORD:-}" ]]; }; }; then
  echo "==> Executing live AEGIS Touchstone Cloud Test Setup: ${TOUCHSTONE_TEST_SETUP}"
  python3 "${TOUCHSTONE_DIR}/touchstone_client.py" \
    --mode cloud \
    --test-setup "${TOUCHSTONE_TEST_SETUP}" \
    --out-dir "${OUT_DIR}"
else
  echo "==> Skipping Touchstone Cloud API run (TOUCHSTONE_TEST_SETUP / credentials not set)"
fi
