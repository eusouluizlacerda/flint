#!/usr/bin/env python3
"""AEGIS Touchstone RESTful API Client & Local HL7 R4 TestScript Runner.

Supports two execution modes:
  1. --mode local: Executes HL7 FHIR R4 TestScript suites (server/testdata/testscripts-r4/*.json)
     against a running Flint server's /TestScript/$evaluate and /TestScript/{id}/$evaluate endpoints,
     writing TestReport JSON artifacts for external HL7 validator_cli.jar verification.
  2. --mode cloud: Authenticates to the AEGIS Touchstone REST API (POST /authenticate), triggers a
     configured Test Setup (POST /testExecution), polls GET /testExecution/{id}, and captures
     the execution report artifact.
"""

from __future__ import annotations

import argparse
import base64
import glob
import json
import os
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from typing import Any, Dict, List, Optional, Tuple


DEFAULT_TOUCHSTONE_API_URL = "https://touchstone.aegis.net/touchstone/api"
TERMINAL_STATUSES = {
    "passed": True,
    "pass": True,
    "completed": True,
    "passed with warnings": "warning",
    "failed": False,
    "fail": False,
    "error": False,
    "stopped": False,
    "cancelled": False,
    "canceled": False,
}


class TouchstoneClientError(RuntimeError):
    """Raised when Touchstone or Flint conformance execution fails."""


def _http_request(
    url: str,
    method: str = "GET",
    headers: Optional[Dict[str, str]] = None,
    body: Optional[bytes] = None,
    timeout: float = 30.0,
) -> Tuple[int, Dict[str, str], bytes]:
    req = urllib.request.Request(url, data=body, method=method.upper())
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            resp_headers = {k.lower(): v for k, v in resp.headers.items()}
            return resp.status, resp_headers, resp.read()
    except urllib.error.HTTPError as exc:
        err_body = exc.read()
        msg = err_body.decode("utf-8", errors="replace")[:500]
        raise TouchstoneClientError(f"HTTP {exc.code} from {method} {url}: {msg}") from exc
    except urllib.error.URLError as exc:
        raise TouchstoneClientError(f"Connection error for {method} {url}: {exc.reason}") from exc


def maybe_fetch_smart_token(base_url: str, tenant: str) -> Optional[str]:
    """Acquires a SMART v2 system/*.cruds token if the Flint tenant exposes SMART config."""
    well_known = f"{base_url.rstrip('/')}/fhir/r4/{tenant}/.well-known/smart-configuration"
    try:
        status, _, raw = _http_request(well_known, method="GET", headers={"Accept": "application/json"}, timeout=5.0)
        if status != 200:
            return None
        cfg = json.loads(raw.decode("utf-8"))
        token_ep = cfg.get("token_endpoint", "")
        if not token_ep:
            return None
        form = urllib.parse.urlencode(
            {
                "grant_type": "client_credentials",
                "client_id": "flint-touchstone-conformance",
                "scope": "system/*.cruds",
            }
        ).encode("utf-8")
        t_status, _, t_raw = _http_request(
            token_ep,
            method="POST",
            headers={"Content-Type": "application/x-www-form-urlencoded", "Accept": "application/json"},
            body=form,
            timeout=5.0,
        )
        if t_status == 200:
            return json.loads(t_raw.decode("utf-8")).get("access_token") or None
    except Exception:
        return None
    return None


def authenticate_touchstone(api_url: str, username: str, password: str, timeout: float = 30.0) -> str:
    """Authenticates against POST /authenticate and returns the session API-Key."""
    if not username or not password:
        raise TouchstoneClientError("Touchstone username and password are required")
    creds = base64.b64encode(f"{username}:{password}".encode("utf-8")).decode("ascii")
    url = f"{api_url.rstrip('/')}/authenticate"
    status, headers, raw = _http_request(
        url,
        method="POST",
        headers={
            "Authorization": f"Basic {creds}",
            "Accept": "application/json",
            "Content-Type": "application/json",
        },
        body=json.dumps({"username": username, "password": password}).encode("utf-8"),
        timeout=timeout,
    )
    if status not in (200, 201):
        raise TouchstoneClientError(f"Touchstone /authenticate returned HTTP {status}")
    api_key = headers.get("api-key") or ""
    if not api_key and raw:
        try:
            payload = json.loads(raw.decode("utf-8"))
            api_key = payload.get("apiKey") or payload.get("API-Key") or payload.get("key") or ""
        except json.JSONDecodeError:
            api_key = raw.decode("utf-8", errors="replace").strip()
    if not api_key:
        raise TouchstoneClientError("Touchstone /authenticate response did not include an API-Key")
    return api_key


