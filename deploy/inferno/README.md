# HL7 Inferno US Core v6.1.0 & ONC `(g)(10)` Certification Harness

This directory provides a pre-configured Docker Compose stack for running the official **[HL7 Inferno ONC `(g)(10)` / US Core Test Kit](https://github.com/inferno-framework/onc-certification-g10-test-kit)** against a local Flint server.

## 1. Quick Automated Certification (No Docker Required)

Run Flint's built-in 138-check FHIR R4 / US Core v6.1.0 & v7.0.0 / SMART v2 / ONC `(g)(10)` & HTI-1 `(b)(11)` / SQL-on-FHIR v2 / National IG Conformance & Certification Runner (`cmd/certify`):

```bash
# Prints the full 138/138 Certification Scorecard across 10 suites and writes a FHIR R4 TestReport JSON
task certify
```

Or invoke the live server operation directly:

```bash
curl -s -X POST http://localhost:8080/fhir/r4/demo/$certify | jq .
```

## 2. Running Official HL7 Inferno UI (`localhost:4567`)

1. Start Flint and seed the 25-resource 11-profile US Core v6.1.0 cohort:
   ```bash
   task run
   task seed
   ```
2. Launch the HL7 Inferno ONC `(g)(10)` / US Core test kit:
   ```bash
   task certify-inferno
   ```
3. Open **[http://localhost:4567](http://localhost:4567)** in your browser:
   - Select **US Core v6.1.0** (USCDI v3) or **ONC Certification `(g)(10)` Standardized API**
   - **FHIR Endpoint**: `http://host.docker.internal:8080/fhir/r4/demo`
   - **Patient IDs**: `pat-alice-001,pat-robert-002,pat-elena-003`
   - **Group ID** (for Bulk Data `$export`): `all`
   - **OAuth2 / SMART App Launch v2.0.0 Endpoints** (auto-discovered via `/.well-known/smart-configuration` and `/.well-known/openid-configuration`):
     - **Authorize URL**: `http://host.docker.internal:8080/oauth2/authorize`
     - **Token URL**: `http://host.docker.internal:8080/oauth2/token`
     - **Introspection URL**: `http://host.docker.internal:8080/oauth2/introspect`
     - **JWKS URL**: `http://host.docker.internal:8080/fhir/r4/demo/.well-known/jwks.json`
     - **Client ID**: `inferno`


## 3. Headless HL7 Inferno CLI & GitHub Actions CI (`deploy/inferno/headless`)

In addition to the interactive Docker UI above, Flint runs the official HL7 Inferno Ruby test kits headlessly in-process (SQLite-backed `Inferno::Application.start(:executor)` — no Docker, Redis, Sidekiq, or multi-GB Java validator container required):

- **`smart_app_launch_test_kit` (`smart_stu2` & `smart_stu2_asymmetric`)**: Full SMART App Launch v2.0.0 (`smart_stu2`) conformance — Discovery (`/.well-known/smart-configuration` & `/.well-known/openid-configuration`), Standalone Launch (`GET /oauth2/authorize` with PKCE `S256`, RS256 OIDC `id_token` & `fhirUser` retrieval), EHR Launch (`POST /oauth2/launch` + `POST /oauth2/authorize` `authorize-post` with confidential symmetric `client_secret_basic`), Confidential Asymmetric (`ES384` `private_key_jwt`) Standalone Launch & Refresh Token Rotation (with and without `scope`), Backend Services client authentication, and RFC 7662 Token Introspection (`POST /oauth2/introspect`) against live `flintd` with `FLINT_SMART_ENFORCE_DEV_AUTH=true`.
- **`bulk_data_test_kit` (`bulk_data_v200`)**: FHIR Bulk Data Access IG v2.0.0 (`Group/all/$export`, `202 Accepted` `Content-Location` polling, `200 OK` manifest validation, NDJSON file downloads, and `DELETE` export cancellation).
- **`us_core_test_kit` (`us_core_v610`, `us_core_v700`, & `us_core_v800`)**: US Core IG v6.1.0 (USCDI v3), v7.0.0 (USCDI v4), and v8.0.0 (USCDI v5) FHIR REST API conformance across the seeded multi-patient cohort, backed by `deploy/inferno/headless/validator_bridge.rb` delegating `/validate` requests to Flint's native `/{resourceType}/$validate?profile=...` engine.
- **`onc_certification_g10_test_kit` (`g10_certification`)**: ONC § 170.315(g)(10) / HTI-1 Standardized API for Patient and Population Services certification suite.
- **`udap_security_test_kit` (`udap_security`)**: HL7 UDAP Security IG v1.0.0 (`/.well-known/udap` `signed_metadata` X.509 trust & CRL verification, `software_statement` Dynamic Client Registration, B2B `client_credentials` with `hl7-b2b` extensions, and `authorization_code` X.509 `private_key_jwt` authentication).
- **`davinci_crd_test_kit` (`crd_server` & `crd_server_v221`)** and **`davinci_dtr_test_kit` (`dtr_payer_server` & `dtr_payer_server_v220`)**: CMS-0057-F Burden Reduction — Coverage Requirements Discovery (all 6 CDS Hooks, `ext-coverage-information` `systemActions`, `davinci-crd.configuration`, and Specific Coverage Responses) and Documentation Templates & Rules (`Questionnaire/$questionnaire-package`, `Questionnaire/$next-question`, `ValueSet/$expand`, CQL/ELM, and `Questionnaire/$log-questionnaire-errors`).
- **`carin_for_blue_button_test_kit` (`c4bb_v200`)**, **`davinci_pdex_test_kit` (`pdex_payer_server`)**, **`davinci_pas_test_kit` (`davinci_pas_server_suite_v221`)**, **`davinci_plan_net_test_kit` (`davinci_plan_net_server_v110`)**, and **`davinci_us_drug_formulary_test_kit` (`davinci_us_drug_formulary_v201`)**: CMS-0057-F Interoperability & Prior Authorization Rule suites (Patient Access Claims/EOB, Payer-to-Payer `$member-match`/`$everything`/`$export`, Prior Authorization `$submit`/`$inquire`/Claim Updates/Pended Subscriptions, Provider Directory, and US Drug Formulary).
- **`ips_test_kit` (`ips_v110`)**, **`ipa_test_kit` (`ipa_v100`)**, and **`subscriptions_test_kit` (`subscriptions_r5_backport_r4_server`)**: HL7 International Patient Summary (`$summary`), International Patient Access, and R5 Subscriptions Backport (`rest-hook` handshake/heartbeat/event-notification `Bundle`s & `$status`).
- **`au_core_test_kit` (`au_core_v100`, `au_core_v200`), `au_ps_inferno` (`au_ps_v100`), & `fast_security_test_kit` (`fast_security`)** (`deploy/inferno/run-au-core.sh`, isolated Ruby 3.3.6 runner — **41 live Inferno suites total**): HL7 Australia Core v1.0.0 & v2.0.0 clinical/search profiles, HL7 AU Patient Summary v1.0.0 (`$summary?profile=.../au-ps-bundle`, `Social History`, `custodian`, `attester`, `supportedProfile`), and HL7 FAST Security (`/.well-known/udap` discovery metadata & signed JWT claims).

Run locally against a running `flintd` instance (requires Ruby 3.3+ and Bundler):

```bash
task certify-inferno-headless
# or directly:
FLINT_BASE_URL=http://127.0.0.1:8080 FLINT_TENANT=demo ./deploy/inferno/run-headless.sh
```

Per-suite JSON reports (`smart_stu2.json`, `bulk_data_v200.json`, `us_core_v610.json`, and `summary.json`) are written to `artifacts/inferno/` and uploaded automatically on every push and pull request by [`.github/workflows/inferno.yml`](../../.github/workflows/inferno.yml) across both `--store=postgres` and `--store=sqlite`.

### Independent HL7 Java Validator + Live TLS Mode (`.github/workflows/inferno-strict.yml`)

To verify against the official Java HL7 Validator (`infernocommunity/inferno-resource-validator`) and real TLS 1.2+ endpoints (instead of the in-process Go validator bridge over loopback HTTP):

1. Start `flintd` with TLS enabled:
   ```bash
   flintd --store=postgres --tls-cert-file=/path/to/server.crt --tls-key-file=/path/to/server.key
   ```
2. Export your trusted CA bundle (`SSL_CERT_FILE` / `CURL_CA_BUNDLE`), external validator URL, and enable TLS verification:
   ```bash
   FHIR_RESOURCE_VALIDATOR_URL=http://127.0.0.1:3500 \
   INFERNO_DISABLE_TLS_TEST=false \
   INFERNO_ONLY_SUITES=us_core_v800,onc_g10_certification \
   FLINT_BASE_URL=https://127.0.0.1:8443 \
   ./deploy/inferno/run-headless.sh
   ```

When `FHIR_RESOURCE_VALIDATOR_URL` is externally set, `validator_bridge.rb` runs in `VALIDATOR_BRIDGE_MODE=fhirpath-only` (disabling `/validate` with HTTP `501` so profile validation is strictly performed by the external Java validator). Nightly, manual, and conformance PR checks run this flow automatically in [`.github/workflows/inferno-strict.yml`](../../.github/workflows/inferno-strict.yml).
