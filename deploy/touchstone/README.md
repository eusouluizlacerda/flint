# AEGIS Touchstone Conformance Harness

Flint integrates with **AEGIS Touchstone** in two modes via [`touchstone_client.py`](./touchstone_client.py) and [`run_touchstone_conformance.sh`](./run_touchstone_conformance.sh):

1. **Local Continuous Conformance (`--mode local`, default in PR CI)**
   - Executes all 12 declarative HL7 FHIR R4 / Touchstone Connectathon `TestScript` suites (`server/testdata/testscripts-r4/ts-01..ts-12`) against a live `flintd` server (`POST /TestScript/$evaluate` JSON and `PUT /TestScript/{id}` + `GET /TestScript/{id}/$evaluate` XML), verifying `100.0%` scores.
   - Runs HL7 Java `validator_cli.jar` v7.0.8 (`-version 4.0.1`) over `ts-09..ts-12` `TestScript` definitions and all 12 emitted `TestReport` resources (`0` errors / `0` fatals).
   - Verifies the AEGIS Touchstone REST API client against a local HTTP mock (`test_touchstone_client.py`).

   Run locally (uses Docker `eclipse-temurin:21-jdk` automatically when Java 21 is not installed locally):
   ```bash
   USE_DOCKER=true bash deploy/touchstone/run_touchstone_conformance.sh
   ```

2. **Live AEGIS Touchstone Cloud API Execution (`--mode cloud`)**
   - Uses AEGIS Touchstone's RESTful CI endpoints (`https://touchstone.aegis.net/touchstone/api`):
     - `POST /authenticate` (Basic Auth -> session `API-Key`) or pre-configured `TOUCHSTONE_API_KEY`
     - `POST /testExecution` (`{"testSetup": "<TOUCHSTONE_TEST_SETUP>"}`)
     - `GET /testExecution/{id}` polling & `GET /testExecution/{id}/detail` retrieval

   **Setup steps for live Touchstone runs:**
   1. Expose a publicly reachable TLS `1.2+` Flint endpoint (for example, `flintd --tls-cert-file=... --tls-key-file=...`).
   2. Register a Test System and Test Setup in the Touchstone web portal pointing to your Flint base URL.
   3. Configure repository secrets/variables on GitHub (`Settings -> Secrets and variables -> Actions`):
      - Secrets: `TOUCHSTONE_API_KEY` (or `TOUCHSTONE_USERNAME` + `TOUCHSTONE_PASSWORD`)
      - Variable (or `workflow_dispatch` input): `TOUCHSTONE_TEST_SETUP`
   4. Trigger `.github/workflows/touchstone-conformance.yml` (or set those variables locally before running `run_touchstone_conformance.sh`).