def launch_touchstone_execution(api_url: str, api_key: str, test_setup: str, timeout: float = 30.0) -> str:
    """Launches POST /testExecution for a pre-configured Touchstone Test Setup."""
    if not test_setup:
        raise TouchstoneClientError("Touchstone testSetup name is required")
    url = f"{api_url.rstrip('/')}/testExecution"
    status, _, raw = _http_request(
        url,
        method="POST",
        headers={
            "API-Key": api_key,
            "Accept": "application/json",
            "Content-Type": "application/json",
        },
        body=json.dumps({"testSetup": test_setup}).encode("utf-8"),
        timeout=timeout,
    )
    if status not in (200, 201, 202):
        raise TouchstoneClientError(f"Touchstone /testExecution returned HTTP {status}")
    payload = json.loads(raw.decode("utf-8"))
    exec_id = str(
        payload.get("testExecutionId")
        or payload.get("executionId")
        or payload.get("id")
        or ""
    ).strip()
    if not exec_id:
        raise TouchstoneClientError(f"Touchstone /testExecution response missing execution ID: {payload}")
    return exec_id


def monitor_touchstone_execution(
    api_url: str,
    api_key: str,
    exec_id: str,
    poll_interval: float = 10.0,
    max_wait: float = 900.0,
    allow_warnings: bool = False,
) -> Dict[str, Any]:
    """Polls GET /testExecution/{id} until a terminal status is reached and returns execution details."""
    base = api_url.rstrip("/")
    status_url = f"{base}/testExecution/{urllib.parse.quote(exec_id, safe='')}"
    headers = {"API-Key": api_key, "Accept": "application/json"}
    deadline = time.monotonic() + max_wait

    last_payload: Dict[str, Any] = {}
    while True:
        code, _, raw = _http_request(status_url, method="GET", headers=headers, timeout=30.0)
        if code != 200:
            raise TouchstoneClientError(f"GET {status_url} returned HTTP {code}")
        last_payload = json.loads(raw.decode("utf-8"))
        status_str = str(last_payload.get("status") or "").strip()
        norm = status_str.lower()
        if norm in TERMINAL_STATUSES:
            outcome = TERMINAL_STATUSES[norm]
            # Attempt to retrieve detailed execution report if exposed by Touchstone API
            detail_url = f"{status_url}/detail"
            try:
                d_code, _, d_raw = _http_request(detail_url, method="GET", headers=headers, timeout=30.0)
                if d_code == 200 and d_raw:
                    last_payload["detail"] = json.loads(d_raw.decode("utf-8"))
            except Exception:
                pass

            if outcome is True or (outcome == "warning" and allow_warnings):
                return last_payload
            raise TouchstoneClientError(
                f"Touchstone execution {exec_id} finished with non-passing status={status_str!r}"
            )

        if time.monotonic() >= deadline:
            raise TouchstoneClientError(
                f"Timed out after {max_wait}s waiting for Touchstone execution {exec_id} (last status={status_str!r})"
            )
        time.sleep(poll_interval)


def run_local_testscripts(
    base_url: str,
    scripts_dir: str,
    out_dir: str,
    tenant_prefix: str = "touchstone-local",
    token: Optional[str] = None,
) -> List[Dict[str, Any]]:
    """Executes all ts-*.json TestScripts against a live Flint server and saves TestReports."""
    os.makedirs(out_dir, exist_ok=True)
    script_paths = sorted(glob.glob(os.path.join(scripts_dir, "ts-*.json")))
    if not script_paths:
        raise TouchstoneClientError(f"No ts-*.json TestScript files found in {scripts_dir}")

    results: List[Dict[str, Any]] = []
    for idx, path in enumerate(script_paths, start=1):
        with open(path, "rb") as f:
            raw_script = f.read()
        script = json.loads(raw_script.decode("utf-8"))
        script_id = script.get("id") or os.path.splitext(os.path.basename(path))[0]
        tenant = f"{tenant_prefix}-{idx}"
        fhir_base = f"{base_url.rstrip('/')}/fhir/r4/{tenant}"

        auth_token = token or maybe_fetch_smart_token(base_url, tenant)
        common_headers = {}
        if auth_token:
            common_headers["Authorization"] = f"Bearer {auth_token}"

        # 1. Inline POST /TestScript/$evaluate -> JSON TestReport
        eval_url = f"{fhir_base}/TestScript/$evaluate"
        eval_headers = {
            **common_headers,
            "Content-Type": "application/fhir+json",
            "Accept": "application/fhir+json",
        }
        status, _, raw_report = _http_request(eval_url, method="POST", headers=eval_headers, body=raw_script, timeout=60.0)
        if status != 200:
            raise TouchstoneClientError(f"{script_id}: $evaluate returned HTTP {status}")
        report = json.loads(raw_report.decode("utf-8"))
        report_path = os.path.join(out_dir, f"report-{script_id}.json")
        with open(report_path, "w", encoding="utf-8") as rf:
            json.dump(report, rf, indent=2)

        res_val = report.get("result")
        score_val = float(report.get("score", 0.0))
        if report.get("resourceType") != "TestReport" or res_val != "pass" or score_val < 100.0:
            raise TouchstoneClientError(
                f"{script_id}: TestReport failed (result={res_val!r}, score={score_val}): see {report_path}"
            )

        # 2. Stored PUT /TestScript/{id} + GET /TestScript/{id}/$evaluate (Accept: application/fhir+xml)
        put_url = f"{fhir_base}/TestScript/{urllib.parse.quote(script_id, safe='')}"
        put_status, _, _ = _http_request(
            put_url,
            method="PUT",
            headers={**common_headers, "Content-Type": "application/fhir+json", "Accept": "application/fhir+json"},
            body=raw_script,
            timeout=60.0,
        )
        if put_status not in (200, 201):
            raise TouchstoneClientError(f"{script_id}: PUT /TestScript/{script_id} returned HTTP {put_status}")

        xml_url = f"{fhir_base}/TestScript/{urllib.parse.quote(script_id, safe='')}/$evaluate"
        xml_status, xml_hdrs, xml_raw = _http_request(
            xml_url,
            method="GET",
            headers={**common_headers, "Accept": "application/fhir+xml"},
            timeout=60.0,
        )
        if xml_status != 200 or b"<TestReport" not in xml_raw:
            raise TouchstoneClientError(
                f"{script_id}: stored XML $evaluate invalid (status={xml_status}, ct={xml_hdrs.get('content-type')})"
            )

        results.append(
            {
                "id": script_id,
                "file": os.path.basename(path),
                "result": res_val,
                "score": score_val,
                "report": report_path,
            }
        )
        print(f"[PASS] {script_id}: result={res_val} score={score_val:.1f}% (JSON + stored XML)")

    return results


