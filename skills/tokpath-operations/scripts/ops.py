#!/usr/bin/env python3
"""Read or preview a TokPath operations request. Writes require the exact preview digest and a stable UUID."""
import argparse
import hashlib
import json
import os
import sys
import uuid
from urllib.error import HTTPError, URLError
from urllib.request import HTTPRedirectHandler, Request, build_opener

ENDPOINTS = {
    "test": "https://test.tokpath.com/api/admin/v1",
    "production": "https://inner.tokpath.com/api/admin/v1",
}
# The helper handles ordinary JSON responses. Files, one-time deliveries,
# credentials and chargeable/external actions use the dedicated workflows.
PRIVATE = {"secret", "password", "api_key", "api_secret", "access_token", "new_secret",
           "credential_secret", "confirmation_token", "token", "hook_secret"}


def canonical(value):
    return json.dumps(value, ensure_ascii=False, sort_keys=True, allow_nan=False, separators=(",", ":")).encode()


def unique_object(pairs):
    result = {}
    for k, v in pairs:
        if k in result:
            raise ValueError("duplicate field")
        result[k] = v
    return result


def redact(value):
    if isinstance(value, dict):
        return {k: "[redacted]" if k.lower() in PRIVATE and isinstance(v, str) else redact(v)
                for k, v in value.items()}
    if isinstance(value, list):
        return [redact(v) for v in value]
    return value


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def client(env, token):
    opener = build_opener(NoRedirect())

    def post(method, params, command=None):
        headers = {"Authorization": "Bearer " + token, "Content-Type": "application/json"}
        if command:
            headers["Idempotency-Key"] = command
        req = Request(ENDPOINTS[env], canonical({"method": method, "params": params}), headers)
        try:
            with opener.open(req, timeout=45) as response:
                data = json.load(response)
        except HTTPError as error:
            try:
                body = json.load(error)
                reason = body.get("error", {})
                fields = {"code": reason.get("code"), "request_id": body.get("request_id"),
                          "retryable": reason.get("retryable")}
                details = reason.get("details") or {}
                for name in ("operation_id", "index", "current_version", "expected_version"):
                    if name in details:
                        fields[name] = details[name]
            except (ValueError, TypeError, AttributeError):
                fields = {}
            raise SystemExit(json.dumps({"http": error.code, **fields}))
        if "result" not in data:
            raise SystemExit("No receipt. Check the original operation before retrying.")
        return data
    return post


def execute(post, env, expected, payload, apply=None, command=None):
    if not isinstance(payload, dict) or set(payload) - {"method", "params"}:
        raise SystemExit("Provide one {method, params} JSON object.")
    method, params = payload.get("method"), payload.get("params", {})
    if not isinstance(method, str) or not method or not isinstance(params, dict) or "operator_id" in params:
        raise SystemExit("Invalid method, params or operator override.")
    if bool(apply) != bool(command):
        raise SystemExit("Use --apply and --id together.")
    info = post("system.info", {})
    who = info["result"]
    operator = who["operator"]["id"]
    if who.get("environment") != env or (expected and operator != expected):
        raise SystemExit("Unexpected environment or operator. Check the selected Key.")
    if method == "system.info" and not apply and not params:
        return info
    if not expected:
        raise SystemExit("Check system.info first, then set TOKPATH_OPERATOR_ID.")
    spec = post("system.describe", {"method": method})["result"]
    if spec.get("method") != method:
        raise SystemExit("Method mismatch.")
    if spec.get("external") or spec.get("paid") or spec["mode"] not in {"read", "preview"}:
        raise SystemExit("Use the dedicated workflow in the operations handbook for this method.")
    if redact(params) != params:
        raise SystemExit("Keep credentials in the dedicated setup workflow.")
    if spec["mode"] == "read":
        if apply:
            raise SystemExit("A read does not accept --apply.")
        return post(method, params)
    params = dict(params)
    if "dry_run" in params and (params["dry_run"] is not True or apply):
        raise SystemExit("Omit dry_run. Use a separate --apply and --id only after preview.")
    params.pop("dry_run", None)
    digest = hashlib.sha256(canonical([env, operator, who["key_name"], method, params])).hexdigest()
    if apply:
        identifier = uuid.UUID(command)
        if apply != digest or str(identifier) != command or not identifier.int:
            raise SystemExit("Wrong preview digest or idempotency UUID.")
        return post(method, params, command)
    preview = post(method, {**params, "dry_run": True})
    if preview["result"].get("dry_run") is not True:
        raise SystemExit("Preview not confirmed by the server.")
    preview["plan"] = {"digest": digest, "operator_id": operator, "environment": env, "method": method}
    return preview


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("request", nargs="?", help="JSON file, - for stdin, or omit for system.info")
    parser.add_argument("--apply", metavar="PREVIEW_DIGEST")
    parser.add_argument("--id", metavar="UUID")
    args = parser.parse_args()
    env = os.environ.get("TOKPATH_ENV")
    key = os.environ.get("TOKENHUB_ADMIN_KEY", "").strip()
    if env not in ENDPOINTS or not key.startswith("tho_") or any(c.isspace() for c in key):
        raise SystemExit("Set TOKPATH_ENV=test or production and supply TOKENHUB_ADMIN_KEY via secret storage.")
    try:
        payload = {"method": "system.info"}
        if args.request == "-":
            payload = json.load(sys.stdin, object_pairs_hook=unique_object)
        elif args.request:
            with open(args.request, encoding="utf-8") as stream:
                payload = json.load(stream, object_pairs_hook=unique_object)
        result = execute(client(env, key), env, os.getenv("TOKPATH_OPERATOR_ID"), payload, args.apply, args.id)
        print(json.dumps(redact(result), ensure_ascii=False, indent=2))
    except (OSError, URLError, ValueError, KeyError, TypeError, AttributeError) as failure:
        raise SystemExit(f"{type(failure).__name__}. Check the input or the original receipt before retrying.")


if __name__ == "__main__":
    main()
