# Flint — Decoupled FHIR R4 API & Pluggable Clinical Storage Engine

[![Release](https://img.shields.io/badge/Release-v0.7.3-f97316)](CHANGELOG.md)
[![CI](https://github.com/flint-fhir/flint/actions/workflows/ci.yml/badge.svg)](https://github.com/flint-fhir/flint/actions/workflows/ci.yml)
[![HL7 Inferno](https://github.com/flint-fhir/flint/actions/workflows/inferno.yml/badge.svg)](https://github.com/flint-fhir/flint/actions/workflows/inferno.yml)
[![Conformance](https://img.shields.io/badge/%24certify-144%2F144%20Checks-22c55e)](pkg/certify/certify.go)
[![Go Version](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go)](go.mod)
[![FHIR R4](https://img.shields.io/badge/FHIR-R4.0.1-firebrick)](https://hl7.org/fhir/R4/)
[![Storage](https://img.shields.io/badge/Storage-PostgreSQL%20%7C%20SQLite%20%7C%20Doris-38bdf8)](docs/architecture.md)
[![Website](https://img.shields.io/badge/Website-flint--fhir.github.io-f97316?logo=github)](https://flint-fhir.github.io/flint/)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](LICENSE)

**Flint** (`v0.7.3`) is an open-source, high-throughput **HL7 FHIR R4 API and clinical interoperability engine** written in Go. Flint strictly separates its **storage-agnostic FHIR R4 API & Clinical Layer** ([`server/`](server/), [`pkg/`](pkg/)) from its **Pluggable Persistence & Analytical Plane** ([`store/`](store/)):

1. **Storage-Agnostic FHIR R4 API Layer (`server/`)**: Speaks standard FHIR JSON, **bidirectional HL7 FHIR R4 XML (`application/fhir+xml`, `_format=xml`)**, **HL7 v2.x ER7 & MLLP v1 (`$ingest-hl7v2`, `--mllp-addr`)**, **bidirectional C-CDA R2.1 CCD (`$import-ccda`, `Patient/$ccda`)**, NDJSON, CSV/TSV, **SMART-authorized Model Context Protocol (`POST|GET /fhir/r4/{tenant}/$mcp` & `flint-mcp` stdio)**, and **zero-JSON binary `google/fhir` Proto3 over HTTP** (`application/x-protobuf`, `application/fhir+protobuf`). Owns SMART on FHIR v2 OAuth2/PKCE/EHR Launch/OIDC/Backend Services/UDAP, **HL7 SMART Health Links (`Patient/{id}/$shlink`, `/shlink/{id}/manifest` with RFC 7516 `dir`+`A256GCM` JWE & SVG QR)**, **stateless multi-replica clustering**, **W3C `traceparent` OpenTelemetry (`OTLP/HTTP`) distributed tracing**, ASTM E2147 `AuditEvent` logging, `StructureDefinition`/`ValueSet`/FHIRPath R4 validation (including slicing discriminators, semantic type-checking & optional LRU/TTL cached **external terminology server federation** via `--tx-server-url` / `FLINT_TX_SERVER_URL`), startup/runtime **HL7 FHIR NPM (`.tgz`) IG package loading** (`--ig-package`, `POST /$install-ig`), ACID `Bundle` coordination, **real-time RFC 6455 WebSocket (`$subscriptions-ws`, `$bind-ws`) & CNCF CloudEvents v1.0 `Subscription` streaming**, UCUM unit normalization, **35+ National HL7 Implementation Guides (130+ `$` operations)**, **HL7 SQL-on-FHIR v2 (`ViewDefinition/$run`, `$export`, and multi-dialect `$sql` compiler)**, `TestScript/$evaluate`, and a built-in **144-check `$certify` conformance harness**—with zero SQL dialect or database driver coupling.
2. **Pluggable Storage & Analytical Plane (`store.Store` + `store.AnalyticalStore`)**: Run the exact same `flintd` binary over **PostgreSQL 15+** (ACID OLTP + physical schema-per-tenant isolation), **Embedded SQLite WAL** (pure-Go `CGO_ENABLED=0`, zero external dependencies, `:memory:` or single file), **Apache Doris MPP** (Unique Key Merge-on-Write columnar + inverted indexes), or **Real-Time Hybrid OLTP + OLAP (`store.HybridStore`)** (`--store=postgres --analytics-store=doris|sqlite`) with **100% API and certification parity**.

All 146 FHIR R4 domain models and search index extractors are compiled directly from `google/fhir` Protocol Buffers using [proto2type](https://github.com/protocgen/proto2type) — **zero JSON/JSONB/VARIANT blobs are stored in any backend**.

📖 **Deep Dive**: [**Architecture Guide: API Layer vs. Pluggable Storage (`docs/architecture.md`)**](docs/architecture.md) · [**Changelog (`CHANGELOG.md`)**](CHANGELOG.md) · [**Interactive IG Explorer**](https://flint-fhir.github.io/flint/)

---

## Why Flint?

Traditional FHIR servers (e.g. HAPI FHIR, Medplum) entangle HTTP/clinical semantics directly with database-specific `JSONB` queries, incurring heavy runtime parsing overhead and locking deployments to a single database:

| Dimension | Traditional FHIR Servers | Flint (`v0.7.3`) |
|:----------|:-------------------------|:-----------------|
| **Architectural Boundary** | HTTP handlers coupled to RDBMS-specific JSONB SQL (`->>`, `@>`) | **Strict two-plane split**: storage-agnostic FHIR R4 API (`server/`) over narrow `store.Store` & `store.AnalyticalStore` Go interfaces |
| **Wire & At-Rest Format** | Text JSON over HTTP + heavy `JSONB` table sprawl | **JSON + FHIR XML + Binary Proto3 HTTP wire** & **100% Zero-JSON Proto3 storage** (**16× wire reduction**, 124B vs ~2KB) |
| **Pluggable Storage** | Locked to a single relational DB + external Elasticsearch | **PostgreSQL**, **Embedded SQLite WAL** (0-dep), **Apache Doris MPP**, & **Hybrid OLTP+OLAP (`HybridStore`)** |
| **Search Indexing** | Deep relational joins or async search cluster lag | API-extracted `SearchIndexEntry` values into **6 covering `spidx_*` B-tree tables** or **Doris `ARRAY<VARCHAR>` inverted indexes** |
| **SQL-on-FHIR v2** | Runtime JSONB path extraction (`jsonb_path_query`) | **Zero-JSON `ViewDefinition/$run`, `$export` & multi-dialect `$sql` compiler** (`postgres`, `sqlite`, `doris`) |
| **Schema Maintenance** | Manual migrations across hundreds of FHIR types | **100% compiled** via `proto2type` + runtime custom `SearchParameter` registration |
| **Multi-Tenancy** | Soft tenancy (`tenant_id` column filters) | **Physical schema-per-tenant isolation** (`tenant_<slug>`) + optional PostgreSQL RLS role switching |
| **Throughput** | Bottlenecked by JVM GC & JSON parsing | **>1,400 resources/sec** transactional store, **>1,000 resources/sec** HTTP Transaction Bundles |

---

## Architecture: Decoupled API Layer & Pluggable Storage

> See [**`docs/architecture.md`**](docs/architecture.md) for full request lifecycles, interface contracts, and storage topology tradeoffs.

```mermaid
flowchart TD
    subgraph Clients ["Interoperability & Analytical Clients"]
        EHR["EHRs / SMART v2 Apps / CLI / Pipelines"] -->|"FHIR JSON, NDJSON, CSV/TSV or\nBinary Proto3 (application/x-protobuf)"| API["Flint HTTP & Wire Router (server/)"]
    end

    subgraph APILayer ["Plane 1: Storage-Agnostic FHIR R4 API & Interoperability Layer (server/, pkg/*)"]
        API --> Auth["SMART v2 OAuth2/PKCE, UDAP, Compartment Scopes & AuditEvent"]
        Auth --> Val["StructureDefinition, ValueSet & FHIRPath R4 Validator"]
        Val --> Engine["130+ Clinical & 35+ National IG Operations\nACID Bundle Coordinator · Subscriptions · CDS Hooks v2 · eCQM · $certify (144/144)"]
        Engine --> Extract["API-Side Search Extractor & UCUM Canonicalizer\n(Emits backend-neutral SearchIndexEntry + Proto3 bytes)"]
        Engine --> SOF["HL7 SQL-on-FHIR v2 Engine\n(ViewDefinition/$run via protoreflect + $sql Compiler)"]
    end

    subgraph Boundary ["Go Interface Boundary (store/store.go)"]
        StoreIF["store.Store (Operational Contract)"]
        AnalyticsIF["store.AnalyticalStore (Columnar OLAP Contract)"]
        Hybrid["store.HybridStore (Real-Time Primary → Replica Sync)"]
    end

    subgraph Backends ["Plane 2: Pluggable Persistence & Analytical Backends"]
        PG["PostgreSQL 15+ (store/postgres)\nSchema-per-Tenant · Proto3 BYTEA · 6x spidx_*"]
        SQLite["SQLite WAL (store/sqlite)\nPure-Go 0-Dep (:memory: or file) · Store + AnalyticalStore"]
        Doris["Apache Doris MPP (store/doris)\nUnique Key MoW · VARBINARY + Inverted Indexes + 13 US Core Tables"]
    end

    Extract --> StoreIF
    Engine -. "Observation/$stats, Bulk $export, Cohort Counts" .-> AnalyticsIF
    StoreIF --> PG
    StoreIF --> SQLite
    StoreIF --> Doris
    StoreIF --> Hybrid
    Hybrid --> PG
    Hybrid -. "Replicates mutations" .-> Doris
    Hybrid -. "Replicates mutations" .-> SQLite
    AnalyticsIF --> Doris
    AnalyticsIF --> SQLite
```

### Pluggable Runtime Topologies (`flintd`)

Every topology runs the **exact same API binary** and passes **144/144 `$certify` checks** (including behind a stateless multi-replica round-robin load balancer):

| Topology | CLI Flags | Env Vars | When to Use |
|:---------|:----------|:---------|:------------|
| **PostgreSQL OLTP** *(Default)* | `--store=postgres` | `FLINT_STORE_BACKEND=postgres`<br>`FLINT_POSTGRES_DSN=...` | Production multi-tenant EHRs, strict HIPAA schema-per-tenant isolation, sub-10ms ACID transactions |
| **Embedded SQLite WAL** | `--store=sqlite --sqlite-dsn=flint.db` | `FLINT_STORE_BACKEND=sqlite`<br>`FLINT_SQLITE_DSN=flint.db` *(or `:memory:`)* | Zero-dependency single binary (no Docker/Postgres needed), local dev, CI, edge & desktop clinical apps |
| **Apache Doris MPP** | `--store=doris` | `FLINT_STORE_BACKEND=doris`<br>`FLINT_DORIS_DSN=...` | Cloud-native MPP analytical FHIR repositories and population-scale columnar workloads |
| **Hybrid `postgres` + `doris`** | `--store=postgres --analytics-store=doris` | `FLINT_STORE_BACKEND=postgres`<br>`FLINT_ANALYTICS_BACKEND=doris` | PostgreSQL ACID OLTP writes paired with real-time replicated Doris MPP OLAP (`$stats`, `$export`, `$sync-analytics`) |
| **Hybrid `postgres` + `sqlite`** | `--store=postgres --analytics-store=sqlite` | `FLINT_STORE_BACKEND=postgres`<br>`FLINT_ANALYTICS_BACKEND=sqlite` | PostgreSQL OLTP paired with a lightweight local analytical replica |
| **Stateless / Ephemeral** | `server.New(nil, logger)` *(Go SDK)* | — | In-memory `$validate`, FHIRPath, terminology, and `ViewDefinition/$sql` transpilation |

---

## Verified Benchmarks

Flint includes a dedicated benchmarking harness ([`cmd/loadtest`](cmd/loadtest/)) to measure ingestion throughput, database scaling, and latency percentiles on local and cloud environments:

* **Direct Postgres Store Ingestion**: **1,410+ resources/sec** (282+ bundles/sec) sustained with transactional ACID upserts and index extraction across Big 5 resources.
* **HTTP REST API Transaction Bundles**: **1,024+ resources/sec** (205+ bundles/sec) sustained with 100 concurrent workers and **100% 2xx success rate**.
* **Latency Profile**:
  * $p50 < 250\text{ms}$
  * $p90 < 360\text{ms}$
  * $p99 < 500\text{ms}$

---

## Supported FHIR Resources (All 146 FHIR R4 Types & 26 US Core v6.1.0 / v7.0.0 Profiles) & Conformance Matrix

Flint implements full search index extraction, transactional persistence, SMART on FHIR v2 compartment isolation, granular sub-resource scopes (`?category=`) & **Backend Services asymmetric `private_key_jwt` (`RS256`/`RS384`/`ES384`, RFC 7523)**, **HL7 FHIRPath Patch (`Parameters`) / RFC 6902 JSON Patch / RFC 7396 Merge Patch**, **Conditional Read (`If-None-Match` & `If-Modified-Since` → `304 Not Modified` & `HEAD`), Conditional Create/Update/Patch/Delete (Single & Multiple `_count`), `If-Match` Optimistic Locking on `PUT`/`PATCH`/`DELETE` (`412 Precondition Failed`) & `Prefer: handling=strict|lenient` (`Preference-Applied` & `OperationOutcome` warnings)**, **All 5 FHIR R4 Compartments (`Patient`, `Encounter`, `Practitioner`, `RelatedPerson`, `Device`) including Wildcard Multi-Type `/{Compartment}/{id}/*` Search, `Patient/$everything`, `Encounter/$everything` & `Group/{id}/$everything` (GET & POST with `start`/`end` clinical dates and `_type`/`_typeFilter`/`_since`/`_until`/`_elements`/`_count`/`_offset` pagination) & `Patient/{id}/$summary` (HL7 IPS)**, **`DocumentReference/$docref` (US Core / Argonaut Clinical Notes + On-Demand IPS)**, **`X-Provenance` Header & `/{resourceType}/{id}/$provenance` Lineage**, **`Composition/{id}/$document` (`persist=true` document `Bundle` storage)**, **`Questionnaire/$populate` & `QuestionnaireResponse/$extract` (HL7 Da Vinci SDC + Auto-Provenance)**, **HL7 Clinical Reasoning `PlanDefinition/$apply` & `ActivityDefinition/$apply` (synthesizing personalized `CarePlan`, `RequestGroup`, `ServiceRequest` & `MedicationRequest` care pathways)**, **`Patient/$match` (MPI) & `Patient/$member-match` (Da Vinci HRex/PDex)**, **`Claim/$submit` (Da Vinci PAS)**, **Runtime Custom `SearchParameter` Registration, US Core Extension Indexing (`race`, `ethnicity`, `birthsex` + custom tenant `.extension.where(url='...')`), Inline Contained (`#id`) Resource Chained Search & System/Type/Instance `$reindex`**, **FHIR R4 `_filter` Boolean Search Expressions (`and`, `or`, `not`, parentheses, `eq`, `ne`, `co`, `sw`, `ew`, `gt`, `lt`, `ge`, `le`, `sa`, `eb`, `ap`, `pr`, `po`, `ss`, `sb`, `in`, `ni`, `re`) & `_content` / `_text` Narrative Search, Canonical UCUM Quantity Unit Conversion (`kg` ↔ `g` / `[lb_av]`, `Cel` ↔ `[degF]` ↔ `K`, `L` ↔ `mL`, `mm[Hg]` ↔ `kPa`, `mg/dL` ↔ `g/L`, `mol` ↔ `mmol`) & Quantity `ap`/`sa`/`eb` Prefixes, Token `:of-type` Modifier (`?identifier:of-type=typeSystem|typeCode|value`), Terminology-Aware Search Modifiers (`:in`, `:not-in`, `:below`, `:above`), Reference `:identifier` Modifier (`?patient:identifier=system|value`), Composite Search (`code-value-quantity`, `component-code-value-quantity`, `combo-code-value-quantity`, `code-value-concept`, `component-code-value-concept`, `combo-code-value-concept`, `code-value-date`, `code-value-string`), Date `ap` (Approximately) Prefix, Wildcard `_include=*` / `_revinclude=*`, Multi-Hop Recursive `_has` Reverse Chaining, `_list` Cohort Search & Enhanced Forward Chaining (`:exact`, `:not`, reference)**, **Full `_history` Conformance (`_since`, `_at`, `_list`, `_summary`, `_elements`, `Bundle.link`, `response.location`) & System/Type/Instance `$meta` / `$meta-add` / `$meta-delete`**, **Clinical Quality Measures (`Measure/$evaluate-measure` & `Measure/$care-gaps` — CMS165 / CMS122 eCQM / Da Vinci DEQM)**, **HL7 CDS Hooks v2.0 (`/cds-services`)**, **Terminology Services (`$expand`, `$validate-code`, `$lookup`, `CodeSystem/$subsumes`, `ConceptMap/$translate`)**, **`Subscription` (`rest-hook`)**, and **Proto-compiled OpenAPI 3.1.0 schemas** (`protoreflect.MessageDescriptor` → OpenAPI 3.1 JSON Schema) across **all 146 FHIR R4 resource types** and **all 26 US Core v6.1.0 / v7.0.0 (USCDI v3 & v4) profiles**:

| Resource / Operation | US Core v6.1.0 / v7.0.0 / ONC `(g)(10)` Profile | Interactions | Search Parameters (`spidx_*`) | SMART v2 Scopes | Status |
|:---------------------|:------------------------------------------------|:-------------|:------------------------------|:----------------|:-------|
| **`Patient`** | US Core Patient (`v6.1.0` & `v7.0.0`), HL7 IPS (`$summary`), SMART Health Cards (`$health-cards-issue`), Da Vinci PCDE (`$pcde`), Da Vinci PCT (`$gfe`), CMS-0057-F & Da Vinci PDex v2.1.0 (`$pdex-WriteData`, `$pdex-provider-everything`, `$pdex-payer-exchange`, `$pdex-payer-summary`), Da Vinci Burden Reduction (`$burden-reduction-summary`), HL7 ImmDS & IIS (`$immds-forecast`, `$iis-history`), IHE PIXm (`$ihe-pix`), IHE PDQm (`$ihe-pdqm`), FAST Digital Identity (`$idi-match`), Gravity SDOH (`$sdoh-summary`, `$sdoh-care-bundle`), HL7 ODH Occupational & Military History (`$record-occupation`, `$odh-summary`), HL7 Physical Activity (`$physical-activity-summary`), CARIN Blue Button & RTPBC (`$carin-bb`, `$rtpbc-summary`), Vital Records Death, Birth, Newborn Screening, Public Health eCR/ELR & CDC NHSN HAI/ACH (`$decease`, `$birth-report`, `$nbs-summary`, `$ecr-summary`, `$elr-summary`, `$nhsn-hai-summary`, `$nhsn-ach-summary`), HL7 CodeX / mCODE Oncology, Trial Matching, Radiotherapy, RTTD, Genomics & Cancer Registry (`$mcode-summary`, `$mcode-trial-match`, `$mcode-trial-summary`, `$mcode-radiotherapy-summary`, `$codex-rttd-summary`, `$mcode-genomics-summary`, `$cancer-registry-report`), HL7 Clinical Genomics (`$find-subject-variants`, `$find-subject-tx-implications`), HL7 PACIO (`$pacio-summary`, `$adi-record`, `$pacio-cognitive-assess`, `$pacio-cognitive-summary`, `$pacio-pfe-record`, `$pacio-pfe-summary`, `$pacio-splasch-summary`), HL7 Vulcan RWD (`$vulcan-rwd-summary`), Da Vinci Risk Adjustment (`$ra-coding-gaps`, `$ra-coding-gap-report`), MPI (`$match`, `$merge`), Da Vinci HRex/PDex (`$member-match`, `$bulk-member-match`) | `read`, `vread`, `update`, `patch`, `delete`, `history-instance`, `history-type`, `create`, `search-type`, `compartment-search`, `conditional-create/update/delete`, `$everything` (`GET`/`POST`, `start`/`end`), `$summary`, `$health-cards-issue`, `$pcde`, `POST $pdex-WriteData`, `$pdex-provider-everything`, `POST $pdex-payer-exchange`, `$pdex-payer-summary`, `$burden-reduction-summary`, `$immds-forecast`, `$iis-history`, `$gfe`, `$ihe-pix`, `$ihe-pdqm`, `POST $idi-match`, `$sdoh-summary`, `$sdoh-care-bundle`, `POST $record-occupation`, `$odh-summary`, `$physical-activity-summary`, `$carin-bb`, `$rtpbc-summary`, `POST $decease`, `POST $birth-report`, `$nbs-summary`, `$ecr-summary`, `$elr-summary`, `$nhsn-hai-summary`, `$nhsn-ach-summary`, `$mcode-summary`, `POST $mcode-trial-match`, `$mcode-trial-summary`, `$mcode-radiotherapy-summary`, `$codex-rttd-summary`, `$mcode-genomics-summary`, `$cancer-registry-report`, `$find-subject-variants`, `$find-subject-tx-implications`, `$pacio-summary`, `POST $adi-record`, `POST $pacio-cognitive-assess`, `$pacio-cognitive-summary`, `POST $pacio-pfe-record`, `$pacio-pfe-summary`, `$pacio-splasch-summary`, `$vulcan-rwd-summary`, `$ra-coding-gaps`, `$ra-coding-gap-report`, `$match`, `$member-match`, `$bulk-member-match`, `$merge` (`preview=true/false`, compartment survivorship & `replaced-by`/`replaces` links), `$meta`, `$meta-add`, `$meta-delete`, `$export`, `$purge`, `$expunge`, `$reindex`, `$diff`, `$validate` | `_id`, `_lastUpdated`, `identifier` (`:of-type`), `name`, `family`, `given`, `birthdate` (`ap`), `gender`, `race`, `ethnicity`, `birthsex`, `marital-status`, `active`, `address-city`, `address-state`, `address-postalcode`, `organization`, `_has` (multi-hop), `_list`, `_revinclude` (`*`) | `patient/Patient.rs`, `user/Patient.cruds`, `system/Patient.rs` | ✅ Production Ready |
| **`Encounter`** | US Core Encounter (`v6.1.0` & `v7.0.0`), Inpatient ADT Operations (`$admit`, `$transfer`, `$discharge`), Public Health eCR (`$ecr-report`), CDC NHSN HAI (`$nhsn-hai-report`), HL7 PACIO Re-Assessment Timepoints (`$pacio-timepoint`, `$pacio-timepoints`) | `read`, `vread`, `update`, `patch`, `delete`, `history-instance`, `history-type`, `create`, `search-type`, `conditional-create/update/delete`, `$everything`, `POST $admit`, `POST $transfer`, `POST $discharge`, `POST $ecr-report`, `POST $nhsn-hai-report`, `POST $pacio-timepoint`, `GET/POST $pacio-timepoints`, `$validate` | `_id`, `_lastUpdated`, `identifier` (`:of-type`), `date` (`ap`), `patient`, `subject`, `status`, `class`, `type`, `location`, `_include` (`*`) | `patient/Encounter.rs`, `user/Encounter.cruds`, `system/Encounter.rs` | ✅ Production Ready |
| **`Condition`** | US Core Condition Problems/Health Concerns & Encounter Diagnosis (`v6.1.0` & `v7.0.0`), HL7 mCODE Oncology (`$stage-cancer`) | `read`, `vread`, `update`, `patch`, `delete`, `history-instance`, `history-type`, `create`, `search-type`, `conditional-create/update/delete`, `POST $stage-cancer`, `$validate` | `_id`, `_lastUpdated`, `patient`, `subject`, `code`, `clinical-status`, `verification-status`, `category`, `onset-date`, `recorded-date`, `encounter`, `_include` (`*`) | `patient/Condition.rs`, `user/Condition.cruds`, `system/Condition.rs` | ✅ Production Ready |
| **`Observation`** | US Core Vital Signs, Lab, Blood Pressure, Avg BP, Care/Treatment Preference, Simple & Screening (`v6.1.0` & `v7.0.0`), `$lastn`, `$stats`, Public Health ELR (`$reportable-labs`), HL7 mCODE Cancer Disease Status (`$mcode-disease-status`) & HL7 PACIO SPLASCH (`$pacio-splasch-record`) | `read`, `vread`, `update`, `patch`, `delete`, `history-instance`, `history-type`, `create`, `search-type`, `conditional-create/update/delete`, `GET/POST Observation/$lastn` (`max` per distinct `code`), `GET/POST Observation/$stats` (`average`, `max`, `min`, `count`, `totalcount`, `median`, `std-dev`, `sum`, `variance`), `GET/POST Observation/$reportable-labs`, `POST Observation/$mcode-disease-status`, `POST Observation/$pacio-splasch-record`, `$validate` | `_id`, `_lastUpdated`, `patient`, `subject`, `code`, `category`, `status`, `date` (`ap`), `value-quantity`, `value-concept`, `value-date`, `value-string`, `component-code`, `combo-code`, `component-value-quantity`, `combo-value-quantity`, `component-value-concept`, `combo-value-concept`, `code-value-quantity`, `component-code-value-quantity`, `combo-code-value-quantity`, `code-value-concept`, `component-code-value-concept`, `combo-code-value-concept`, `code-value-date`, `code-value-string`, `_include` (`*`) | `patient/Observation.rs` (incl. `?category=`), `user/Observation.cruds`, `system/Observation.rs` | ✅ Production Ready |
| **`MedicationRequest`** | US Core MedicationRequest (`v6.1.0` & `v7.0.0`), Da Vinci CRD (`$crd`), Drug-Allergy Interaction Check (`$check-interactions`), Pharmacy Fulfillment (`$dispense`) | `read`, `vread`, `update`, `patch`, `delete`, `history-instance`, `history-type`, `create`, `search-type`, `conditional-create/update/delete`, `GET/POST $crd`, `GET/POST $check-interactions`, `GET/POST $dispense`, `$validate` | `_id`, `_lastUpdated`, `patient`, `subject`, `status`, `intent`, `code`, `authoredon`, `encounter`, `requester`, `medication`, `_include` | `patient/MedicationRequest.rs`, `user/MedicationRequest.cruds`, `system/MedicationRequest.rs` | ✅ Production Ready |
| **`AllergyIntolerance`** | US Core AllergyIntolerance (`v6.1.0` & `v7.0.0`) | `read`, `vread`, `update`, `patch`, `delete`, `history-instance`, `history-type`, `create`, `search-type`, `conditional-create/update/delete`, `$validate` | `_id`, `_lastUpdated`, `patient`, `subject`, `clinical-status`, `verification-status`, `code`, `criticality`, `date`, `_include` | `patient/AllergyIntolerance.rs`, `user/AllergyIntolerance.cruds`, `system/AllergyIntolerance.rs` | ✅ Production Ready |
| **`Procedure`** | US Core Procedure (`v6.1.0` & `v7.0.0`), HL7 CodeX / mCODE Radiotherapy (`$mcode-radiotherapy-record`) | `read`, `vread`, `update`, `patch`, `delete`, `history-instance`, `history-type`, `create`, `search-type`, `conditional-create/update/delete`, `POST $mcode-radiotherapy-record`, `$validate` | `_id`, `_lastUpdated`, `patient`, `subject`, `status`, `code`, `date`, `encounter`, `performer`, `_include` | `patient/Procedure.rs`, `user/Procedure.cruds`, `system/Procedure.rs` | ✅ Production Ready |
| **`DiagnosticReport`** | US Core DiagnosticReport Lab & Note (`v6.1.0` & `v7.0.0`), Critical Lab Alert Evaluation (`$evaluate`), Public Health ELR & Newborn Screening (`$elr-submit`, `$nbs-submit`), HL7 mCODE Cancer Genomics (`$mcode-genomics-report`) | `read`, `vread`, `update`, `patch`, `delete`, `history-instance`, `history-type`, `create`, `search-type`, `conditional-create/update/delete`, `GET/POST $evaluate`, `POST $elr-submit`, `POST $nbs-submit`, `POST $mcode-genomics-report`, `$validate` | `_id`, `_lastUpdated`, `patient`, `subject`, `status`, `category`, `code`, `date`, `issued`, `result`, `_include` | `patient/DiagnosticReport.rs`, `user/DiagnosticReport.cruds`, `system/DiagnosticReport.rs` | ✅ Production Ready |
| **`Immunization`** | US Core Immunization (`v6.1.0` & `v7.0.0`), HL7 IIS / ImmDS (`$iis-submit`) | `read`, `vread`, `update`, `patch`, `delete`, `history-instance`, `history-type`, `create`, `search-type`, `conditional-create/update/delete`, `POST $iis-submit`, `$validate` | `_id`, `_lastUpdated`, `patient`, `subject`, `status`, `vaccine-code`, `date`, `lot-number`, `_include` | `patient/Immunization.rs`, `user/Immunization.cruds`, `system/Immunization.rs` | ✅ Production Ready |
| **`Specimen` & `Location`** | US Core Specimen & Location (`v7.0.0` / USCDI v4), HL7 Public Health Situational Awareness (`Location/$saner-capacity-summary`) | Full CRUD, `patch`, `vread`, `_history`, `search-type`, `conditional-*`, `GET/POST Location/{id}/$saner-capacity-summary`, `$validate` | `_id`, `_lastUpdated`, `identifier`, `patient`, `subject`, `type`, `status`, `bodysite`, `collected`, `name`, `address`, `address-city`, `address-state`, `address-postalcode`, `organization` | `patient/Specimen.rs`, `user/Location.rs`, `system/*.rs` | ✅ Production Ready |
| **`DocumentReference` & `Provenance`** | US Core DocumentReference, Clinical Notes (`$docref`), IHE MHD (`$iti-65`, `$iti-67`, `$ihe-iti-68`) & Provenance (`v6.1.0` & `v7.0.0`) | Full CRUD, `patch`, `vread`, `_history`, `search-type`, `conditional-*`, `DocumentReference/$docref` (`GET`/`POST`), `POST Bundle/$iti-65`, `GET/POST DocumentReference/$iti-67`, `GET/POST DocumentReference/{id}/$ihe-iti-68`, `X-Provenance` header, `/{resourceType}/{id}/$provenance`, `$validate` | `_id`, `_lastUpdated`, `identifier`, `patient`, `subject`, `status`, `type`, `category`, `date`, `period`, `author`, `target`, `agent`, `recorded`, `_revinclude` | `patient/DocumentReference.rs`, `patient/Provenance.rs`, `system/*.rs` | ✅ Production Ready |
| **Care Coordination & Coverage (`CarePlan`, `CareTeam`, `Goal`, `ServiceRequest`, `Coverage`, `QuestionnaireResponse`, `MedicationDispense`, `Medication`, `Device`, `Practitioner`, `PractitionerRole`, `Organization`, `RelatedPerson`)** | US Core `v6.1.0` & `v7.0.0`, Da Vinci CRD (`ServiceRequest/$crd`), Gravity SDOH (`ServiceRequest/$sdoh-referral`), HL7 Physical Activity (`ServiceRequest/$physical-activity-referral`), HL7 CodeX RTTD (`ServiceRequest/$codex-rttd-plan`), Da Vinci Plan-Net (`PractitionerRole/$find-providers`), FAST National Directory & UDAP Security (`Organization/$fast-verify`, `Organization/$ndh-directory-summary`, `Organization/$udap-register`, `Organization/$udap-trust-summary`), Da Vinci US Drug Formulary (`Coverage/$formulary-coverage`), Specimen Accessioning (`ServiceRequest/{id}/$collect-specimen`) & `CarePlan/$evaluate` | Full CRUD, `patch`, `vread`, `_history`, `search-type`, `conditional-*`, `GET/POST ServiceRequest/$crd`, `POST ServiceRequest/$sdoh-referral`, `POST ServiceRequest/$physical-activity-referral`, `POST ServiceRequest/$codex-rttd-plan`, `POST ServiceRequest/{id}/$collect-specimen`, `GET/POST PractitionerRole/$find-providers`, `POST Organization/{id}/$fast-verify`, `GET/POST Organization/{id}/$ndh-directory-summary`, `POST Organization/$udap-register`, `GET/POST Organization/{id}/$udap-trust-summary`, `GET/POST Coverage/{id}/$formulary-coverage`, `GET/POST CarePlan/$evaluate`, `$validate` | `_id`, `_lastUpdated`, `identifier`, `patient`, `subject`, `status`, `category`, `code`, `date`, `intent`, `lifecycle-status`, `target-date`, `authored`, `questionnaire`, `whenhandedover`, `type`, `udi-di`, `practitioner`, `organization`, `specialty`, `role`, `name`, `address-*` | `patient/*.rs`, `user/*.cruds`, `system/*.rs` | ✅ Production Ready |
| **All 146 FHIR R4 Resource Types** | HL7 FHIR R4.0.1 Base Specification, Argonaut Scheduling (`Appointment/$find`, `$hold`, `$book`, `Schedule/$find`), Da Vinci Plan-Net & FAST National Directory (`HealthcareService/$find-providers`, `HealthcareService/$fast-attest`, `OrganizationAffiliation/$fast-network-query`, `VerificationResult/$ndh-verify`), FAST National Directory & Digital Identity (`Endpoint/$fast-endpoint-query`, `Person/$verify-identity`), CARIN Blue Button, Da Vinci PCT & RTPBC (`ExplanationOfBenefit/$carin-bb-summary`, `ExplanationOfBenefit/$carin-bb-claims`, `ExplanationOfBenefit/$pct-aeob-summary`, `ClaimResponse/$rtpbc-coverage`), Public Health eCR & Cancer Registry (`PlanDefinition/$ersd-lookup`, `Communication/$rr-process`, `Bundle/$ecr-submit`, `Bundle/$cancer-registry-submit`), Consent Privacy, PACIO ADI & Gravity SDOH (`Consent/$evaluate`, `Consent/$adi-verify`, `Consent/$sdoh-consent-record`), Messaging & Da Vinci Notifications (`$process-message`, `$process-notification`), Mapping (`StructureMap/$transform`), Graph Traversal (`GraphDefinition/$graph`), Functional Lists (`List/$find`), Clinical Trials & Vulcan RWD/SOA/eSource/ePI/ICSR (`ResearchStudy/$evaluate-eligibility`, `ResearchStudy/$rwd-cohort`, `ResearchStudy/$vulcan-rwd-cohort`, `ResearchStudy/$vulcan-summary`, `ResearchSubject/$enroll`, `ResearchSubject/$vulcan-soa-timeline`, `ResearchSubject/$vulcan-esource-extract`, `MedicinalProduct/$epi-document`, `MedicinalProductAuthorization/$evaluate-authorization`, `AdverseEvent/$vulcan-icsr-report`), Pharmacovigilance (`AdverseEvent/$evaluate`), Clinical Risk (`RiskAssessment/$evaluate`), Drug Formulary (`MedicationKnowledge/$lookup`, `$formulary-lookup`, `$formulary-alternatives`), Conformance (`CapabilityStatement/$implements`, `$subset`) & `StructureDefinition/$snapshot` | Full CRUD, `patch`, `vread`, `_history`, `search-type`, `search-system` (`?_type=`), `conditional-*`, `$meta`, `$meta-add`, `$meta-delete`, `$diff`, `$graph`, `GraphDefinition/$graph`, `Encounter/$everything`, `$expunge`, `$reindex`, `$validate`, `$convert`, `$process-message`, `$process-notification`, `POST Communication/$rr-process`, `POST Bundle/$ecr-submit`, `POST Bundle/$cancer-registry-submit`, `$submit-attachment`, `StructureMap/$transform`, `NamingSystem/$preferred-id`, `List/$find`, `ChargeItem/$apply`, `CoverageEligibilityRequest/$submit`, `ResearchStudy/$evaluate-eligibility`, `ResearchStudy/$rwd-cohort`, `POST ResearchStudy/$vulcan-rwd-cohort`, `ResearchStudy/$vulcan-summary`, `POST ResearchSubject/$enroll`, `ResearchSubject/$vulcan-soa-timeline`, `POST ResearchSubject/$vulcan-esource-extract`, `Endpoint/$fast-endpoint-query`, `OrganizationAffiliation/$fast-network-query`, `POST HealthcareService/$fast-attest`, `POST VerificationResult/$ndh-verify`, `POST Person/{id}/$verify-identity`, `MedicinalProduct/$epi-document`, `POST MedicinalProductAuthorization/$evaluate-authorization`, `AdverseEvent/$evaluate`, `POST AdverseEvent/$vulcan-icsr-report`, `RiskAssessment/$evaluate`, `Consent/$evaluate`, `POST Consent/$adi-verify`, `POST Consent/$sdoh-consent-record`, `HealthcareService/$find-services`, `ExplanationOfBenefit/$carin-bb-summary`, `ExplanationOfBenefit/$carin-bb-claims`, `ExplanationOfBenefit/$pct-aeob-summary`, `ClaimResponse/$rtpbc-coverage`, `PlanDefinition/$ersd-lookup`, `MedicationKnowledge/$lookup`, `MedicationKnowledge/$formulary-lookup`, `MedicationKnowledge/$formulary-alternatives`, `Schedule/$find`, `Appointment/$find`, `Appointment/$hold`, `Appointment/$book`, `CapabilityStatement/$subset`, `CapabilityStatement/$implements`, `StructureDefinition/$snapshot`, native `Binary` media-type streaming, OpenAPI 3.1 | Dynamic `protoreflect` index extraction across `spidx_string` (including `:text`), `spidx_token`, `spidx_date`, `spidx_reference`, `spidx_quantity`, `spidx_uri` + runtime `SearchParameter` & inline `#id` contained resource indexing | `patient/*.rs`, `user/*.cruds`, `system/*.rs` | ✅ Production Ready |
| **`PlanDefinition`, `ActivityDefinition` & `Library` (`$apply`, `$evaluate`, `$data-requirements`, `$medmorph-kar`, `$fhirpath`)** | HL7 FHIR R4 Clinical Reasoning (§12.10–12.12), CPG, MedMorph KAR & FHIRPath R4 | `GET/POST /PlanDefinition/$apply`, `/PlanDefinition/{id}/$apply`, `GET/POST /PlanDefinition/$medmorph-kar`, `/PlanDefinition/{id}/$medmorph-kar`, `GET/POST /ActivityDefinition/$apply`, `/ActivityDefinition/{id}/$apply`, `GET/POST /Library/$evaluate`, `/Library/{id}/$evaluate`, `GET/POST /Library/$data-requirements`, `/Measure/$data-requirements`, `/PlanDefinition/$data-requirements`, `/ActivityDefinition/$data-requirements`, `/Questionnaire/$data-requirements`, `GET/POST /{resourceType}/{id}/$fhirpath`, `POST /$fhirpath` | `planDefinition`, `activityDefinition`, `library`, `subject`, `encounter`, `practitioner`, `organization`, `return=bundle`, `periodStart`, `periodEnd`, `expression` | `user/PlanDefinition.rs`, `user/CarePlan.cruds`, `patient/*.rs` | ✅ Production Ready |
| **`Questionnaire`, `QuestionnaireResponse` & `Composition` (HL7 SDC, DTR, PACIO, Gravity SDOH, BFDR, VRDR, eICR, CCRR & Document)** | HL7 Da Vinci DTR / Structured Data Capture (SDC, `$dtr-questionnaire-package`), PACIO Post-Acute Assessment & Transitions of Care (`$pacio-assess`, `$pacio-toc-bundle`), Gravity SDOH Screening Assessment (`$sdoh-assess`), PACIO Advance Directives (`$adi-document`), Vital Records Birth & Death Reporting (`$bfdr-summary`, `$bfdr-document`, `Bundle/$bfdr-submit`, `$vrdr-document`, `Bundle/$vrdr-submit`), Public Health eICR & Cancer Registry (`$eicr-document`, `Bundle/$ecr-submit`, `Bundle/$cancer-registry-submit`) & Clinical Document Assembly | `GET/POST /Questionnaire/$populate`, `/Questionnaire/{id}/$populate`, `GET/POST /Questionnaire/$package`, `/Questionnaire/{id}/$package`, `POST /Questionnaire/$dtr-questionnaire-package`, `GET/POST /Questionnaire/$data-requirements`, `/Questionnaire/{id}/$data-requirements`, `POST /QuestionnaireResponse/$extract`, `/QuestionnaireResponse/{id}/$extract` (with automatic `Provenance` lineage), `POST /QuestionnaireResponse/{id}/$pacio-assess`, `POST /QuestionnaireResponse/$sdoh-assess`, `GET/POST /Composition/$document`, `/Composition/{id}/$document`, `GET/POST /Composition/$bfdr-summary`, `GET/POST /Composition/$bfdr-document`, `POST /Bundle/$bfdr-submit`, `GET/POST /Composition/$vrdr-document`, `POST /Bundle/$vrdr-submit`, `GET/POST /Composition/$adi-document`, `POST /Composition/$pacio-toc-bundle`, `GET/POST /Composition/$eicr-document`, `POST /Bundle/$ecr-submit`, `POST /Bundle/$cancer-registry-submit` | `subject`, `identifier`, `questionnaire`, `persist` | `user/Questionnaire.rs`, `user/QuestionnaireResponse.cruds`, `patient/*.rs` | ✅ Production Ready |
| **`Claim` (`$submit`, `$inquire`, `$pas-inquire`, `$predetermine`, `$gfe-submit`, `$rtpbc-submit`), `ClaimResponse` (`$rtpbc-coverage`), `ExplanationOfBenefit` (`$pct-aeob-summary`, `$carin-bb-claims`), `CoverageEligibilityRequest` (`$submit`), `Communication` (`$cdex-submit-attachment`), `Bundle` (`$cdex-sign`, `$cdex-verify-signature`), `Task` (`$submit-attachment`, `$cdex-submit-attachment`, `$cdex-request`, `$cdex-poll`, `$cdex-questionnaire-request`, `$pct-gfe-coordination`, `$sdoh-fulfill`) & `ChargeItem` (`$apply`)** | HL7 Da Vinci PAS (`$submit`, `$inquire`, `$pas-inquire`), PCT Good Faith Estimate, GFE Coordination & AEOB (`$gfe-submit`, `$pct-gfe-coordination`, `$pct-aeob-summary`), CARIN Blue Button Oral & Vision Claims (`$carin-bb-claims`), Gravity SDOH CBO Referral Fulfillment (`$sdoh-fulfill`), CARIN Real-Time Pharmacy Benefit Check (RTPBC), CDex Attachment Exchange, Digital Signatures & Task-Based Data Request (`$cdex-submit-attachment`, `$cdex-sign`, `$cdex-verify-signature`, `$cdex-request`, `$cdex-poll`, `$cdex-questionnaire-request`), Real-Time Eligibility, Pre-Determination & FHIR R4 Financial Pricing | `POST /Claim/$submit` (accepts `Claim`, `Bundle`, or `Parameters`; persists & returns adjudicated `ClaimResponse` with `preAuthRef`), `GET/POST /Claim/$inquire`, `/Claim/{id}/$inquire`, `POST /Claim/$pas-inquire` (PAS prior authorization inquiry), `POST /Claim/$predetermine`, `/Claim/{id}/$predetermine` (pre-determination benefit & copay estimation), `POST /Claim/$gfe-submit`, `GET/POST /Patient/{id}/$gfe`, `GET/POST /ExplanationOfBenefit/$pct-aeob-summary`, `GET/POST /ExplanationOfBenefit/$carin-bb-claims` & `POST /Task/$pct-gfe-coordination` (Da Vinci PCT Good Faith Estimate, GFE coordination, AEOB & CARIN BB claims), `POST /Task/$sdoh-fulfill` (Gravity SDOH closed-loop CBO referral fulfillment), `POST /Claim/$rtpbc-submit`, `GET/POST /ClaimResponse/$rtpbc-coverage` & `GET/POST /Patient/{id}/$rtpbc-summary` (CARIN RTPBC patient-pay & formulary alternative check), `POST /$submit-attachment`, `/Task/$submit-attachment`, `/Task/$cdex-submit-attachment`, `/Task/{id}/$submit-attachment`, `POST /Communication/$cdex-submit-attachment`, `POST /Bundle/$cdex-sign`, `POST /Bundle/$cdex-verify-signature`, `POST /Task/$cdex-request`, `GET/POST /Task/{id}/$cdex-poll` & `POST /Task/$cdex-questionnaire-request` (CDex clinical attachment, JWS digital signatures, Task-based data request & Questionnaire Task), `POST /CoverageEligibilityRequest/$submit`, `/CoverageEligibilityRequest/{id}/$submit` (adjudicated `CoverageEligibilityResponse`), `POST /ChargeItem/$apply`, `/ChargeItem/{id}/$apply` (`ChargeItemDefinition` pricing engine) | `_id`, `patient`, `provider`, `status`, `use`, `created`, `claim`, `preAuthRef`, `TrackingId`, `AttachTo`, `definition` | `user/Claim.cruds`, `system/Claim.cruds`, `patient/Claim.rs` | ✅ Production Ready |
| **`Measure`, `MeasureReport`, `$evaluate-measure`, `$care-gaps`, `$evaluate-risk-condition-category`, `$ra-evaluate-risk`, `$ra-remediate`, `$vbpr-performance`, `$vbpr-attest`, `$nhsn-acute-care`, `$nhsn-dqm-evaluate`, `$nhsn-aur-submit`, `$saner-report-capacity`, `$data-requirements`, `$collect-data` & `$submit-data` (eCQM / DEQM / RA / VBPR / NHSN / SANER)** | HL7 FHIR R4 Clinical Quality Measures / Da Vinci DEQM, Risk Adjustment, Value-Based Performance Reporting, CDC NHSN HAI/AUR/DQM & HL7 Public Health SANER (`CMS165`, `CMS122`, `CMS-HCC`, `VBPR`, `NHSN-AUR`, `NHSN-DQM`, `SANER`) | `GET/POST /Measure/$evaluate-measure`, `/Measure/{id}/$evaluate-measure` (`individual`, `subject-list`, `summary`, `Group/{id}` cohort filtering, single- & multi-component `Measure.group.stratifier`, `denominator-exception`, and `sde-*` supplemental data `Observation` summarization across JSON/XML/Proto3), `GET/POST /Measure/$care-gaps`, `GET/POST /Measure/$evaluate-risk-condition-category`, `/Measure/{id}/$evaluate-risk-condition-category` (HCC coding gap evaluation), `POST /MeasureReport/$ra-evaluate-risk`, `POST /MeasureReport/{id}/$ra-remediate`, `GET/POST /MeasureReport/$vbpr-performance`, `POST /MeasureReport/{id}/$vbpr-attest`, `GET/POST /Measure/$nhsn-acute-care`, `POST /Measure/$nhsn-dqm-evaluate`, `POST /MeasureReport/$nhsn-aur-submit`, `POST /MeasureReport/$saner-report-capacity`, `GET/POST /Patient/{id}/$nhsn-hai-summary`, `GET/POST /Patient/{id}/$nhsn-ach-summary`, `GET/POST /Measure/$data-requirements`, `GET/POST /Measure/$collect-data`, `POST /Measure/$submit-data` | `measure`, `periodStart`, `periodEnd`, `subject`, `reportType`, `status`, `measureReport` | `user/Measure.rs`, `system/Measure.rs`, `patient/*.rs` | ✅ Production Ready |
| **HL7 CDS Hooks v2.0 (`/cds-services`)** | HL7 CDS Hooks v2.0 Clinical Decision Support (`patient-view`, `order-select`) & RFC 7515 Asymmetric JWS Client Verification (`ES256`/`ES384`/`RS256`, `jku` allowlist, `jti` replay protection) | `GET /cds-services`, `POST /cds-services/{serviceId}`, `GET /cds-services/{serviceId}/$dsi-attributes`, `POST /cds-services/{serviceId}/feedback` (auto-hydrating FHIR prefetch + actionable Cards/Suggestions) | `flint-hypertension-care-gap`, `flint-diabetes-a1c-care-gap`, `flint-medication-allergy-check` | Public Discovery / SMART Bearer Token / CDS Client JWS | ✅ Production Ready |
| **Terminology (`ValueSet`, `CodeSystem`, `ConceptMap`, `NamingSystem`, `$closure` & Federated Tx)** | HL7 FHIR R4 Terminology Services, US Core ValueSets & External Terminology Server Federation (`FLINT_TX_SERVER_URL`) | `GET/POST ValueSet/$expand`, `ValueSet/$validate-code`, `CodeSystem/$lookup`, `CodeSystem/$validate-code`, `CodeSystem/$subsumes`, `CodeSystem/$find-matches`, `ConceptMap/$translate`, `NamingSystem/$preferred-id`, `POST /$closure`, LRU/TTL cached upstream delegation (`--tx-server-url`) | `url`, `filter`, `count`, `offset`, `code`, `codeA`, `codeB`, `system`, `targetsystem`, `reverse`, `name`, `concept`, `version`, `property`, `exact`, `:in`, `:not-in` | `user/ValueSet.rs`, `system/ValueSet.rs`, `patient/*.rs` | ✅ Production Ready |
| **`Subscription` (`rest-hook`, `websocket`, CloudEvents v1.0, `$status`, `$events` & `$bind-ws`)** | HL7 FHIR R4 Subscription Notification Framework, R5 Backport IG & CNCF CloudEvents v1.0 | `POST/PUT/PATCH /Subscription` (`requested` → `active` lifecycle, `Subscription.end` auto-expiration), `GET /fhir/r4/{tenant}/$subscriptions-ws` (RFC 6455 WebSocket `bind <id>` & `bind : <token>` push streaming), `GET/POST /Subscription/{id}/$bind-ws`, `/Subscription/$bind-ws` (`$get-ws-binding-token`), `GET/POST /Subscription/{id}/$status`, `/Subscription/$status`, `GET/POST /Subscription/{id}/$events`, `/Subscription/$events`, HTTP `POST` webhook & CloudEvents v1.0 (`application/cloudevents+json`, `application/cloudevents-batch+json`) delivery | Full search criteria evaluation (`date`, `quantity`, `token`, `:not`, `string` `:exact`/`:contains`, `reference` `:TargetType`, `uri` `:below`/`:above`, `composite`, `:missing`, `eventsSinceNumber`, `eventsUntilNumber`, `content`) | `user/Subscription.cruds`, `system/Subscription.cruds` | ✅ Production Ready |
| **`AuditEvent`** | ASTM E2147 / ONC `§170.315(d)(2)` Auditable Events | `read`, `search-type` | `_id`, `date`, `entity`, `patient`, `agent`, `action`, `subtype`, `outcome` | `user/AuditEvent.rs`, `system/AuditEvent.rs` | ✅ Production Ready |
| **`Bundle`** | HL7 FHIR R4 Batch & ACID Transaction | `batch`, `transaction` (`POST`, `PUT`, `PATCH`, `DELETE`, `GET`, `HEAD`, `urn:uuid:` resolution, `ifNoneExist`, `ifMatch`, `ifNoneMatch`, `ifModifiedSince`, conditional `?searchParams` URLs) | N/A | Per-entry SMART scope & compartment validation | ✅ Production Ready |
| **`$export`, `$import` & `Group` (`$everything`, `$add`, `$remove`, `$member-add`, `$member-remove`, `$confirm-attribution-list`, `$atr-summary`, `$pdex-provider-member-match`, `$davinci-data-export`)** | HL7 FHIR Bulk Data Access v2.0.0 / ONC `§170.315(g)(10)`, Zero-JSON Binary Proto3 Bulk Export/Import (`application/x-protobuf`), Da Vinci Member Attribution (ATR), CMS-0057-F / Da Vinci PDex v2.1.0 Provider Access & Payer-to-Payer Data Exchange & Cohort Management | `GET/POST` System (`/$export`), All-Patients (`/Patient/$export`), Active Group Member Cohort (`/Group/{id}/$export`, `/Group/{id}/$everything`, `/Group/{id}/$davinci-data-export`, `POST /Group/{id}/$add`, `POST /Group/{id}/$remove`, `POST /Group/{id}/$member-add`, `POST /Group/{id}/$member-remove`, `POST /Group/{id}/$confirm-attribution-list`, `GET/POST /Group/{id}/$atr-summary`, `POST /Group/$pdex-provider-member-match`), Single-Patient (`/Patient/{id}/$export`), Bulk NDJSON & Binary Proto3 `Bundle` Import (`POST /$import`, `/$import-poll/{jobId}`), Postgres-persisted Async Poll (`/$export-poll/{jobId}`), NDJSON & Proto3 Download (`/$export-file/{jobId}/{file}`) | `_type`, `_since`, `_until`, `_elements`, `_typeFilter`, `patient`, `_outputFormat` (`application/fhir+ndjson`, `application/x-protobuf`), `inputFormat`, `input`, `member`, `memberId`, `attributionPeriod` | `system/*.rs` (Export), `system/*.cruds` (Import), `patient/*.rs` (Single-Patient) | ✅ Production Ready |
| **`ViewDefinition` (`$run`, `$export`, `$sql`) & `$sync-analytics` (HL7 SQL-on-FHIR v2 & Hybrid Analytical Replica)** | HL7 SQL-on-FHIR v2 (`ViewDefinition` Tabular Projection & Zero-JSON SQL Transpiler), End-to-End Binary Proto3 Wire HTTP Transport (`application/x-protobuf` & `application/fhir+protobuf`) & Columnar Analytical Pushdown (`store.AnalyticalStore`) | `GET/POST/PUT/DELETE /ViewDefinition`, `/ViewDefinition/{id}`, `GET/POST /ViewDefinition/$run`, `/ViewDefinition/{id}/$run` (`application/json`, `application/x-ndjson`, `text/csv`, `text/tab-separated-values`, `application/x-protobuf`), `GET/POST /ViewDefinition/$export`, `/ViewDefinition/{id}/$export`, `GET/POST /$sql`, `/ViewDefinition/$sql`, `/ViewDefinition/{id}/$sql` (`?dialect=doris\|postgres\|sqlite`, `application/fhir+json`, `application/x-protobuf`, or `application/sql`), `POST /$sync-analytics` (batched primary → Doris replica backfill) | `patient`, `subject`, `_limit`, `_since`, `_format`, `dialect`, `collection`, `.where()`, `.select()`, `.repeat()`, `.children()`, `.descendants()`, `.ofType()`, `.as()`, `.is()`, `.hasValue()`, `.aggregate()`, `.lowBoundary()`, `.highBoundary()`, `.precision()`, `.escape()`, `.unescape()`, `.comparable()`, `.toQuantity()`, `.convertsToQuantity()`, `.matchesFull()`, `timeOfDay()`, `.trace()`, `.check()`, `.defineVariable()`, `.sort()`, `.sortDesc()`, `.sum()`, `.avg()`, `.min()`, `.max()`, `.join()`, `.count()`, `.distinct()`, `.isDistinct()`, `.union()`, `.intersect()`, `.exclude()`, `.all()`, `.exists()`, `.anyTrue()`, `.allTrue()`, `.anyFalse()`, `.allFalse()`, `extension()`, `.lower()`, `.upper()`, `.length()`, `.last()`, `.skip()`, `.take()`, `coalesce()`, `iif()`, `.replace()`, `.replaceMatches()`, `.matches()`, `.substring()`, `.trim()`, `.toChars()`, `.encode()`, `.decode()`, `.not()`, `.toBoolean()`, `.convertsTo*()`, `.toInteger()`, `.toDecimal()`, `.toString()`, `.toDate()`, `.toDateTime()`, `today()`, `now()`, `.indexOf()`, `.abs()`, `.ceiling()`, `.floor()`, `.round()`, `.sqrt()`, `.exp()`, `.ln()`, `.log()`, `.power()`, `.truncate()`, `~`, `!~`, `in`, `xor`, `implies`, `\|`, `&`, `+`, `-`, `*`, `/`, `div`, `mod`, `.startsWith()`, `.endsWith()`, `.contains()`, multi-`forEach`, `forEachOrNull`, `unionAll`, `where`, `constant`, `%resource`, `%rootResource`, `%context`, `%ucum`, `%sct`, `%loinc`, `getResourceKey()`, `getReferenceKey()`, built-in views (`patient-demographics`, `observation-vitals`, `condition-problems`, `encounter-summary`, `medication-requests`, `immunization-history`, `allergy-intolerances`, `procedure-history`) | `user/ViewDefinition.cruds`, `system/*.rs`, `patient/*.rs` | ✅ Production Ready |
| **`$certify` & `TestScript/$evaluate` (Conformance)** | HL7 FHIR R4 `TestReport` / `TestScript` (AEGIS Touchstone / HL7 Inferno), US Core `v6.1.0` & `v7.0.0`, ONC `(g)(10)`, HL7 SQL-on-FHIR v2, HL7 v2.x & C-CDA R2.1, 110+ HL7 FHIRPath R4 Vectors, All 146 R4 Resource Corpus & 35+ National HL7 IGs | `GET/POST /fhir/r4/{tenant}/$certify`, `GET/POST /fhir/r4/{tenant}/TestScript/$evaluate`, `GET/POST /fhir/r4/{tenant}/TestScript/{id}/$evaluate` & CLI (`task certify`) | 144-check automated `$certify` harness across 10 suites + declarative HL7 `TestScript` runner | Public / Admin / `user/TestScript.rs` | ✅ Production Ready |
| **FHIR NPM `.tgz` Implementation Guide Loader (`$install-ig` & `$igs`)** | HL7 FHIR R4 NPM Package Specification (`package/package.json`), Regional / National / Custom IGs (`StructureDefinition`, `SearchParameter`, `CodeSystem`, `ValueSet`, `ConceptMap`, `CapabilityStatement`, `ImplementationGuide`) | Startup `--ig-package` / `FLINT_IG_PACKAGES` (`--ig-load-examples` / `FLINT_IG_LOAD_EXAMPLES`), `POST /fhir/r4/$install-ig`, `POST /fhir/r4/{tenant}/$install-ig` (plus `$load-ig` alias; accepts raw `.tgz` binary, `Binary`, or `Parameters` with `npmPackage`, `loadExamples`, `reindex`), `GET /fhir/r4/$igs`, `GET /fhir/r4/{tenant}/$igs` | Topological dependency resolution, zip-bomb & path-traversal hardening, automatic registration into `$validate` (`url\|version` + required `ValueSet` bindings), `spidx_*` search extraction + optional `$reindex`, `$expand`/`$lookup`/`$subsumes`/`$translate`, `$snapshot`, `$implements` & `CapabilityStatement` | `system/*.cruds`, `user/ImplementationGuide.cruds` (Install), `user/ImplementationGuide.rs` / `system/*.rs` (List) | ✅ Production Ready |
| **Legacy Clinical Bridge (`$ingest-hl7v2`, MLLP TCP, `$import-ccda`, `Patient/$ccda`)** | HL7 v2.3–v2.8 (`ADT^A01/A03/A04/A08`, `ORU^R01`, `VXU^V04`, `ORM^O01`), MLLP v1 (`0x0B ... 0x1C 0x0D`) & ONC `§170.315(b)(1)` C-CDA R2.1 CCD (Patient header + 8 clinical sections) | `POST /fhir/r4/{tenant}/$ingest-hl7v2` (raw ER7 or `Parameters`), MLLP v1 TCP listener (`--mllp-addr` / `FLINT_MLLP_ADDR`), `POST /fhir/r4/{tenant}/$import-ccda` (raw `application/cda+xml`, `Parameters`, `Binary`, `DocumentReference`, `?persist=false`), `GET/POST /Patient/{id}/$ccda` & `/Patient/$ccda` | Deterministic idempotent `PUT` `transaction` `Bundle` mapping + `Provenance`, `AA`/`AE`/`AR` `ACK` responders, XXE/DOCTYPE/depth hardening & OID/LOINC/SNOMED/RxNorm crosswalks | `user/*.cruds`, `patient/Patient.rs` (`Patient/$ccda` compartment) | ✅ Production Ready |

---

## Installation & Quickstart

`flintd` is a **single, self-contained pure-Go binary (`CGO_ENABLED=0`) and multi-arch OCI container** that embeds all SQL schema migrations for PostgreSQL, SQLite, and Apache Doris.

### Option 1: Zero-Dependency Single Binary (Homebrew, Installer, or `go install` — No Docker Needed)

Install `flintd` on macOS or Linux via Homebrew, the one-line POSIX installer (SHA-256 verified against `checksums.txt`), `go install`, or [GitHub Releases](https://github.com/flint-fhir/flint/releases), and launch a complete FHIR R4 server with zero external services:

```bash
# A) Homebrew (macOS & Linux — installs flintd, flint-mcp, flint-seed, flint-certify)
brew install flint-fhir/tap/flint

# B) One-line POSIX installer (macOS & Linux amd64/arm64, SHA-256 verified)
curl -fsSL https://raw.githubusercontent.com/flint-fhir/flint/main/install.sh | sh

# C) Install from source with Go 1.26+ (CGO_ENABLED=0)
CGO_ENABLED=0 go install github.com/flint-fhir/flint/cmd/flintd@v0.7.3

# Start flintd backed by embedded SQLite WAL (use :memory: for ephemeral sandboxes)
flintd --store=sqlite --sqlite-dsn=flint.db

# Optional: load one or more HL7 FHIR R4 NPM (.tgz) Implementation Guide packages on startup
flintd --store=sqlite --sqlite-dsn=flint.db --ig-package=./igs/my-org-ig-1.0.0.tgz

# Or install an IG archive dynamically at runtime over HTTP (with automatic SearchParameter $reindex)
curl -fsS -X POST "http://localhost:8080/fhir/r4/default/\$install-ig?reindex=true" \
  -H "Content-Type: application/gzip" \
  --data-binary @./igs/my-org-ig-1.0.0.tgz
```

### Option 1B: Embed Flint as a Pure-Go Library (`CGO_ENABLED=0` SDK)

Because `server/` depends only on `store.Store` and `store.AnalyticalStore`, you can mount a complete FHIR R4, US Core v6.1.0/v7.0.0, HL7 IPA v1.0.0, SMART v2, and SQL-on-FHIR v2 server inside any standard Go `net/http` service, CLI, or desktop clinical app with `CGO_ENABLED=0` (see [`examples/embedded-sqlite/`](examples/embedded-sqlite/)):

```go
db, _ := sql.Open("sqlite", "clinical.db")
_ = sqlite.RunMigrations(ctx, db, sqlite.JournalWAL)
sqStore := sqlite.New(db, sqlite.WithJournalMode(sqlite.JournalWAL), sqlite.WithDSN("clinical.db"))
_ = sqStore.LoadFromDB(ctx)

srv := server.New(sqStore, logger)
srv.SetAnalyticalStore(sqStore)
srv.SetReferentialIntegrity(server.ReferentialIntegrityStrict)
server.RegisterDefaultResourceTypes(srv)

http.ListenAndServe("127.0.0.1:8080", srv.Handler())
```

### Option 2: Docker Compose (PostgreSQL 16 + FHIR Server + Seeded US Core Cohort)

Run `flintd` + PostgreSQL 16 and automatically seed the 62-resource US Core v6.1.0 & v7.0.0 + HL7 IPA `"demo"` cohort with one command:

```bash
curl -fsSL https://raw.githubusercontent.com/flint-fhir/flint/main/docker-compose.yml -o docker-compose.yml
docker compose --profile seed up -d
```

*(Or from a cloned repository: `docker compose --profile seed up -d --build` or `task compose-up`)*

Once running, open:
* **Interactive SMART v2 Sandbox & Clinical Recipe Runner (`$docs`)**: [http://localhost:8080/fhir/r4/demo/$docs](http://localhost:8080/fhir/r4/demo/$docs)
* **Live 144-Check Conformance `TestReport` (`$certify`)**: [http://localhost:8080/fhir/r4/demo/$certify](http://localhost:8080/fhir/r4/demo/$certify)
* **Proto-Compiled OpenAPI 3.1.0 Spec (`v0.7.3`)**: [http://localhost:8080/fhir/r4/demo/openapi.json](http://localhost:8080/fhir/r4/demo/openapi.json)

### Option 3: Container Image (`ghcr.io/flint-fhir/flint`)

Run the prebuilt multi-arch container (`linux/amd64`, `linux/arm64`) over SQLite, PostgreSQL, Apache Doris, or Hybrid OLTP+OLAP:

```bash
# A) Zero-dependency container with embedded SQLite WAL
docker run --rm -p 8080:8080 \
  ghcr.io/flint-fhir/flint:0.7.3 --store=sqlite --sqlite-dsn=/tmp/flint.db

# B) Production PostgreSQL OLTP (auto-applies embedded migrations on startup)
docker run --rm -p 8080:8080 \
  -e FLINT_POSTGRES_DSN="postgres://flint:flint@host.docker.internal:5432/flint?sslmode=disable" \
  ghcr.io/flint-fhir/flint:0.7.3

# C) Hybrid OLTP (PostgreSQL) + MPP OLAP (Apache Doris)
docker run --rm -p 8080:8080 \
  -e FLINT_POSTGRES_DSN="postgres://flint:flint@host.docker.internal:5432/flint?sslmode=disable" \
  -e FLINT_DORIS_DSN="root:@tcp(host.docker.internal:9030)/flint" \
  ghcr.io/flint-fhir/flint:0.7.3 --store=postgres --analytics-store=doris
```

Seed the US Core `"demo"` cohort or run the 144-check certification CLI using the same container image:

```bash
# Seed the 62-resource US Core v6.1.0 & v7.0.0 + HL7 IPA cohort into tenant "demo"
docker run --rm --entrypoint /usr/local/bin/seed \
  ghcr.io/flint-fhir/flint:0.7.3 -url http://host.docker.internal:8080 -tenant demo

# Run the 144-check conformance certification suite (10 suites)
docker run --rm --entrypoint /usr/local/bin/certify \
  ghcr.io/flint-fhir/flint:0.7.3 -url http://host.docker.internal:8080 -tenant demo
```

### Runtime Configuration (`flintd` CLI Flags & Environment Variables)

CLI flags: `--version`, `--store=postgres|sqlite|doris`, `--analytics-store=doris|sqlite|none`, `--sqlite-dsn=flint.db|:memory:`, `--tenant-isolation=schema|shared`, `--referential-integrity=lenient|strict`, `--ig-package=<path>`, `--ig-load-examples`, `--mllp-addr=<host:port>`, `--mllp-tenant=<slug>`, `--tx-server-url=<url>`, `--tx-timeout=5s`, `--tx-cache-ttl=15m`, `--tx-cache-max-entries=4096`, `--tx-auth-header=<hdr>`, `--tx-fail-open=true|false`.

| Environment Variable | Default | Backend / Scope | Description |
|:---------------------|:--------|:----------------|:------------|
| `FLINT_STORE_BACKEND` | `postgres` | All | Primary operational `store.Store` backend: `postgres`, `sqlite`, or `doris` (also `--store`) |
| `FLINT_ANALYTICS_BACKEND` | `none` | Hybrid OLAP | Optional `store.AnalyticalStore` replica paired via `HybridStore`: `doris`, `sqlite`, or `none` (also `--analytics-store`) |
| `FLINT_REFERENTIAL_INTEGRITY` | `lenient` | API Layer | Referential integrity mode (`lenient` or `strict` — rejects dangling local references with `422` and inbound-referenced deletes with `409 Conflict` unless `?_cascade=delete` is passed; also `--referential-integrity`) |
| `FLINT_ADDR` | `:8080` | API Layer | HTTP listen address |
| `FLINT_POSTGRES_DSN` | `postgres://flint:flint@localhost:5432/flint?sslmode=disable` | `postgres` | PostgreSQL connection string (auto-runs embedded migrations on boot) |
| `FLINT_TENANT_ISOLATION` | `schema` | `postgres` | Multi-tenant physical isolation mode: `schema` (`tenant_<slug>` schemas) or `shared` (PostgreSQL RLS) |
| `FLINT_TENANT_AUTO_PROVISION` | `true` | `postgres` | Automatically provision `tenant_<slug>` schema on first write (`false` disables auto-provisioning) |
| `FLINT_TENANT_ROLE_SWITCH` | `false` | `postgres` | Enable per-transaction PostgreSQL `SET LOCAL ROLE` tenant role switching |
| `FLINT_SQLITE_DSN` | `flint.db` | `sqlite` | SQLite database file path or `:memory:` (pure-Go `modernc.org/sqlite`, also `--sqlite-dsn`) |
| `FLINT_SQLITE_JOURNAL_MODE` | `WAL` | `sqlite` | SQLite journal mode (`WAL`, `DELETE`, `MEMORY`) |
| `FLINT_DORIS_DSN` | `root:@tcp(127.0.0.1:9030)/flint` | `doris` | Apache Doris MySQL-protocol DSN (`NormalizeDSN` enforces `interpolateParams=true`, `parseTime=true`, `loc=UTC`) |
| `FLINT_DORIS_DATABASE` | `flint` | `doris` | Target Apache Doris base/cluster database name |
| `FLINT_DORIS_GROUP_COMMIT` | *(server default)* | `doris` | Doris group-commit mode (`async_mode`, `sync_mode`, or `off_mode`) |
| `FLINT_DORIS_TENANT_ISOLATION` | `shared` | `doris` | Doris isolation mode: `shared` tables by `tenant_id` or `database` (`tenant_<slug>`) |
| `FLINT_DORIS_AUTO_PROVISION` | `false` *(`true` in `database` mode)* | `doris` | Auto-provision `tenant_<slug>` databases and tables on first tenant access |
| `FLINT_DORIS_REPLICATION_NUM` | `1` | `doris` | Doris table `"replication_num"` property for newly created tables |
| `FLINT_DORIS_REQUIRE_NON_ROOT` | `false` | `doris` | Reject empty, `root`, and `admin` principals in `FLINT_DORIS_DSN` |
| `FLINT_DORIS_WORKLOAD_GROUP` | *(empty)* | `doris` | Doris `workload_group` injected via `SELECT /*+ SET_VAR(...) */` hints |
| `FLINT_DORIS_COMPUTE_GROUP` | *(empty)* | `doris` | Doris `compute_group` injected via `SELECT /*+ SET_VAR(...) */` hints |
| `FLINT_DORIS_EXEC_MEM_LIMIT` | `0` *(default)* | `doris` | Per-query `exec_mem_limit` bytes via `SELECT /*+ SET_VAR(...) */` |
| `FLINT_DORIS_CPU_THREADS` | `0` *(default)* | `doris` | `parallel_pipeline_task_num` via `SELECT /*+ SET_VAR(...) */` |
| `FLINT_DORIS_QUERY_TIMEOUT` | `0` *(default)* | `doris` | Per-query `query_timeout` seconds via `SELECT /*+ SET_VAR(...) */` |
| `FLINT_DORIS_LOCK_POSTGRES_DSN` | *(empty)* | `doris` | Optional PostgreSQL DSN for multi-replica `PostgresRowLocker` UNLOGGED lease coordination |
| `FLINT_OIDC_ISSUER` | *(empty — dev mode)* | Auth | Enable external OIDC / SMART v2 JWT validation |
| `FLINT_OIDC_AUDIENCE` | *(empty)* | Auth | Expected JWT `aud` claim |
| `FLINT_OIDC_JWKS_URL` | *(`<issuer>/.well-known/jwks.json`)* | Auth | Override IdP JWKS endpoint URL |
| `FLINT_OIDC_SIGNING_ALGS` | `RS256,ES256` | Auth | Comma-separated accepted asymmetric JWS algorithms (`RS*/PS*/ES*`) |
| `FLINT_OIDC_ROLE_TO_SCOPES` | *(empty)* | Auth | Role-to-SMART-scope mapping (JSON object or `role=scopes;...`) |
| `FLINT_IDENTITY_TRUST_FILE` | *(empty — also `PLATFORM_IDENTITY_TRUST_FILE`)* | Auth | JSON multi-issuer trust document (`grantMap`/`list`/`none`, `subjectClaim`, `jwks`/`jwksUrl`, `caCertFile`, `act`) |
| `FLINT_TRUST_PRINCIPALS_JSON` | *(empty)* | Auth | Optional JSON array of workload `TrustPrincipal` allowlist rules |
| `FLINT_AUTH_PROVIDER` | `oidc` (`oidc` \| `zitadel`) | Auth | Identity provider claim mapper |
| `FLINT_ZITADEL_TENANT_FROM_DOMAIN` | `false` | Auth | Derive Flint tenant slug from Zitadel organization primary domain |
| `FLINT_SMART_AUTH_URL` | `/oauth2/authorize` | Auth | Advertised OAuth2 authorization endpoint in `/.well-known/smart-configuration` |
| `FLINT_SMART_TOKEN_URL` | `/oauth2/token` | Auth | Advertised OAuth2 token endpoint in `/.well-known/smart-configuration` |
| `FLINT_REQUIRE_AUTH` | `false` | Security | Fail closed at boot if no `TokenValidator` is configured; reject unauthenticated calls |
| `FLINT_REQUIRE_TENANT_CLAIM` | `false` | Security | Reject tokens lacking an active tenant or tenant grant (`403 Forbidden`) |
| `FLINT_DISABLE_UNAUTH_ENDPOINTS` | `false` | Security | Require auth on public `$bulk-publish`, `$uds-plus-*`, and `$health-cards-*` routes |
| `FLINT_ALLOWED_ORIGINS` | `*` *(when empty)* | Security | Comma-separated CORS origin allowlist |
| `FLINT_TENANT_HEADER` | `X-Azra-Tenant-Id` | Routing | HTTP header for flat `/fhir/r4/...` tenant routing (`-`/`none` disables) |
| `FLINT_REQUIRE_TENANT_HEADER` | `false` | Routing | Require configured tenant header on clinical FHIR endpoints (`400`) |
| `FLINT_LOCK_REFERENTIAL_INTEGRITY` | `false` | Safeguards | Ignore per-request `X-Flint-Referential-Integrity` header overrides |
| `FLINT_LOCAL_REFERENCES_ONLY` | `false` | Safeguards | Reject external `http(s)://` and unresolved `urn:` references (`422`) |
| `FLINT_MAX_BUNDLE_BYTES` | `52428800` *(50 MiB)* | Safeguards | Maximum `Bundle` payload size (`413`) |
| `FLINT_MAX_BUNDLE_ENTRIES` | `0` *(unlimited)* | Safeguards | Maximum entries permitted per `Bundle` (`413`) |
| `FLINT_DENIED_RESOURCE_TYPES` | *(empty)* | Safeguards | Comma-separated FHIR resource types blocked with `403 Forbidden` |
| `FLINT_RATE_LIMIT_RPS` / `FLINT_RATE_LIMIT_BURST` | `0` *(disabled)* | Safeguards | Per-tenant token-bucket rate limit & burst (`429 Retry-After`) |
| `FLINT_IDEMPOTENCY_TTL` | `24h` | Reliability | TTL for cluster-persisted `Idempotency-Key` / `X-Idempotency-Key` entries |
| `FLINT_TX_SERVER_URL` | *(empty — local only)* | Terminology | Optional upstream FHIR R4 terminology server base URL (e.g. `https://tx.fhir.org/r4`; also `--tx-server-url`) |
| `FLINT_TX_TIMEOUT` | `5s` | Terminology | Per-request timeout for federated terminology calls (also `--tx-timeout`) |
| `FLINT_TX_CACHE_TTL` | `15m` | Terminology | In-memory LRU cache TTL for federated terminology responses (`-1s` disables; also `--tx-cache-ttl`) |
| `FLINT_TX_CACHE_MAX_ENTRIES` | `4096` | Terminology | Maximum cached federated terminology entries (also `--tx-cache-max-entries`) |
| `FLINT_TX_AUTH_HEADER` | *(empty)* | Terminology | Optional `Authorization` or custom `Header: Value` sent to upstream terminology server (also `--tx-auth-header`) |
| `FLINT_TX_FAIL_OPEN` | `true` | Terminology | Fail-open (`true`) or fail-closed (`false`) when upstream terminology server is unreachable (also `--tx-fail-open`) |
| `FLINT_MLLP_ADDR` | *(empty — disabled)* | HL7 v2 MLLP | Optional TCP listen address for HL7 v2.x MLLP v1 (`0x0B...0x1C 0x0D`) ingestion (e.g. `:2575`; also `--mllp-addr`) |
| `FLINT_MLLP_TENANT` | `default` | HL7 v2 MLLP | Target tenant slug for inbound MLLP TCP messages (also `--mllp-tenant`) |
| `FLINT_AUTOMQ_BROKERS` | *(empty — disabled)* | CDC Add-On | Comma-separated Kafka/AutoMQ brokers for `pkg/cdc` resource event streaming |
| `FLINT_SCHEMA_REGISTRY_URL` | *(empty)* | CDC Add-On | Optional Schema Registry endpoint for AutoMQ Table Topic registration |

---

### Option 4: Contributor Development Environment (Nix + `k3d` Kubernetes)

Flint also provides a hermetic contributor environment with Nix, direnv, and `k3d`:

```bash
# Clone the repository & enter hermetic Nix shell
git clone https://github.com/flint-fhir/flint.git
cd flint
direnv allow # or: nix develop

# Option A: 1-command Kubernetes deployment (k3d + Postgres + flintd + demo cohort)
task k3d-up

# Option B: Local binary development against k3d Postgres
task dev
task build
task run
task seed
task certify
```

### Run Benchmarks & Tests

```bash
# Run Go unit, property, and integration tests
task test

# Run automated US Core v6.1.0 & v7.0.0 / ONC (g)(10) conformance certification suite
task certify

# Run high-throughput HTTP load test
task bench-http

# Run direct Postgres store load test
task bench-store
```

---

## Copy-Pasteable API Cookbook (`curl`)

After running `task run` and `task seed`, you can explore the seeded `"demo"` tenant (`2 Practitioners`, `3 Patients`, `3 Encounters`, `2 Conditions`, `5 Observations`) directly from your terminal:

```bash
# 1. Assemble Alice Wonderland's complete longitudinal chart ($everything)
curl -s "http://localhost:8080/fhir/r4/demo/Patient/pat-alice-001/\$everything" | jq .

# 2. Search heart rate Observations > 70 bpm and include the referenced Patient
curl -s "http://localhost:8080/fhir/r4/demo/Observation?code=8867-4&value-quantity=gt70&_include=Observation:patient" | jq .

# 3. Chained search: find all Observations for patients with family name "Wonderland"
curl -s "http://localhost:8080/fhir/r4/demo/Observation?patient.family=Wonderland" | jq .

# 4. Date range search: find Encounters between 2026-01-01 and 2026-02-01
curl -s "http://localhost:8080/fhir/r4/demo/Encounter?date=ge2026-01-01&date=le2026-02-01" | jq .

# 5. Conditional Create (If-None-Exist): idempotently return existing Patient if MRN-1001 exists
curl -i -X POST "http://localhost:8080/fhir/r4/demo/Patient" \
  -H "Content-Type: application/fhir+json" \
  -H "If-None-Exist: identifier=http://hospital.example.org/mrn|MRN-1001" \
  -d '{"resourceType":"Patient","name":[{"family":"Wonderland","given":["Alice"]}]}'

# 6. Optimistic concurrency control (If-Match) + Version History (_history)
curl -i -X PUT "http://localhost:8080/fhir/r4/demo/Patient/pat-alice-001" \
  -H "Content-Type: application/fhir+json" \
  -H 'If-Match: W/"1"' \
  -d '{"resourceType":"Patient","id":"pat-alice-001","active":true,"gender":"female","birthDate":"1985-04-12","name":[{"family":"Wonderland","given":["Alice","Marie"]}]}'

curl -s "http://localhost:8080/fhir/r4/demo/Patient/pat-alice-001/_history" | jq .

# 7. Transaction Bundle with intra-bundle urn:uuid: reference resolution
curl -s -X POST "http://localhost:8080/fhir/r4/demo" \
  -H "Content-Type: application/fhir+json" \
  -d '{
    "resourceType": "Bundle",
    "type": "transaction",
    "entry": [
      {
        "fullUrl": "urn:uuid:11111111-2222-3333-4444-555555555555",
        "resource": {"resourceType": "Patient", "name": [{"family": "Curie", "given": ["Marie"]}], "gender": "female"},
        "request": {"method": "POST", "url": "Patient"}
      },
      {
        "fullUrl": "urn:uuid:66666666-7777-8888-9999-000000000000",
        "resource": {
          "resourceType": "Observation",
          "status": "final",
          "code": {"coding": [{"system": "http://loinc.org", "code": "8867-4"}]},
          "subject": {"reference": "urn:uuid:11111111-2222-3333-4444-555555555555"},
          "valueQuantity": {"value": 68, "unit": "/min", "system": "http://unitsofmeasure.org", "code": "/min"}
        },
        "request": {"method": "POST", "url": "Observation"}
      }
    ]
  }' | jq .

# 8. Validate a FHIR R4 resource without persisting ($validate)
curl -s -X POST "http://localhost:8080/fhir/r4/demo/Patient/\$validate" \
  -H "Content-Type: application/fhir+json" \
  -d '{"resourceType":"Patient","gender":"female","birthDate":"1990-05-15","name":[{"family":"Doe"}]}' | jq .

# 9. Query HIPAA / ONC Security AuditEvents
curl -s "http://localhost:8080/fhir/r4/demo/AuditEvent?patient=pat-alice-001&_count=5" | jq .

# 10. Bulk Data Access ($export) — Direct NDJSON Streaming (ONC (g)(10))
curl -s "http://localhost:8080/fhir/r4/demo/Patient/pat-alice-001/\$export?_type=Patient,Observation" \
  -H "Accept: application/fhir+ndjson"

# 11. Bulk Data Access ($export) — Async Kick-Off (202 Accepted) + Job Status Poll + NDJSON File Download
curl -i -s "http://localhost:8080/fhir/r4/demo/\$export?_type=Patient,Condition,Observation" \
  -H "Prefer: respond-async" \
  -H "Accept: application/fhir+json"

# 12. Inspect the Protobuf-compiled OpenAPI 3.1.0 specification
curl -s "http://localhost:8080/fhir/r4/demo/openapi.json" | jq '.components.schemas.Patient | {title, proto: ."x-protobuf-full-name", fields: (.properties | keys)}'

# 13. Zero-JSON Binary Proto3 HTTP Wire Read (google.fhir.r4.core.Patient bytes, ~16x smaller than JSON)
curl -s "http://localhost:8080/fhir/r4/demo/Patient/pat-alice-001" \
  -H "Accept: application/x-protobuf" | wc -c

# 14. HL7 SQL-on-FHIR v2 — Run a tabular ViewDefinition as CSV or compile zero-JSON SQL for Postgres/SQLite/Doris
curl -s "http://localhost:8080/fhir/r4/demo/ViewDefinition/patient-demographics/\$run?_format=csv"
curl -s "http://localhost:8080/fhir/r4/demo/ViewDefinition/patient-demographics/\$sql?dialect=doris" | jq -r '.parameter[] | select(.name=="sql") | .valueString'
```

---

## API Reference

Flint implements standard FHIR R4 REST API interactions:

### Batch / Transaction Bundles
```http
POST /fhir/r4/{tenant}
Content-Type: application/fhir+json

{
  "resourceType": "Bundle",
  "type": "transaction",
  "entry": [
    {
      "resource": {
        "resourceType": "Patient",
        "id": "pat-123",
        "name": [{"family": "Smith", "given": ["Jane"]}],
        "gender": "female"
      },
      "request": { "method": "PUT", "url": "Patient/pat-123" }
    }
  ]
}
```

### Resource Interactions
* **Point Read**: `GET /fhir/r4/{tenant}/{resourceType}/{id}` (supports `_summary=true|text|data` and `_elements=...` with `SUBSETTED` tag; returns `ETag: W/"<version>"` and `Last-Modified`; `410 Gone` if deleted)
* **Version Read (`vread`)**: `GET /fhir/r4/{tenant}/{resourceType}/{id}/_history/{vid}` (supports `_summary=true|text|data` and `_elements=...` projection)
* **History (`_history`)**: Instance (`GET /fhir/r4/{tenant}/{resourceType}/{id}/_history`), Type (`GET /fhir/r4/{tenant}/{resourceType}/_history`), and System (`GET /fhir/r4/{tenant}/_history`) with `_since`, `_at` (point-in-time/period currency and comparators), `_list`, `_summary` (`count`, `true`, `text`, `data`), `_elements`, `_count`, `_offset`, `Bundle.link` (`self`/`next`/`previous`), and `entry.response.location`
* **Create & Conditional Create (`If-None-Exist`)**: `POST /fhir/r4/{tenant}/{resourceType}` (`201 Created` + `Location` + `ETag`; when `If-None-Exist` header or Bundle `request.ifNoneExist` matches 1 existing resource, returns `200 OK` idempotently; returns `412 Precondition Failed` on multiple matches)
* **Update / Create-on-Update & Conditional Update**: `PUT /fhir/r4/{tenant}/{resourceType}/{id}` and `PUT /fhir/r4/{tenant}/{resourceType}?{searchParams}` (supports optimistic concurrency via `If-Match: W/"<version>"`, returning `412 Precondition Failed` on version conflict)
* **FHIRPath Patch, JSON Patch, Merge Patch & Conditional Patch**: `PATCH /fhir/r4/{tenant}/{resourceType}/{id}` and `PATCH /fhir/r4/{tenant}/{resourceType}?{searchParams}` (`application/fhir+json` HL7 FHIRPath Patch `Parameters`, `application/json-patch+json` RFC 6902, and `application/merge-patch+json` RFC 7396)
* **Soft Delete, Cascade Delete (`?_cascade=delete`) & Conditional Delete (Single & Multiple `_count`)**: `DELETE /fhir/r4/{tenant}/{resourceType}/{id}` and `DELETE /fhir/r4/{tenant}/{resourceType}?{searchParams}` (`204 No Content` + tombstone version `ETag`; supports `If-Match: W/"<version>"` optimistic concurrency returning `412 Precondition Failed` on version conflict, `?_cascade=delete` recursive transitive inbound dependency deletion, strict inbound delete conflict protection (`409 Conflict` under `--referential-integrity=strict`), `_count` for multiple conditional deletion, and `Prefer: return=OperationOutcome`)
* **All 5 FHIR R4 Compartments (`Patient`, `Encounter`, `Practitioner`, `RelatedPerson`, `Device`, Wildcard `/*` & `$everything`)**: `GET/POST /fhir/r4/{tenant}/Patient/{id}/$everything`, `GET/POST /fhir/r4/{tenant}/Encounter/{id}/$everything` (with `_type`, `_typeFilter`, `_since`, `_count`, `_offset`), `GET/POST /fhir/r4/{tenant}/{compartmentType}/{id}/{resourceType}` (including `POST .../_search`), and Wildcard Multi-Type `GET/POST /fhir/r4/{tenant}/{compartmentType}/{id}/*`
* **Terminology Services (`$expand`, `$validate-code`, `$lookup`)**:
  * `GET/POST /fhir/r4/{tenant}/ValueSet/$expand` & `/ValueSet/{id}/$expand`
  * `GET/POST /fhir/r4/{tenant}/ValueSet/$validate-code` & `/ValueSet/{id}/$validate-code`
  * `GET/POST /fhir/r4/{tenant}/CodeSystem/$lookup` & `/CodeSystem/{id}/$lookup`
* **Subscriptions (`rest-hook`)**: `POST/PUT /fhir/r4/{tenant}/Subscription` (automatically activates `"requested"` → `"active"` and delivers HTTP `POST` webhooks on matching resource writes)
* **Bulk Data Access (`$export` — ONC `(g)(10)`)**:
  * System-level: `GET /fhir/r4/{tenant}/$export?_type=Patient,Observation&_since=2025-01-01T00:00:00Z`
  * All-Patients Compartment: `GET /fhir/r4/{tenant}/Patient/$export`
  * Group Cohort Compartment: `GET /fhir/r4/{tenant}/Group/{id}/$export`
  * Single-Patient Compartment: `GET /fhir/r4/{tenant}/Patient/{id}/$export`
  * Async Job Status Poll & Cancel (persisted via `store.Store`): `GET /fhir/r4/{tenant}/$export-poll/{jobId}` & `DELETE /fhir/r4/{tenant}/$export-poll/{jobId}`
  * NDJSON File Download: `GET /fhir/r4/{tenant}/$export-file/{jobId}/{ResourceType}.ndjson`
* **Automated Conformance & Certification (`$certify`)**: `GET /fhir/r4/{tenant}/$certify` and `POST /fhir/r4/{tenant}/$certify` (executes 144 end-to-end conformance checks across 10 suites covering FHIR R4, US Core v6.1.0 & v7.0.0, SMART v2, Terminology, Subscriptions, SDC, ONC `(g)(10)`, Da Vinci, CARIN, CodeX, Genomics, SANER/NHSN, PACIO, Gravity SDOH, Vulcan, FAST, `TestScript/$evaluate`, HL7 v2.x `$ingest-hl7v2`, C-CDA R2.1 `$import-ccda`/`$ccda`, and SQL-on-FHIR v2 / Binary Proto3 & Bidirectional XML Wire Transport in an isolated sandbox and returns an HL7 FHIR R4 `TestReport` resource)
* **Validate**: `POST /fhir/r4/{tenant}/{resourceType}/$validate`, `POST /fhir/r4/{tenant}/$validate`, and `GET/POST /fhir/r4/{tenant}/{resourceType}/{id}/$validate` (supports FHIR JSON, HL7 FHIR R4 XML `application/fhir+xml`, and zero-JSON binary Proto3 `application/x-protobuf` / `application/fhir+protobuf` request/response `OperationOutcome` payloads)
* **Search**: `GET /fhir/r4/{tenant}/{resourceType}?{searchParams}&_count=20&_offset=0` and `POST /fhir/r4/{tenant}/{resourceType}/_search` (includes `Bundle.link` `self`/`next`/`previous` pagination)
* **Security Audit Log (`AuditEvent`)**: `GET /fhir/r4/{tenant}/AuditEvent?entity=Patient/123&outcome=0&agent=Practitioner/dr-smith` and `GET /fhir/r4/{tenant}/AuditEvent/{id}`
* **CapabilityStatement**: `GET /fhir/r4/{tenant}/metadata`
* **Proto-Compiled OpenAPI 3.1.0 Spec**: `GET /fhir/r4/{tenant}/openapi.json` and `GET /fhir/r4/openapi.json`
* **Interactive API & Conformance Explorer (`$docs`)**: `GET /fhir/r4/{tenant}/$docs` and `GET /fhir/r4/$docs`
* **SMART Discovery**: `GET /fhir/r4/{tenant}/.well-known/smart-configuration`
* **Operational Probes & Prometheus Metrics**: `GET /healthz`, `GET /readyz`, and `GET /metrics` (also accessible under `/fhir/r4/{tenant}/healthz`, `/readyz`, `/metrics`)

### FHIR Conformance & Validation Engine (`pkg/validation`)
Flint validates incoming FHIR resources prior to persistence and exposes standard validation operations:
* **StructureDefinition, Slicing (`discriminator`) & `fixed[x]` / `pattern[x]` Enforcement**: Validates elements against official HL7 FHIR R4, US Core v6.1.0/v7.0.0, and HL7 IPA v1.0.0 StructureDefinitions, including custom `ElementDefinition.slicing` (`value`, `pattern`, `type`, `profile`, `exists` discriminators; `open`, `closed`, `openAtEnd` rules; `ordered` slices; per-slice `min`/`max` and child constraints) and `fixed[x]` / `pattern[x]` structural subsumption. Undeclared elements are rejected in strict mode (`structure`).
* **Cardinality Verification**: Mandatory 1..1 elements (e.g., `Observation.status`, `Observation.code`, `Condition.subject`, `Encounter.status`, `Encounter.class`) must be present and non-empty (`required`).
* **Required ValueSets**: Bound code elements (e.g., `AdministrativeGender`, `ObservationStatus`, `ConditionClinicalStatus`, `EncounterStatus`) are strictly matched against canonical ValueSets (`code-invalid`).
* **Primitive Format Constraints**: Primitive fields (`id`, `date`, `dateTime`, `instant`) are validated against FHIR regex patterns (`value`).
* **OperationOutcome Diagnostics**: Detailed, structured responses with issue severities, diagnostic reasons, and FHIRPath element expressions (e.g. `Observation.status`).
* **Standard `$validate` Operation**: Supports resource-level (`POST /fhir/r4/{tenant}/{resourceType}/$validate`) and system-level (`POST /fhir/r4/{tenant}/$validate`) operations, accepting raw JSON or FHIR `Parameters` payloads without persisting to storage.
* **Bundle Validation**: Transaction bundles validate all resource entries before commit, guaranteeing transaction atomicity.
* **Property-Based Testing**: Validated using generative property testing with [Hegel](https://hegel.dev) to ensure parser invariance and fuzzing safety.

### Advanced FHIR Search Engine
Flint implements high-performance relational search against the covering `spidx_*` index tables:
* **Date Range Queries (Precision-Aware Intervals)**: Supports FHIR prefix comparators (`eq`, `ne`, `lt`, `le`, `gt`, `ge`, `sa`, `eb`, `ap`) and precision-aware `YYYY` / `YYYY-MM` / `YYYY-MM-DD` intervals over `spidx_date`:
  ```http
  GET /fhir/r4/tenant-a/Patient?birthdate=ge1980-01-01&birthdate=le1995-12-31
  ```
* **Quantity Queries**: Supports comparator prefixes (`gt`, `lt`, `ge`, `le`, `eq`), systems, units, and multi-value ranges over `spidx_quantity`:
  ```http
  GET /fhir/r4/tenant-a/Observation?value-quantity=gt70|http://unitsofmeasure.org|kg
  ```
* **Search Modifiers (`:exact`, `:contains`, `:not`, `:missing`) & Multi-Field `_sort`**:
  ```http
  GET /fhir/r4/tenant-a/Patient?family:exact=Smith&given:contains=al&gender:not=male&_sort=-birthdate,family
  ```
* **Include, Reverse Include (`:iterate`) & Reverse Chaining (`_has`)**:
  ```http
  GET /fhir/r4/tenant-a/Observation?code=29463-7&_include=Observation:patient&_include:iterate=Patient:organization
  GET /fhir/r4/tenant-a/Patient?_has:Observation:patient:code=8867-4&_revinclude=Observation:patient
  ```
* **Chained Searches & Result Projection (`_summary`, `_elements`, `_total=none`)**:
  ```http
  GET /fhir/r4/tenant-a/Observation?patient.name=smith&_summary=true
  GET /fhir/r4/tenant-a/Patient?_elements=name,gender,birthDate&_total=none
  ```

---

## SMART on FHIR v2 & Identity Architecture

Flint functions as a high-performance **FHIR Resource Server (RS)** with built-in SMART on FHIR v2 OAuth2/PKCE (`S256`), refresh token rotation/downscoping, and RFC 7009 token revocation, while also supporting external OpenID Connect (OIDC) Identity Providers.

```mermaid
flowchart LR
    Client["SMART on FHIR App\n(EHR / Patient App)"]
    IdP["Identity Provider / Auth Server\n(Built-in SMART v2 / Zitadel / Keycloak / Okta)"]
    Flint["Flint FHIR Server\n(Resource Server)"]

    Client -->|1. Authenticate & Request Scopes| IdP
    IdP -->|2. Issue Signed Bearer JWT| Client
    Client -->|3. FHIR Request + Bearer Token| Flint
    Flint -->|4. Verify JWKS & Scopes via TokenValidator| Flint
    Flint -->|5. Authorized FHIR Bundle| Client
```

### Decoupled `TokenValidator` Interface (`pkg/auth`)
Flint protects endpoints through a pluggable interface:
* **`OIDCValidator`**: Standard OIDC and JWKS caching with RS256/ES256 verification and refresh rate-limiting (compatible with Okta, Azure AD, Keycloak, Auth0).
* **`ZitadelValidator`**: Specialized decorator mapping Zitadel organization domains to Flint tenant schemas, user metadata to patient IDs, and project roles to clinical SMART scopes.
* **`MockTokenValidator`**: In-memory ECDSA P-256 keypair signer and validator enabling sub-millisecond, zero-dependency unit tests.

### Security Guarantees
1. **SMART v1 & v2 Scopes (Including Granular Sub-Resource Filters)**: Enforces action permissions (`c`, `r`, `u`, `d`, `s`) and granular query constraints (e.g., `patient/Observation.rs?category=http://terminology.hl7.org/CodeSystem/observation-category|vital-signs`) across search, point reads, `vread`, `_history`, `PATCH`, `_include`, `_revinclude`, `_has`, `Patient/$everything`, and `$export`.
2. **Tenant Boundary Enforcement**: Rejects cross-tenant token access with HTTP 403.
3. **Patient Compartment Isolation**: When a token carries `patient/*` scopes or a `patient_id` launch claim:
   * Missing `patient_id` claims on `patient/*` tokens fail closed with `403 Forbidden`.
   * Reading, searching, or mutating records of another patient returns `403 Forbidden`.
   * Patient-scoped tokens are blocked from mutating shared non-compartment resources such as `Practitioner`.
4. **HIPAA / ONC Security Audit Logging (`AuditEvent`)**: Every clinical REST interaction (`read`, `vread`, `update`, `delete`, `history-instance`, `create`, `search-type`, `batch`, `everything`, `validate`, `member-match`) and security rejection (`401 Unauthorized` / `403 Forbidden`, including CDS Hooks 2.0 JWS caller verification failures) is recorded in `fhir_audit_event` with actor identity, patient compartment attribution, client IP, and target entity reference, and is queryable via `GET /fhir/r4/{tenant}/AuditEvent`.
5. **HL7 CDS Hooks 2.0 Cryptographic JWS Caller Verification**: Enforces RFC 7515 asymmetric `ES256`, `ES384`, `RS256`, and `RS384` signature verification, `iss`/`aud`/`exp`/`iat` claims checks, atomic `jti` replay protection, static JWKS registration (`FLINT_CDS_HOOKS_JWKS_JSON`), and SSRF-hardened `jku` allowlists (`FLINT_CDS_HOOKS_JKU_ALLOWLIST`) across `/cds-services`, service invocation, `$dsi-attributes`, and `/feedback`.

### Environment Configuration
```bash
# Option A: Enable SMART on FHIR with Zitadel
FLINT_OIDC_ISSUER="https://auth.azra.dev"
FLINT_OIDC_AUDIENCE="flint-api"
FLINT_AUTH_PROVIDER="zitadel"
FLINT_ZITADEL_TENANT_FROM_DOMAIN="true"
FLINT_SMART_AUTH_URL="https://auth.azra.dev/oauth/v2/authorize"
FLINT_SMART_TOKEN_URL="https://auth.azra.dev/oauth/v2/token"

# Option B: Multi-issuer platform trust document + production fail-closed hardening
PLATFORM_IDENTITY_TRUST_FILE="/etc/flint/identity-trust.json"
FLINT_OIDC_ROLE_TO_SCOPES='clinician=user/Patient.rs user/Observation.rs;tenant-admin=system/*.*'
FLINT_REQUIRE_AUTH="true"
FLINT_REQUIRE_TENANT_CLAIM="true"
FLINT_DISABLE_UNAUTH_ENDPOINTS="true"
FLINT_ALLOWED_ORIGINS="https://app.azra.health"
FLINT_LOCK_REFERENTIAL_INTEGRITY="true"
FLINT_LOCAL_REFERENCES_ONLY="true"
FLINT_RATE_LIMIT_RPS="100"
FLINT_RATE_LIMIT_BURST="200"

# Optional: Enforce strict HL7 CDS Hooks 2.0 Client JWS verification
# Optional: OpenTelemetry OTLP/HTTP Distributed Tracing & Stateless Cluster Signing Keys
FLINT_OTLP_ENDPOINT="http://otel-collector:4318"
FLINT_OTLP_PROTOCOL="http/protobuf"
FLINT_OTLP_SAMPLE_RATIO="1.0"
# Replicas auto-converge signing keys via store.Store, or pin explicit PEMs:
# FLINT_SIGNING_KEY_PEM="-----BEGIN PRIVATE KEY-----..."
# FLINT_SHC_SIGNING_KEY_PEM="-----BEGIN PRIVATE KEY-----..."
```

### Kubernetes & Production OCI Helm Chart (`deploy/helm/flint`)
Deploy a stateless multi-replica Flint cluster with `PodDisruptionBudget`, `HorizontalPodAutoscaler`, non-root `readOnlyRootFilesystem` security contexts, `/healthz` + `/readyz` probes, and optional OpenTelemetry / Prometheus `ServiceMonitor`:
```bash
helm install flint ./deploy/helm/flint \
  --namespace clinical --create-namespace \
  --set replicaCount=3 \
  --set telemetry.enabled=true \
  --set telemetry.endpoint=http://otel-collector.observability:4318
```

---

## Property-Based Testing (via Hegel)

Flint leverages [Hegel](https://hegel.dev) (`hegel.dev/go/hegel`) for type-driven, generative and stateful property-based testing. Instead of checking only human-authored table cases, Hegel draws inputs across formal grammars and state machines, shrinking failures to minimal counterexamples:

* **Stateful Differential `store.Store` Machine (`hegel.RunStateful`)**: Executes randomized command sequences (`UpsertResource`, `SoftDeleteResource`, `ExecuteTransactionBundle` with injected rollback faults, `SearchResources`, `GetCompartmentResources`, `PurgePatientCompartment`, `ExpungeResources`, and `sqlite.LoadFromDB` crash recovery) simultaneously across embedded `sqlite`, `doris`, `HybridStore`, and live PostgreSQL, asserting identical active/history projections, ETag versions, and underlying SQL table consistency after every step.
* **4-Way Lossless Wire Isomorphism (`JSON <-> XML <-> Proto3`)**: Verifies byte-for-byte canonical equivalence across `FHIR JSON -> FHIR R4 XML -> FHIR JSON -> google/fhir Proto3 Binary -> FHIR JSON -> FHIR R4 XML` (including exact `Decimal` trailing-zero lexemes like `98.60`, `_field` primitive extensions, polymorphic `[x]` choice fields, XHTML `Narrative.div`, and `contained` resources) alongside strict DTD/ENTITY XXE rejection.
* **SQL-on-FHIR v2 Differential Execution Oracle**: Generates polymorphic `Patient`/`Observation` cohorts and nested `forEach`/`forEachOrNull`/`unionAll` `ViewDefinition` specs, asserting row-multiset equivalence between the in-memory `protoreflect` `ViewDefinition/$run` evaluator and the `ViewDefinition/$sql?dialect=sqlite` query executed directly against real `modernc.org/sqlite` tables.
* **FHIRPath Kleene 3-Valued Logic, UCUM & `_filter` Boolean Algebras**: Verifies HL7 FHIRPath R4 `{true, false, {}}` Kleene laws (commutativity, associativity, absorption, De Morgan's laws) and collection invariants, UCUM dimensional reflexivity/symmetry/transitivity, and RFC 7644 `_filter` `and`/`or`/`not` set-algebra identities.
* **RFC 6455 WebSocket, Patch/Transaction Atomicity & Terminology Cache Machines**: Exercises 7-bit/16-bit/64-bit WebSocket framing, 4-byte client masking, multi-frame continuation fragmentation with mid-stream `Ping`/`Pong` interleaving, RFC 6902/7396/FHIRPath Patch rollback atomicity, `Bundle` `urn:uuid:` DAG rewriting, and `hegel.RunStateful` LRU/TTL cache verification in `pkg/txclient`.
* **eCQM Stratifier Partition Conservation & `subject-list` Bijection**: Verifies across generative clinical cohorts that single- and multi-component `Measure.group.stratifier` strata form an exact disjoint partition of every group population (`initial-population`, `denominator`, `denominator-exclusion`, `denominator-exception`, `numerator`), `denominator-exception` never fires when `numerator` is satisfied, SDE `Observation` counts sum to `initial-population`, and every `subject-list` `List` resource is in exact 1-to-1 bijection with reported population counts.
* **SMART Scopes, Search Grammars & AuditEvent Invariance**: Validates SMART v1/v2 scope grammars, query filter permissions, `If-None-Exist` conditional create parsing, HTTP-to-`AuditEvent` outcome partitioning, and fuzz/no-panic parser safety.

### Official External HL7 Conformance Suites

Alongside generative Hegel tests and the built-in 144-check `$certify` suite, every commit is verified against upstream HL7 conformance vectors and official HL7 Inferno test kits:

* **Official `FHIR/fhir-test-cases` R4 Wire, Validation, Patch & `TestScript` Corpus (`pkg/fhirxml/testdata/hl7-r4`, `pkg/validation/testdata/hl7-r4`, `server/testdata/patch-r4`, `server/testdata/testscripts-r4`)**: Executes vendored upstream HL7 R4 canonical `XML <-> JSON <-> Proto3` specimen vectors (including extreme `Decimal` precision, primitive `_field` extensions, contained resources, and XML comments), positive & negative R4 structural/choice `[x]`/invariant validation vectors, official RFC 6902 (`json-patch-tests.json`) & HL7 FHIRPath Patch (`fhir-patch-tests.xml`) suites, and declarative HL7 R4 `TestScript` conformance suites via `TestScript/$evaluate` across SQLite and PostgreSQL.
* **Official `FHIR/sql-on-fhir-v2` Test Vectors (`server/testdata/sql-on-fhir-v2`)**: 100% pass across all **22 official suites (144/144 test cases)** on `ViewDefinition/$run` across both **PostgreSQL and live SQLite**, plus live SQL execution equivalence of `ViewDefinition/$sql` (including `forEach`, `forEachOrNull`, `getReferenceKey`, and `unionAll`) on embedded SQLite and PostgreSQL.
* **Official HL7 FHIRPath R4 `tests-fhir-r4.xml` Corpus (`server/testdata/fhirpath-r4`)**: Executes all **1,076 official HL7 FHIRPath R4 runtime & static semantic type-checking specification vectors (0 skips)** (navigation, polymorphic `.ofType()`/`.as()`/`.is()`, static `ElementDefinition` path & polymorphic choice validation, temporal arithmetic & boundaries, UCUM quantities, math, regex, aggregates, and three-valued logic) plus live HTTP `/$fhirpath` JSON, XML, and `?mode=inferno` checks.
* **Synthea R4 US Core Multi-Topology Parity**: Verifies identical `Bundle` transaction ingestion, chained/reverse-chained/compartment search, `Patient/$everything`, `Observation/$stats`, `ViewDefinition/$run`, and `$export` across all **5 runtime topologies** (`postgres`, file-backed `modernc.org/sqlite` WAL, `doris`, `hybrid-postgres+doris`, and `hybrid-postgres+sqlite`).
* **Headless HL7 Inferno CI — 39 Live Suites ([`.github/workflows/inferno.yml`](.github/workflows/inferno.yml), [`deploy/inferno/`](deploy/inferno/))**: Runs official **`us_core_test_kit` (`us_core_v501`, `us_core_v610`, `us_core_v700`, & `us_core_v800` / USCDI v5)**, **`au_core_test_kit` (`au_core_v100` & `au_core_v200` via isolated `deploy/inferno/au_core/`)**, **`service_base_url_test_kit` (`service_base_url` — ONC HTI-1 Service Base URLs)**, **`smart_app_launch_test_kit` (full `smart_stu2`, `smart_stu2_2` CORS, `smart_stu2_asymmetric` `ES384` `private_key_jwt`, & `smart_access_brands` SMART User-Access Brands)**, **`us_quality_core_test_kit` (`us_quality_core_v050` & `us_quality_core_v100_ballot` — USCDI+ Quality V1 & Draft V2 positive + negation profiles)**, **`onc_certification_g10_test_kit` (`g10_certification` — ONC § 170.315(g)(10) / HTI-1 Standardized API)**, **`udap_security_test_kit` (`udap_security`)**, **`smart_udap_harmonization_test_kit` (`smart_udap_harmonization` — SMART v2 Scopes, Launch Context, OIDC & Token Refresh over UDAP X.509 JWT Auth)**, **`smart_health_cards_test_kit` (`smart_health_cards`) & `shc_vaccination_test_kit` (`shc_vaccination` — `ES256` + `DEF` JWS, `.smart-health-card`, `$health-cards-issue` & `shc:/` QR)**, **`smart_scheduling_links_test_kit` (`smart_scheduling_links` — `$bulk-publish` NDJSON Slot/Schedule/Location Feeds)**, **`uds_plus_test_kit` (`uds_plus` — HRSA UDS+ v2.0.0 De-Identified Import Manifest & 16 NDJSON Streams)**, **`cancer_pathology_data_sharing_test_kit` (`cpds_data_access` & `cpds_report_generation` — US Core v5.0.1 & `$pathology-exchange-bundle`)**, **`cancer_registry_reporting_test_kit` (`ccrr_ehr` & `ccrr_v100_report_generation` — mCODE v3.0.0 EHR & `$cancer-registry-report` 15-Section Content Bundle)**, **`at_home_in_vitro_test_kit` (`at_home_test_kit` — `$home-lab-report` At-Home In-Vitro `R01` Message Bundle)**, **`davinci_crd_test_kit` (`crd_server` v2.0.1 & `crd_server_v221` v2.2.1)**, **`davinci_dtr_test_kit` (`dtr_payer_server` v2.0.1 & `dtr_payer_server_v220` v2.2.0)**, **`carin_for_blue_button_test_kit` (`c4bb_v110` & `c4bb_v200`)**, **`davinci_pdex_test_kit` (`pdex_payer_server`)**, **`davinci_pas_test_kit` (`davinci_pas_server_suite_v221`)**, **`davinci_plan_net_test_kit` (`davinci_plan_net_server_v110`)**, **`davinci_us_drug_formulary_test_kit` (`davinci_us_drug_formulary_v201`)**, **`ips_test_kit` (`ips_v110`)**, **`subscriptions_test_kit` (`subscriptions_r5_backport_r4_server`)**, **`ipa_test_kit` (`ipa_v100`)**, and **`bulk_data_test_kit` (`bulk_data_v200`)** against live `flintd` across both `--store=postgres` and `--store=sqlite` (`task certify-inferno-headless`).

---

## Optional Add-Ons (Streaming CDC, Temporal Workflows & Clinical Lakehouse)

By default, Flint builds, deploys, and runs **strictly as a self-contained FHIR R4 API server over your chosen `store.Store` backend (`sqlite`, `postgres`, `doris`, or `HybridStore`) with zero external streaming dependencies**. When needed, three opt-in lakehouse & workflow modules can be enabled via environment variables and `task` targets:

### 1. Streaming CDC Add-On (`pkg/cdc` + `automq/`)
The core FHIR server exposes a generic, zero-dependency [`cdc.Publisher`](pkg/cdc/cdc.go) interface (`srv.SetCDCPublisher(...)`). Setting `FLINT_AUTOMQ_BROKERS` on `flintd` activates the [`automq`](automq/) Kafka/AutoMQ producer adapter, streaming every FHIR resource upsert (`op=U`) and soft delete (`op=D`) to tenant-keyed Kafka/AutoMQ topics (`fhir.<ResourceType>`):

```bash
FLINT_POSTGRES_DSN="postgres://flint:flint@localhost:5432/flint?sslmode=disable" \
FLINT_AUTOMQ_BROKERS="localhost:9092" \
  bin/flintd
```

### 2. Temporal Ingestion Worker Add-On (`ingest/`, `cmd/worker/`)
For asynchronous, retryable batch bundle ingestion (`IngestFHIRBundle`), build and run the optional Temporal worker:

```bash
# Deploy optional backing services (Temporal, Garage S3, Iceberg REST, AutoMQ)
task addons-up

# Build and run the Temporal ingestion worker locally (or deploy via `task deploy-worker`)
task run-worker
```

### 3. Clinical Dimensional Lakehouse Add-On (`analytics/` — SQLMesh on DuckDB / Iceberg)
The optional [`analytics/`](analytics/) module provides an out-of-the-box **SQLMesh** analytical pipeline that transforms raw AutoMQ Table Topic Iceberg CDC streams (`fhir_raw.*`) into a Kimball healthcare dimensional model (`flint_stg.stg_*`, `flint_marts.dim_*`, `flint_marts.fct_*`, `mart_patient_360`, `mart_ecqm_cms165_bp_control`, `mart_ecqm_cms122_diabetes_a1c`, and `mart_claims_utilization`):

```bash
# Run the hermetic SQLMesh unit test suite (22/22 DuckDB tests)
task test-analytics

# Verify AutoMQ Table Topic restart recovery
task test-recovery
```

---

## Project Structure

```
flint/
├── bin/                  # Compiled binaries (flintd, flint-mcp, seed, certify, loadtest; optional: worker)
├── cmd/
│   ├── flintd/           # Core FHIR R4 API HTTP server (--store=postgres|sqlite|doris, --analytics-store=doris|sqlite|none)
│   ├── flint-mcp/        # SMART-authorized FHIR Model Context Protocol (MCP) stdio server CLI
│   ├── seed/             # Deterministic US Core v6.1.0/v7.0.0/v8.0.0 & HL7 IPA cohort seeder (task seed)
│   ├── certify/          # Automated 144-check conformance & certification CLI across 10 suites (task certify)
│   ├── loadtest/         # High-throughput JSON & Binary Proto3 (-wire=proto) HTTP & Store load testing harness
│   ├── worker/           # [Add-On] Temporal ingestion worker entrypoint (task build-worker)
│   └── e2e/              # [Add-On] Lakehouse E2E & restart recovery verification
├── docs/
│   └── architecture.md   # Deep-dive on Decoupled FHIR R4 API Layer vs. Pluggable Storage Plane
├── deploy/
│   ├── helm/flint/       # Production OCI Helm chart (HPA, PDB, OTel, ServiceMonitor, existingSecret, kubeconform-verified)
│   ├── inferno/          # Official HL7 Inferno (39 live suites across PostgreSQL & SQLite) runner
│   ├── k3d/              # Local k3d cluster configuration
│   └── k8s/              # Kubernetes manifests (Core: postgres.yaml, flintd.yaml; Add-Ons: worker, temporal, automq, garage, iceberg-rest)
├── examples/
│   └── embedded-sqlite/  # Pure-Go CGO_ENABLED=0 embedded SQLite library SDK example
├── fhir/r4/              # Machine-readable HL7 FHIR R4 SearchParameter definitions
├── gen/go/
│   ├── flint/auth/v1/    # Protobuf-generated security context and discovery types
│   └── searchidx/        # proto2type generated backend-neutral search index extractors
├── pkg/
│   ├── audit/            # HIPAA/ONC FHIR R4 AuditEvent classification, serialization & recorders
│   ├── auth/             # TokenValidator, SMART v2, OIDC/Zitadel, and Hegel property tests
│   ├── ccda/             # Pure-Go XXE-hardened HL7 C-CDA R2.1 CCD <-> FHIR R4 bidirectional converter & fuzzers
│   ├── cdc/              # Generic, zero-dependency CDC Publisher interface & in-memory sink
│   ├── certify/          # 144-check FHIR R4 / US Core / ONC (g)(10) / National IG / TestScript / HL7v2 / C-CDA / SQL-on-FHIR v2 conformance engine
│   ├── fhirutil/         # Bidirectional flat FHIR R4 JSON <-> google/fhir protojson codec & OpenAPI schema compiler
│   ├── fhirxml/          # Pure-Go bidirectional HL7 FHIR R4 XML <-> FHIR JSON / Proto3 wire transcoder
│   ├── hl7v2/            # Pure-Go HL7 v2.3-v2.8 ER7 parser/mapper, AA/AE/AR ACK builder & MLLP v1 TCP server
│   ├── igloader/         # Pure-Go HL7 FHIR R4 NPM (.tgz) Implementation Guide package loader
│   ├── mcp/              # Transport-agnostic JSON-RPC 2.0 Model Context Protocol (Streamable HTTP + stdio) server
│   ├── shlink/           # HL7 SMART Health Links (RFC 7516 dir+A256GCM JWE, passcode/lockout, ISO/IEC 18004 SVG QR)
│   ├── telemetry/        # Pure-Go W3C Trace Context, OTLP/HTTP v1 Protobuf/JSON batch exporter & slog trace correlation
│   ├── txclient/         # Thread-safe LRU/TTL cached external FHIR R4 terminology federation client
│   └── validation/       # FHIR StructureDefinition, slicing, ValueSet, cardinality & FHIRPath R4 validator
├── proto/
│   ├── flint/auth/v1/    # Canonical Protobuf schemas for auth & security context
│   └── google/fhir/      # Vendored google/fhir R4 protocol buffers
├── server/               # Storage-agnostic FHIR R4 API layer: wire router, Bundles, Search, 35+ HL7 IGs, SQL-on-FHIR v2, SMART v2 OAuth2
├── site/                 # GitHub Pages interactive documentation & HL7 IG explorer
├── store/
│   ├── store.go          # Narrow Store & AnalyticalStore Go interface boundary & UCUM canonicalizer
│   ├── hybrid.go         # Real-time operational primary -> AnalyticalStore replication coordinator ($sync-analytics)
│   ├── postgres/         # PostgreSQL ACID OLTP backend (schema-per-tenant isolation, Proto3 BYTEA, 6 spidx_* tables)
│   ├── sqlite/           # Pure-Go embedded SQLite WAL operational & analytical backend (:memory: or file)
│   └── doris/            # Apache Doris MPP Unique Key Merge-on-Write columnar + inverted-index backend
├── automq/               # [Add-On] Franz-go Kafka/AutoMQ CDC adapter implementing pkg/cdc.Publisher
├── ingest/               # [Add-On] Temporal IngestFHIRBundle workflow & activities
├── analytics/            # [Add-On] SQLMesh clinical dimensional lakehouse models & DuckDB unit tests
├── install.sh            # Zero-dependency SHA-256 verified POSIX binary installer
├── CHANGELOG.md          # Release history (v0.1.0 -> v0.7.3)
├── flake.nix             # Hermetic Nix development environment (Go 1.26, Buf, Atlas, golangci-lint)
├── lefthook.yml          # Git pre-commit & pre-push hooks
└── Taskfile.yaml         # Project workflow automation tasks
```

---

## Community & Contributing

We welcome contributions! Please see our:
* [Code of Conduct](CODE_OF_CONDUCT.md)
* [Contributing Guide](CONTRIBUTING.md)
* [Security Policy](SECURITY.md)

---

## License

Flint is licensed under the [Apache License 2.0](LICENSE).
