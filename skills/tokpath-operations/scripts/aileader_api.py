"""Read-only Aileader discovery and a replay-safe, scoped TokPath writer."""

import datetime as dt
import hashlib
import http.client
import json
import os
import ssl
import time
import uuid
from pathlib import Path
from urllib.parse import urlsplit

from aileader_catalog import load, require
from ops import ENDPOINTS, canonical, redact, unique_object

ORIGIN = "https://aileader.work"
GUARDED = {
    "group.updateNames",
    "pool.update",
    "pool.updateContent",
    "price.setPoolMultiplier",
    "model.update",
    "model.setEnabled",
    "price.setModel",
    "route.save",
    "supplierModel.save",
}
WRITES = GUARDED | {
    "pool.create",
    "group.create",
    "supplier.create",
    "supplierModel.batchSave",
    "pool.setAuthorization",
    "pool.setListing",
    "model.batchCreate",
}


def digest(value):
    return hashlib.sha256(canonical(value)).hexdigest()


def local_file(path):
    path = Path(path)
    require(
        not path.is_symlink() and path.is_file() and path.stat().st_mode & 0o077 == 0,
        "credential file must be private (chmod 600)",
    )
    return path


def private_json(path, data):
    path = Path(path)
    tmp = path.with_name(path.name + "." + uuid.uuid4().hex)
    with os.fdopen(os.open(tmp, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600), "wb") as dest:
        dest.write(canonical(data))
        dest.flush()
        os.fsync(dest.fileno())
    os.replace(tmp, path)


def directory(key):
    """No requests to model generation endpoints or to a URL from a snapshot."""
    require(
        isinstance(key, str) and len(key) >= 16 and not any(c.isspace() for c in key),
        "invalid connection key",
    )
    conn = http.client.HTTPSConnection(urlsplit(ORIGIN).hostname, timeout=35)
    try:
        conn.request(
            "GET", "/v1/models", headers={"Authorization": "Bearer " + key, "Accept": "application/json"}
        )
        response = conn.getresponse()
        require(response.status == 200, "model discovery failed: HTTP " + str(response.status))
        data = json.loads(response.read(4_000_000), object_pairs_hook=unique_object)
    finally:
        conn.close()
    require(
        data.get("data")
        and not any(data.get(k) for k in ("has_more", "next", "next_cursor", "next_page")),
        "missing or truncated model discovery",
    )
    ids = [row["id"] for row in data["data"]]
    require(
        all(isinstance(v, str) and v.strip() == v for v in ids)
        and len(set(ids)) == len(ids)
        and data.get("total", len(ids)) == len(ids),
        "ambiguous model discovery",
    )
    return sorted(ids)


class Endpoint:
    """Pinned endpoints, no redirects and no raw error bodies or credential logging."""

    def __init__(self, environment, token):
        require(
            token.startswith("tho_") and not any(c.isspace() for c in token), "expected an operations key"
        )
        url = urlsplit(ENDPOINTS[environment])
        self.path = url.path
        self.connection = http.client.HTTPSConnection(
            url.hostname, timeout=60, context=ssl.create_default_context()
        )
        self.auth = "Bearer " + token

    def __call__(self, method, params, command=None):
        headers = {"Authorization": self.auth, "Content-Type": "application/json"}
        if command:
            headers["Idempotency-Key"] = command
        data = canonical({"method": method, "params": params})
        for n in range(4):
            try:
                self.connection.request("POST", self.path, body=data, headers=headers)
                res = self.connection.getresponse()
                raw = res.read()
            except (OSError, http.client.HTTPException):
                self.connection.close()
                if n == 3:
                    raise
                # A transport failure can hide a commit. Reuse the same command.
                time.sleep(2**n)
                continue
            if res.status == 429 and n < 3:
                time.sleep(min(62, max(2, int(res.getheader("Retry-After") or 60))))
                continue
            require(
                res.getheader("Content-Type", "").startswith("application/json"),
                f"{method} HTTP {res.status}",
            )
            body = json.loads(raw, object_pairs_hook=unique_object)
            if res.status != 200 or "result" not in body:
                error = body.get("error", {})
                details = error.get("details") or {}
                safe = {
                    k: details[k]
                    for k in ("index", "field", "expected_version", "current_version")
                    if k in details
                }
                raise ValueError(
                    f"{method} HTTP {res.status} {error.get('code')} {body.get('request_id')} {safe}"
                )
            return body["result"]


