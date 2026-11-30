#!/usr/bin/env bash
set -euo pipefail

# Official HL7 Terminology Ecosystem Conformance Runner (validator_cli.jar txTests)
# Works both in CI (native Java 21 + http://127.0.0.1:18080/fhir/r4/demo)
# and locally (Docker eclipse-temurin:21-jre + http://host.docker.internal:18080/fhir/r4/demo).

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
FLINT_TX_URL="${FLINT_TX_URL:-http://127.0.0.1:18080/fhir/r4/demo}"
VALIDATOR_JAR="${VALIDATOR_JAR:-/tmp/flint-tx-tests/validator_cli.jar}"
TX_OUTPUT_DIR="${TX_OUTPUT_DIR:-/tmp/flint-tx-tests/out}"
TX_EXTERNALS="${TX_EXTERNALS:-${ROOT_DIR}/deploy/tx-tests/externals.json}"
TX_MODE="${TX_MODE:-general}"
TX_TEST_VERSION="${TX_TEST_VERSION:-current}"
FHIR_CACHE_DIR="${FHIR_CACHE_DIR:-/tmp/flint-tx-tests/fhir-cache}"
USE_DOCKER="${USE_DOCKER:-auto}"

# Comma-separated list of suites; defaults to all verified Tier 1 conformance suites.
DEFAULT_SUITES="metadata,simple-cases,case,exclude,errors,properties,inactive,deprecated,notSelectable,batch,closure,parameters,known-properties,regex-bad,default-valueset-version,translate,translate2,other,fragment,big"
TX_SUITES="${TX_SUITES:-${DEFAULT_SUITES}}"

if [[ ! -f "${VALIDATOR_JAR}" ]]; then
  echo "error: VALIDATOR_JAR not found at ${VALIDATOR_JAR}" >&2
  exit 1
fi

run_validator_cmd() {
  local suite="$1"
  local suite_out="${TX_OUTPUT_DIR}/${suite}"
  mkdir -p "${suite_out}"

  local args=(
    txTests
    -tx "${FLINT_TX_URL}"
    -ssrf-protection-enabled=false
    -authorise-non-conformant-tx-servers
    -test-version "${TX_TEST_VERSION}"
    -mode "${TX_MODE}"
    -suite "${suite}"
  )

  if [[ -f "${TX_EXTERNALS}" ]] && [[ -s "${TX_EXTERNALS}" ]]; then
    args+=(-externals "${TX_EXTERNALS}")
  fi

  local use_docker_resolved="${USE_DOCKER}"
  if [[ "${use_docker_resolved}" == "auto" ]]; then
    if command -v java >/dev/null 2>&1 && java -version 2>&1 | grep -Eq '"(1[789]|2[0-9]|3[0-9])\.'; then
      use_docker_resolved="false"
    else
      use_docker_resolved="true"
    fi
  fi

  if [[ "${use_docker_resolved}" == "true" ]]; then
    local work_dir
    work_dir="$(cd "$(dirname "${VALIDATOR_JAR}")" && pwd)"
    local jar_name
    jar_name="$(basename "${VALIDATOR_JAR}")"
    mkdir -p "${FHIR_CACHE_DIR}"
    local ext_mount=()
    local ext_container=""
    if [[ -f "${TX_EXTERNALS}" ]]; then
      local ext_abs
      ext_abs="$(cd "$(dirname "${TX_EXTERNALS}")" && pwd)/$(basename "${TX_EXTERNALS}")"
      ext_mount=(-v "${ext_abs}:/work/externals.json:ro")
      ext_container="/work/externals.json"
      # Replace last externals arg with container path
      for i in "${!args[@]}"; do
        if [[ "${args[$i]}" == "${TX_EXTERNALS}" ]]; then
          args[$i]="${ext_container}"
        fi
      done
    fi
    local out_abs
    out_abs="$(cd "${suite_out}" && pwd)"
    docker run --rm --add-host=host.docker.internal:host-gateway \
      -v "${work_dir}:/work" \
      -v "${out_abs}:/work/suite-out" \
      -v "${FHIR_CACHE_DIR}:/root/.fhir" \
      "${ext_mount[@]}" \
      eclipse-temurin:21-jre \
      java -jar "/work/${jar_name}" "${args[@]}" -output /work/suite-out
  else
    java -jar "${VALIDATOR_JAR}" "${args[@]}" -output "${suite_out}"
  fi
}

mkdir -p "${TX_OUTPUT_DIR}"
failed_suites=()
IFS=',' read -ra SUITES_ARR <<< "${TX_SUITES}"

for suite in "${SUITES_ARR[@]}"; do
  suite="$(echo "${suite}" | xargs)"
  [[ -z "${suite}" ]] && continue
  echo "================================================================"
  echo "Running txTests suite: ${suite}"
  echo "================================================================"
  if ! run_validator_cmd "${suite}"; then
    echo "FAIL: suite ${suite} exited non-zero"
    failed_suites+=("${suite}")
  else
    # Also inspect report.json for any non-pass test results
    if [[ -f "${TX_OUTPUT_DIR}/${suite}/report.json" ]] && command -v python3 >/dev/null 2>&1; then
      if ! python3 - "${TX_OUTPUT_DIR}/${suite}/report.json" "${suite}" <<'PY'
import json, sys
path, suite = sys.argv[1], sys.argv[2]
with open(path) as f:
    r = json.load(f)
tests = r.get("test", [])
fails = []
passes = 0
for t in tests:
    res = t.get("result")
    if not res:
        for act in t.get("action", []):
            ass = act.get("assert") or act.get("operation") or {}
            if ass.get("result"):
                res = ass.get("result")
    if res in ("pass", "skip"):
        passes += 1
    elif res is not None:
        fails.append((t.get("name"), res))
print(f"Suite {suite}: {passes} passed, {len(fails)} failed")
if fails:
    for name, res in fails[:20]:
        print(f"  FAIL: {name} -> {res}")
    sys.exit(1)
PY
      then
        failed_suites+=("${suite}")
      fi
    fi
  fi
done

if (( ${#failed_suites[@]} > 0 )); then
  echo "ERROR: Failing suites: ${failed_suites[*]}" >&2
  exit 1
fi

echo "ALL txTests SUITES PASSED (${TX_SUITES})"
