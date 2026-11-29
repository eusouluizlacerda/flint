#!/usr/bin/env bash
set -euo pipefail

# Headless HL7 Inferno Conformance Runner (37 Official HL7 / ONC / CMS-0057-F / USCDI+ / UDAP Suites
# + 2 HL7 AU Core v1.0.0/v2.0.0 Suites in deploy/inferno/run-au-core.sh = 39 Total Suites)
# (ONC (g)(10) HTI-1 + Service Base URL + US Core v5.0.1/v6.1.0/v7.0.0/v8.0.0 + UDAP v1.0.0 + Da Vinci CRD v2.0.1/v2.2.1 +
#  Da Vinci DTR v2.0.1/v2.2.0 + Da Vinci PAS v2.2.1 + Da Vinci PDex v2.0.0 + CARIN BB v1.1.0/v2.0.0 + SMART Brands + SMART STU2/STU2.2 +
#  Plan-Net v1.1.0 + USDF v2.0.1 + IPS v1.1.0 + IPA v1.0.0 + Subscriptions R5 Backport + Bulk Data v2.0.0)
#
# Runs official HL7 Inferno Ruby test suites directly against a live Flint server
# without requiring Docker, Redis, Sidekiq, or a 2 GB Java validator container.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
HEADLESS_DIR="${SCRIPT_DIR}/headless"

FLINT_BASE_URL="${FLINT_BASE_URL:-http://127.0.0.1:8080}"
FLINT_BASE_URL="${FLINT_BASE_URL%/}"
FLINT_TENANT="${FLINT_TENANT:-demo}"
FLINT_FHIR_URL="${FLINT_FHIR_URL:-${FLINT_BASE_URL}/fhir/r4/${FLINT_TENANT}}"
INFERNO_ARTIFACTS_DIR="${INFERNO_ARTIFACTS_DIR:-${REPO_ROOT}/artifacts/inferno}"
VALIDATOR_BRIDGE_PORT="${VALIDATOR_BRIDGE_PORT:-14568}"
INFERNO_DISABLE_TLS_TEST="${INFERNO_DISABLE_TLS_TEST:-true}"
INFERNO_ONLY_SUITES="${INFERNO_ONLY_SUITES:-}"

CURL_TLS_ARGS=()
if [[ -n "${CURL_CA_BUNDLE:-}" ]]; then
  CURL_TLS_ARGS=(--cacert "${CURL_CA_BUNDLE}")
elif [[ -n "${SSL_CERT_FILE:-}" ]]; then
  CURL_TLS_ARGS=(--cacert "${SSL_CERT_FILE}")
fi

mkdir -p "${INFERNO_ARTIFACTS_DIR}" "${HEADLESS_DIR}/data"

BRIDGE_PID=""
cleanup() {
  if [[ -n "${BRIDGE_PID}" ]]; then
    kill "${BRIDGE_PID}" 2>/dev/null || true
    wait "${BRIDGE_PID}" 2>/dev/null || true
  fi
}
trap cleanup EXIT

echo "==> Verifying Flint readiness & SMART v2 discovery at ${FLINT_FHIR_URL}"
curl -fsS "${CURL_TLS_ARGS[@]}" "${FLINT_BASE_URL}/readyz" >/dev/null
SMART_CFG="$(curl -fsS "${CURL_TLS_ARGS[@]}" "${FLINT_FHIR_URL}/.well-known/smart-configuration")"
TOKEN_URL="$(ruby -rjson -e 'puts JSON.parse(STDIN.read).fetch("token_endpoint")' <<< "${SMART_CFG}")"

echo "==> Minting SMART v2 system/*.cruds access token from ${TOKEN_URL}"
TOKEN_RESP="$(curl -fsS "${CURL_TLS_ARGS[@]}" -X POST "${TOKEN_URL}" \
  -H 'Content-Type: application/x-www-form-urlencoded' \
  --data-urlencode 'grant_type=client_credentials' \
  --data-urlencode 'client_id=inferno-headless-seed' \
  --data-urlencode 'scope=system/*.cruds')"