class Operator:
    def __init__(self, post, env, operator, kind, journal):
        identity = post("system.info", {})
        who = identity["operator"]
        require(
            (identity["environment"], who["id"], who["kind"]) == (env, operator, kind),
            "operations key has the wrong environment, operator or role",
        )
        self.identity = [env, operator, identity["key_name"]]
        self.post, self.id, self.kind, self.journal = post, operator, kind, Path(journal)
        self.specs = set()
        self.scheduled = []
        self.lead_seconds = 300

    def pages(self, method, **params):
        rows, seen = [], set()
        as_of = None
        while True:
            page = self.post(method, dict(params, limit=100))
            require(
                "next_cursor" in page
                and isinstance(page.get("items"), list)
                and len(page["items"]) <= 100
                and page.get("as_of"),
                "incomplete page: " + method,
            )
            if as_of is None:
                as_of = page["as_of"]
            require(as_of == page["as_of"], "pagination boundary changed: " + method)
            rows.extend(page["items"])
            cursor = page["next_cursor"]
            if not cursor:
                return rows
            require(
                cursor not in seen and len(page["items"]) == 100 and len(seen) < 1000,
                "broken pagination: " + method,
            )
            seen.add(cursor)
            params["cursor"] = cursor

    def write(self, method, params, allowed):
        require(
            method in WRITES and (method == "pool.setListing") == (self.kind == "oem"),
            "method not allowed for this key",
        )
        require("dry_run" not in params and "operator_id" not in params, "invalid write scope")
        if method not in self.specs:
            spec = self.post("system.describe", {"method": method})
            require(
                spec["method"] == method
                and spec["mode"] == "preview"
                and not spec.get("paid")
                and not spec.get("external"),
                "not a previewable method: " + method,
            )
            self.specs.add(method)
        if method in GUARDED:
            require(allowed, "empty impact boundary")
            params = dict(params, allowed_affected_operator_ids=sorted(allowed))
        require(method == "supplier.create" or redact(params) == params, "unexpected credential")
        signature = digest([self.identity, method, params])
        self.journal.mkdir(mode=0o700, exist_ok=True, parents=True)
        path = self.journal / (signature + ".json")
        if path.exists():
            record = load(path)
            require(record.get("digest") == signature, "mismatched journal entry")
        else:
            try:
                preview = self.post(method, dict(params, dry_run=True))
            except ValueError as exc:
                if (
                    method
                    not in {
                        "price.setModel",
                        "price.setPoolMultiplier",
                        "pool.setAuthorization",
                        "pool.setListing",
                        "model.update",
                    }
                    or "effective_time_required" not in str(exc)
                    or "effective_at" in params
                ):
                    raise
                params["effective_at"] = (
                    dt.datetime.now(dt.timezone.utc) + dt.timedelta(seconds=self.lead_seconds)
                ).strftime("%Y-%m-%dT%H:%M:%SZ")
                preview = self.post(method, dict(params, dry_run=True))
            require(preview.get("dry_run") is True, "server did not acknowledge preview")
            record = dict(
                method=method,
                digest=signature,
                command=str(uuid.uuid4()),
                effective_at=params.get("effective_at"),
                impact=redact(preview.get("impact") or {}),
            )
            private_json(path, record)
        if record.get("effective_at"):
            params["effective_at"] = record["effective_at"]
        result = self.post(method, params, record["command"])
        require(
            result.get("operation_id")
            and not result.get("dry_run")
            and result.get("status") not in ("pending", "unconfirmed", "failed"),
            "unexpected receipt: " + method,
        )
        private_json(path, dict(record, operation_id=result["operation_id"], status=result["status"]))
        if record.get("effective_at") or result.get("status") == "scheduled":
            self.scheduled.append(
                dict(
                    method=method,
                    operation_id=result["operation_id"],
                    effective_at=record.get("effective_at"),
                    plan_id=result.get("plan_id"),
                )
            )
        return result