def main(argv: Optional[List[str]] = None) -> int:
    parser = argparse.ArgumentParser(description="AEGIS Touchstone API & Local TestScript Runner")
    parser.add_argument("--mode", choices=("local", "cloud"), required=True)
    parser.add_argument("--flint-base-url", default=os.environ.get("FLINT_BASE_URL", "http://127.0.0.1:18080"))
    parser.add_argument("--scripts-dir", default="server/testdata/testscripts-r4")
    parser.add_argument("--out-dir", default="/tmp/flint-touchstone/out")
    parser.add_argument("--tenant-prefix", default="touchstone-local")
    parser.add_argument("--token", default=os.environ.get("FLINT_ACCESS_TOKEN"))
    parser.add_argument("--touchstone-api-url", default=os.environ.get("TOUCHSTONE_API_URL", DEFAULT_TOUCHSTONE_API_URL))
    parser.add_argument("--touchstone-username", default=os.environ.get("TOUCHSTONE_USERNAME", ""))
    parser.add_argument("--touchstone-password", default=os.environ.get("TOUCHSTONE_PASSWORD", ""))
    parser.add_argument("--touchstone-api-key", default=os.environ.get("TOUCHSTONE_API_KEY", ""))
    parser.add_argument("--test-setup", default=os.environ.get("TOUCHSTONE_TEST_SETUP", ""))
    parser.add_argument("--poll-interval", type=float, default=10.0)
    parser.add_argument("--timeout", type=float, default=900.0)
    parser.add_argument("--allow-warnings", action="store_true")
    args = parser.parse_args(argv)

    os.makedirs(args.out_dir, exist_ok=True)
    try:
        if args.mode == "local":
            summary = run_local_testscripts(
                base_url=args.flint_base_url,
                scripts_dir=args.scripts_dir,
                out_dir=args.out_dir,
                tenant_prefix=args.tenant_prefix,
                token=args.token,
            )
            print(f"\nLocal Touchstone TestScript run passed ({len(summary)} suites, 100% score).")
            return 0

        api_key = args.touchstone_api_key.strip()
        if not api_key:
            api_key = authenticate_touchstone(
                api_url=args.touchstone_api_url,
                username=args.touchstone_username,
                password=args.touchstone_password,
            )
        exec_id = launch_touchstone_execution(
            api_url=args.touchstone_api_url,
            api_key=api_key,
            test_setup=args.test_setup,
        )
        print(f"Launched Touchstone execution id={exec_id} for testSetup={args.test_setup}")
        result = monitor_touchstone_execution(
            api_url=args.touchstone_api_url,
            api_key=api_key,
            exec_id=exec_id,
            poll_interval=args.poll_interval,
            max_wait=args.timeout,
            allow_warnings=args.allow_warnings,
        )
        out_path = os.path.join(args.out_dir, "touchstone-cloud-execution.json")
        with open(out_path, "w", encoding="utf-8") as f:
            json.dump(result, f, indent=2)
        print(f"[PASS] Touchstone cloud execution {exec_id}: status={result.get('status')} (saved to {out_path})")
        return 0
    except TouchstoneClientError as exc:
        print(f"[FAIL] {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