ACCESS_TOKEN="$(ruby -rjson -e 'puts JSON.parse(STDIN.read).fetch("access_token")' <<< "${TOKEN_RESP}")"

if [[ -z "${INFERNO_PATIENT_IDS:-}" ]]; then
  PAT_Check="$(curl -fs "${CURL_TLS_ARGS[@]}" -H "Authorization: Bearer ${ACCESS_TOKEN}" "${FLINT_FHIR_URL}/Patient/pat-alice-001" || true)"
  if [[ -z "${PAT_Check}" ]] || ! grep -q '"pat-alice-001"' <<< "${PAT_Check}"; then
    echo "==> Seeding 68-resource US Core v6.1.0/v7.0.0/v8.0.0 & HL7 IPA clinical cohort into tenant '${FLINT_TENANT}'"
    if [[ -x "${REPO_ROOT}/bin/seed" ]]; then
      "${REPO_ROOT}/bin/seed" -url "${FLINT_BASE_URL}" -tenant "${FLINT_TENANT}" -token "${ACCESS_TOKEN}"
    else
      (cd "${REPO_ROOT}" && go run ./cmd/seed -url "${FLINT_BASE_URL}" -tenant "${FLINT_TENANT}" -token "${ACCESS_TOKEN}")
    fi
  fi
  INFERNO_PATIENT_IDS="pat-alice-001,pat-robert-002,pat-elena-003"
fi

PLANNET_TENANT="${FLINT_PLANNET_TENANT:-plannet}"
FORMULARY_TENANT="${FLINT_FORMULARY_TENANT:-formulary}"
C4BB_TENANT="${FLINT_C4BB_TENANT:-c4bb}"
C4BB_V110_TENANT="${FLINT_C4BB_V110_TENANT:-c4bb110}"
PDEX_TENANT="${FLINT_PDEX_TENANT:-pdex}"
PAS_TENANT="${FLINT_PAS_TENANT:-pas}"
CPDS_TENANT="${FLINT_CPDS_TENANT:-cpds}"
USQC_TENANT="${FLINT_USQC_TENANT:-usqc}"
CCRR_TENANT="${FLINT_CCRR_TENANT:-ccrr}"
USCORE8_TENANT="${FLINT_USCORE8_TENANT:-uscore8}"
echo "==> Seeding Plan-Net, Formulary, CARIN BB, PDex, PAS, CPDS, US Quality Core, CCRR, & US Core v8.0.0 cohorts"
if [[ -x "${REPO_ROOT}/bin/seed" ]]; then
  "${REPO_ROOT}/bin/seed" -url "${FLINT_BASE_URL}" -tenant "${PLANNET_TENANT}" -suite plannet -token "${ACCESS_TOKEN}" >/dev/null
  "${REPO_ROOT}/bin/seed" -url "${FLINT_BASE_URL}" -tenant "${FORMULARY_TENANT}" -suite formulary -token "${ACCESS_TOKEN}" >/dev/null
  "${REPO_ROOT}/bin/seed" -url "${FLINT_BASE_URL}" -tenant "${C4BB_TENANT}" -suite c4bb -token "${ACCESS_TOKEN}" >/dev/null
  "${REPO_ROOT}/bin/seed" -url "${FLINT_BASE_URL}" -tenant "${C4BB_V110_TENANT}" -suite c4bb110 -token "${ACCESS_TOKEN}" >/dev/null
  "${REPO_ROOT}/bin/seed" -url "${FLINT_BASE_URL}" -tenant "${PDEX_TENANT}" -suite pdex -token "${ACCESS_TOKEN}" >/dev/null
  "${REPO_ROOT}/bin/seed" -url "${FLINT_BASE_URL}" -tenant "${PAS_TENANT}" -suite pas -token "${ACCESS_TOKEN}" >/dev/null
  "${REPO_ROOT}/bin/seed" -url "${FLINT_BASE_URL}" -tenant "${CPDS_TENANT}" -suite cpds -token "${ACCESS_TOKEN}" >/dev/null
  "${REPO_ROOT}/bin/seed" -url "${FLINT_BASE_URL}" -tenant "${USQC_TENANT}" -suite usqc -token "${ACCESS_TOKEN}" >/dev/null
  "${REPO_ROOT}/bin/seed" -url "${FLINT_BASE_URL}" -tenant "${CCRR_TENANT}" -suite ccrr -token "${ACCESS_TOKEN}" >/dev/null
  "${REPO_ROOT}/bin/seed" -url "${FLINT_BASE_URL}" -tenant "${USCORE8_TENANT}" -suite uscore8 -token "${ACCESS_TOKEN}" >/dev/null
else
  (cd "${REPO_ROOT}" && go run ./cmd/seed -url "${FLINT_BASE_URL}" -tenant "${PLANNET_TENANT}" -suite plannet -token "${ACCESS_TOKEN}" >/dev/null)
  (cd "${REPO_ROOT}" && go run ./cmd/seed -url "${FLINT_BASE_URL}" -tenant "${FORMULARY_TENANT}" -suite formulary -token "${ACCESS_TOKEN}" >/dev/null)
  (cd "${REPO_ROOT}" && go run ./cmd/seed -url "${FLINT_BASE_URL}" -tenant "${C4BB_TENANT}" -suite c4bb -token "${ACCESS_TOKEN}" >/dev/null)
  (cd "${REPO_ROOT}" && go run ./cmd/seed -url "${FLINT_BASE_URL}" -tenant "${C4BB_V110_TENANT}" -suite c4bb110 -token "${ACCESS_TOKEN}" >/dev/null)
  (cd "${REPO_ROOT}" && go run ./cmd/seed -url "${FLINT_BASE_URL}" -tenant "${PDEX_TENANT}" -suite pdex -token "${ACCESS_TOKEN}" >/dev/null)
  (cd "${REPO_ROOT}" && go run ./cmd/seed -url "${FLINT_BASE_URL}" -tenant "${PAS_TENANT}" -suite pas -token "${ACCESS_TOKEN}" >/dev/null)
  (cd "${REPO_ROOT}" && go run ./cmd/seed -url "${FLINT_BASE_URL}" -tenant "${CPDS_TENANT}" -suite cpds -token "${ACCESS_TOKEN}" >/dev/null)
  (cd "${REPO_ROOT}" && go run ./cmd/seed -url "${FLINT_BASE_URL}" -tenant "${USQC_TENANT}" -suite usqc -token "${ACCESS_TOKEN}" >/dev/null)
  (cd "${REPO_ROOT}" && go run ./cmd/seed -url "${FLINT_BASE_URL}" -tenant "${CCRR_TENANT}" -suite ccrr -token "${ACCESS_TOKEN}" >/dev/null)
  (cd "${REPO_ROOT}" && go run ./cmd/seed -url "${FLINT_BASE_URL}" -tenant "${USCORE8_TENANT}" -suite uscore8 -token "${ACCESS_TOKEN}" >/dev/null)
fi

cd "${HEADLESS_DIR}"

if ! bundle check >/dev/null 2>&1; then
  echo "==> Installing HL7 Inferno Ruby gems (inferno_core, us_core_test_kit, ipa_test_kit, smart_app_launch_test_kit, bulk_data_test_kit)"
  bundle install --jobs 4 --retry 3
fi

if [[ -z "${FHIR_RESOURCE_VALIDATOR_URL:-}" ]]; then
  echo "==> Starting Flint-backed HL7 Validator Wrapper bridge on 127.0.0.1:${VALIDATOR_BRIDGE_PORT}"
  VALIDATOR_BRIDGE_MODE="full" \
  FLINT_FHIR_URL="${FLINT_FHIR_URL}" \
  FLINT_VALIDATOR_TOKEN="${ACCESS_TOKEN}" \
  VALIDATOR_BRIDGE_PORT="${VALIDATOR_BRIDGE_PORT}" \
  bundle exec ruby "${HEADLESS_DIR}/validator_bridge.rb" > "${INFERNO_ARTIFACTS_DIR}/validator_bridge.log" 2>&1 &
  BRIDGE_PID=$!

  for _ in $(seq 1 30); do
    if curl -fsS "http://127.0.0.1:${VALIDATOR_BRIDGE_PORT}/health" >/dev/null 2>&1; then
      break
    fi
    sleep 0.25
  done
  curl -fsS "http://127.0.0.1:${VALIDATOR_BRIDGE_PORT}/health" >/dev/null
  export FHIR_RESOURCE_VALIDATOR_URL="http://127.0.0.1:${VALIDATOR_BRIDGE_PORT}"
else
  echo "==> Using external HL7 FHIR Resource Validator at ${FHIR_RESOURCE_VALIDATOR_URL}"
  if [[ -z "${FHIRPATH_URL:-}" ]]; then
    echo "==> Starting fhirpath-only helper bridge on 127.0.0.1:${VALIDATOR_BRIDGE_PORT} (/validate disabled)"
    VALIDATOR_BRIDGE_MODE="fhirpath-only" \
    FLINT_FHIR_URL="${FLINT_FHIR_URL}" \
    FLINT_VALIDATOR_TOKEN="${ACCESS_TOKEN}" \
    VALIDATOR_BRIDGE_PORT="${VALIDATOR_BRIDGE_PORT}" \
    bundle exec ruby "${HEADLESS_DIR}/validator_bridge.rb" > "${INFERNO_ARTIFACTS_DIR}/validator_bridge.log" 2>&1 &
    BRIDGE_PID=$!

    for _ in $(seq 1 30); do
      if curl -fsS "http://127.0.0.1:${VALIDATOR_BRIDGE_PORT}/health" >/dev/null 2>&1; then
        break
      fi
      sleep 0.25
    done
    curl -fsS "http://127.0.0.1:${VALIDATOR_BRIDGE_PORT}/health" >/dev/null
    export FHIRPATH_URL="http://127.0.0.1:${VALIDATOR_BRIDGE_PORT}"
  fi
fi
export FHIRPATH_URL="${FHIRPATH_URL:-${FHIR_RESOURCE_VALIDATOR_URL}}"

echo "==> Running Inferno SQLite schema migrations"
rm -f "${HEADLESS_DIR}/data/inferno_ci.db" "${HEADLESS_DIR}/data/inferno_ci.db-shm" "${HEADLESS_DIR}/data/inferno_ci.db-wal"
INFERNO_DB="${HEADLESS_DIR}/data/inferno_ci.db" ASYNC_JOBS="false" bundle exec inferno migrate >/dev/null

echo "==> Executing official HL7 Inferno suites against ${FLINT_FHIR_URL} (validator=${FHIR_RESOURCE_VALIDATOR_URL}, disable_tls_test=${INFERNO_DISABLE_TLS_TEST})"
INFERNO_DB="${HEADLESS_DIR}/data/inferno_ci.db" \
ASYNC_JOBS="false" \
INFERNO_DISABLE_TLS_TEST="${INFERNO_DISABLE_TLS_TEST}" \
INFERNO_ONLY_SUITES="${INFERNO_ONLY_SUITES}" \
VALIDATOR_BRIDGE_PORT="${VALIDATOR_BRIDGE_PORT}" \
FLINT_CDS_HOOKS_JKU_ALLOWLIST="${FLINT_CDS_HOOKS_JKU_ALLOWLIST:-http://127.0.0.1:14569/}" \
FLINT_BASE_URL="${FLINT_BASE_URL}" \
FLINT_TENANT="${FLINT_TENANT}" \
FLINT_USCORE8_TENANT="${USCORE8_TENANT}" \
FLINT_FHIR_URL="${FLINT_FHIR_URL}" \
INFERNO_PATIENT_IDS="${INFERNO_PATIENT_IDS}" \
INFERNO_ACCESS_TOKEN="${ACCESS_TOKEN}" \
INFERNO_ARTIFACTS_DIR="${INFERNO_ARTIFACTS_DIR}" \
bundle exec ruby "${HEADLESS_DIR}/run_suites.rb"
