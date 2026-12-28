"""Preview and reconcile reviewed Aileader pools with the TokPath operations API."""

import argparse
import collections
import http.client
import json
from decimal import Decimal
from pathlib import Path
from urllib.parse import urlsplit

from aileader_api import (
    ORIGIN,
    Endpoint,
    Operator,
    digest,
    directory,
    local_file,
    private_json,
)
from aileader_catalog import load, parse, require

LOCALES = {"zh", "en", "ja", "ru", "hi", "ms", "th"}


def unique(rows, key):
    out = {}
    for row in rows:
        value = row[key]
        require(value and value not in out, "ambiguous identity: " + key)
        out[value] = row
    return out


def resolve(rows, field, bound_id, name):
    matches = [item for item in rows if item["name"] == name]
    require(len(matches) <= 1, "ambiguous name " + name)
    if bound_id:
        item = unique(rows, field).get(bound_id)
        require(
            item and (not matches or matches[0][field] == bound_id),
            "missing or conflicting binding for " + name,
        )
        return item
    return matches[0] if matches else {}


def valid_text(values):
    return set(values) == LOCALES and all(
        v.strip() and not any(word in v.lower() for word in ("aileader", "http://", "https://"))
        for v in values.values()
    )


def connection_preview(key):
    return key[:4] + "••••" + key[-4:]


def binding_ids(route):
    return [(b["supplier_model_id"], b["enabled"]) for b in route.get("bindings") or []]


def same_price(live, target, operations):
    """Compare actual billed amounts, including every context and clock range."""
    if live.get("price_status") != "override":
        return False
    for op in operations:
        profile = live["billing"].get(op, {})
        for side in ("input", "output"):
            if (profile.get(side) or []) != (target["billing"].get(side) or []):
                return False
    rates = unique(live["components"], "component")
    price = target["price"]
    if len(rates) != len(price["components"]):
        return False
    for component in price["components"]:
        key = component["key"]
        c = rates.get(key)
        if not c or (c["unit"], Decimal(c["per"]), Decimal(c["amount_atg"])) != (
            component["unit"],
            Decimal(component["per"]),
            Decimal(component["rate"]),
        ):
            return False
        tiers = [(t["above_input_tokens"], Decimal(t["amount_atg"])) for t in c.get("context_tiers", [])]
        if tiers != [
            (t["above_input_tokens"], Decimal(t["rates"][key])) for t in price.get("context_tiers", [])
        ]:
            return False
        windows = [
            (w["start"], w["end"], w.get("multiplier"), Decimal(w["amount_atg"]))
            for w in c.get("workday_windows", [])
        ]
        if windows != [
            (w["start"], w["end"], w["multiplier"], Decimal(w["rates"][key]))
            for w in price.get("workday_windows", [])
        ]:
            return False
    return True


def endpoint(pool, name, model):
    media = model["kind"] == "image"
    operations = ["image_generation", "image_edit"] if media else ["chat", "responses"]
    overrides = pool.get("overrides", {}).get(name, {})
    operations = overrides.get("operations", operations)
    require(
        operations
        and set(operations) <= ({"image_generation", "image_edit"} if media else {"chat", "responses"}),
        "unexpected model operation: " + name,
    )
    return dict(
        model=name,
        adapter=overrides.get("adapter", pool["adapter"]),
        operations=operations,
        streaming_operations=overrides.get("streaming_operations", [] if media else operations),
        native_protocols=overrides.get(
            "native_protocols", [] if media else pool.get("native_protocols", [])
        ),
    )


def same_capabilities(supplier, requested):
    caps = supplier["capabilities"]
    return (
        supplier["enabled"]
        and {c["operation"] for c in caps if not c.get("streaming")} == set(requested["operations"])
        and sorted(c["operation"] for c in caps if c.get("streaming"))
        == sorted(requested["streaming_operations"])
        and sorted(supplier.get("native_protocols") or []) == sorted(requested["native_protocols"])
    )


def matches_public_capabilities(supplier, requested, current):
    # A deliberately restricted, manually configured public model may use
    # a superset (e.g. a shared Gemini model that also offers transcription).
    # Never change that shared supplier or lift the public restriction.
    if same_capabilities(supplier, requested):
        return True
    operations = set(requested["operations"])
    if current.get("capability_mode") != "manual" or set(current["operations"]) != operations:
        return False
    subset = [c for c in supplier["capabilities"] if c["operation"] in operations]
    return same_capabilities(dict(supplier, capabilities=subset), requested)


def checked_connection(conn, key, name):
    url = urlsplit(conn["base_url"])
    require(
        conn["enabled"]
        and not conn.get("credential_only")
        and conn.get("key_preview") == connection_preview(key)
        and url.scheme == "https"
        and url.netloc == urlsplit(ORIGIN).netloc
        and url.path.rstrip("/") in ("", "/v1", "/v1beta")
        and not url.query
        and not url.fragment,
        "unexpected host, disabled or mismatched key: " + name,
    )


def normalized_mask(connection):
    return {
        k: connection.get(k)
        for k in ("id", "version", "credential_version", "name", "adapter", "base_url")
    }


class Mirror:
    def __init__(self, env, manifest, prices, keys, directories, platform, oem, journal):
        self.env, self.cfg, self.prices = env, manifest, prices
        self.keys, self.directories = keys, directories
        self.p, self.o = platform, oem
        self.allowed = [oem.id]
        self.journal = Path(journal)
        self.protected = manifest["protected"]
        require(
            env == manifest["environment"]
            and platform.id == manifest["platform_id"]
            and oem.id == manifest["oem_id"]
            and len({platform.id, oem.id, self.protected["operator_id"]}) == 3,
            "invalid environment or operator mapping",
        )
        require(
            set(manifest["pools"]) == set(prices)
            and set(manifest["groups"]) == {x["family"] for x in prices.values()},
            "review pool and group additions or removals in the mapping before sync",
        )
        for what in ("pool_id", "connection_id", "connection_name"):
            ids = [row.get(what) for row in manifest["pools"].values() if row.get(what)]
            require(len(set(ids)) == len(ids), "duplicate mapping: " + what)
        require(
            len({v.get("group_id") for v in manifest["groups"].values() if v.get("group_id")})
            == sum(bool(v.get("group_id")) for v in manifest["groups"].values()),
            "duplicate group binding",
        )
        require(
            self.protected.get("pool_id") and self.protected.get("operator_id"), "missing protected scope"
        )
        self.groups = platform.pages("group.list")
        self.pools = platform.pages("pool.list", buyer_id=oem.id)
        self.connections = platform.pages("supplier.list")
        self.listed = unique(oem.pages("pool.list"), "pool_id")
        self.suppliers = platform.pages("supplierModel.list", view="configured")
        self.bindings = {}
        self.changes, self.held = [], {}
        self.prepared = {}

    def action(self, method, **values):
        self.changes.append(dict(method=method, **values))

    def prepare(self, name):
        pool, source = self.cfg["pools"][name], self.prices[name]
        hold = pool.get("hold_mirror", False)
        require(isinstance(hold, bool), "hold_mirror must be a boolean: " + name)
        if hold:
            self.held[name] = dict.fromkeys(source["models"], "mirror_on_hold")
            return
        key, ids = self.keys[name], self.directories[name]
        require(ids and len(key) >= 16 and len(set(ids)) == len(ids), "incomplete discovery for " + name)
        family = source["family"]
        group_cfg = self.cfg["groups"][family]
        require(
            family == pool["family"]
            and pool["adapter"] in ("openai", "anthropic", "gemini", "openrouter")
            and pool["connection_name"].strip()
            and valid_text(group_cfg["names"])
            and valid_text(pool["names"])
            and valid_text(pool["descriptions"]),
            "missing or invalid public translations " + name,
        )
        group = resolve(self.groups, "group_id", group_cfg.get("group_id"), family)
        # An existing group may be shared by several pools in this run.
        if family not in self.prepared:
            if not group:
                self.action("group.create", name=family)
            if any((group.get("names") or {}).get(k) != v for k, v in group_cfg["names"].items()):
                self.action(
                    "group.updateNames",
                    family=family,
                    version=group.get("version"),
                    names=group_cfg["names"],
                )
            self.prepared[family] = group
        target = resolve(self.pools, "pool_id", pool.get("pool_id"), name)
        pid = target.get("pool_id")
        require(not pid or pid != self.protected["pool_id"], "protected pool cannot be mirrored")
        conn = resolve(self.connections, "id", pool.get("connection_id"), pool["connection_name"])
        if conn:
            checked_connection(conn, key, name)
        else:
            self.action(
                "supplier.create", pool=name, name=pool["connection_name"], adapter=pool["adapter"]
            )
        cid = conn.get("id")
        by_id = {(s["adapter"], s["model"]): s for s in self.suppliers if s["connection_id"] == cid}
        require(
            len(by_id) == sum(s["connection_id"] == cid for s in self.suppliers),
            "duplicate supplier models",
        )
        if not target:
            self.action("pool.create", pool=name, family=family, description=pool["descriptions"]["zh"])
        elif (
            target["name"] != name
            or target["group_id"] != group.get("group_id")
            or target.get("description", "") != pool["descriptions"]["zh"]
        ):
            self.action(
                "pool.update",
                pool=name,
                family=family,
                version=target["version"],
                description=pool["descriptions"]["zh"],
            )
        content = {k: pool[k] for k in ("names", "descriptions")}
        if any((target.get(k) or {}) != v for k, v in content.items()) or any(
            target.get(k) for k in ("review_pool_names", "review_locales")
        ):
            self.action("pool.updateContent", pool=name, version=target.get("version"), **content)

        routes = unique(self.p.pages("route.list", pool_id=pid), "call_name") if pid else {}
        prices = unique(self.p.pages("price.list", pool_id=pid), "call_name") if pid else {}
        require(
            sum(not r["archived"] for r in routes.values()) == target.get("model_count", 0)
            and routes.keys() == prices.keys(),
            "partial target pool: " + name,
        )
        self.bindings[name] = dict(
            pool_id=pid,
            group_id=group.get("group_id"),
            connection=normalized_mask(conn),
            listed=target.get("authorization"),
            listing=self.listed.get(pid, {}).get("listing"),
            directory=digest(ids),
            credential=digest(key),
            price_version=target.get("price_version"),
            active_key_count=target.get("active_key_count", 0),
            previous_multiplier=target.get("multiplier"),
            previous_name=target.get("name"),
            previous_description=target.get("description"),
            previous_content={k: target.get(k) for k in ("names", "descriptions")},
            previous_group_id=target.get("group_id"),
            existing_models=len(routes),
            previous_prices={
                k: {
                    field: v.get(field)
                    for field in ("version_id", "billing", "components", "price_status", "price_version")
                }
                for k, v in prices.items()
            },
            previous_routes={
                k: dict(
                    strategy=v["strategy"],
                    bindings=binding_ids(v),
                    enabled=v["enabled"],
                    version=v["version"],
                    model_id=v["model_id"],
                )
                for k, v in routes.items()
            },
            active_models=[k for k, v in routes.items() if v["enabled"] and not v["archived"]],
        )
        require(
            not target.get("next_multiplier")
            and not (target.get("authorization") or {}).get("pending")
            and not (self.listed.get(pid, {}).get("listing") or {}).get("pending"),
            "scheduled change: " + name,
        )
        eligible, held, creates = {}, {}, []
        for call, row in source["models"].items():
            current = routes.get(call, {})
            blocked = (
                row.get("review")
                or ("not_in_directory" if call not in ids else None)
                or ("archived" if current.get("archived") else None)
                or ("paused" if call in pool.get("paused", []) else None)
                or (
                    "disabled"
                    if current
                    and not current["enabled"]
                    and call not in pool.get("resume", [])
                    and not self.was_added(name, call, current)
                    else None
                )
            )
            if blocked:
                held[call] = blocked
                continue
            requested = endpoint(pool, call, row)
            existing = by_id.get((requested["adapter"], call))
            if not existing:
                creates.append(requested)
            elif not matches_public_capabilities(existing, requested, current):
                require(
                    existing["enabled"] and call in pool.get("update_capabilities", []),
                    "review supplier capabilities: " + name + "/" + call,
                )
                linked = self.p.post("supplierModel.get", {"supplier_model_id": existing["id"]})["routes"]
                require(
                    all(x["pool_id"] == pid for x in linked or []),
                    "shared connection: create a separate binding",
                )
                self.action(
                    "supplierModel.save",
                    pool=name,
                    supplier_model_id=existing["id"],
                    expected_version=existing["version"],
                    model=requested,
                )
            eligible[call] = (row, requested, existing)
        for call in routes.keys() - source["models"].keys():
            held[call] = "absent_from_quote"
        for call, reason in sorted(held.items()):
            if routes.get(call, {}).get("enabled") and call in pool.get("disable", []):
                require(
                    reason in ("absent_from_quote", "paused"),
                    "cannot disable based solely on discovery failure: " + call,
                )
                self.action(
                    "model.setEnabled",
                    pool=name,
                    call=call,
                    version=routes[call]["model_version"],
                    enabled=False,
                )
        self.held[name] = held
        self.bindings[name]["reused"] = sorted(set(eligible) & set(routes))
        self.bindings[name]["directory_only"] = sorted(set(ids) - set(source["models"]))
        require(eligible, "empty eligible model list: " + name)
        if creates:
            self.action("supplierModel.batchSave", pool=name, models=creates)
        drafts = [k for k in eligible if k not in routes]
        if drafts:
            self.action("model.batchCreate", pool=name, call_names=drafts)
        for call, (row, requested, supplier) in eligible.items():
            route, price = routes.get(call, {}), prices.get(call, {})
            require(
                not price.get("pending") and price.get("price_status") != "promotion",
                "scheduled or promotional price: " + call,
            )
            target_id = supplier["id"] if supplier else None
            bindings = binding_ids(route)
            needs_route = bindings != [(target_id, True)]
            if needs_route:
                self.action(
                    "route.save",
                    pool=name,
                    call=call,
                    adapter=requested["adapter"],
                    old=bindings,
                    model_id=route.get("model_id"),
                    version=route.get("version", 0),
                )
            if route.get("capability_mode") == "manual" and sorted(route["operations"]) != sorted(
                requested["operations"]
            ):
                require(call in pool.get("follow_routes", []), "manual capability restriction: " + call)
                self.action("model.update", pool=name, call=call, version=route["model_version"])
            if not same_price(price, row, requested["operations"]):
                self.action(
                    "price.setModel",
                    pool=name,
                    call=call,
                    version=price.get("price_version"),
                    previous=price.get("components"),
                    operations=requested["operations"],
                    billing=row["billing"],
                    price=row["price"],
                )
        # Pin explicit prices before changing the displayed pool multiplier.
        if Decimal(str(target.get("multiplier") or "1")) != Decimal(source["multiplier"]):
            for call in held:
                require(
                    not routes.get(call, {}).get("enabled")
                    or prices[call]["price_status"] == "override"
                    or call in pool.get("disable", []),
                    "pool multiplier would affect a held model",
                )
            self.action(
                "price.setPoolMultiplier",
                pool=name,
                version=target.get("price_version", 0),
                multiplier=source["multiplier"],
            )
        for call in eligible:
            if not routes.get(call, {}).get("enabled"):
                self.action(
                    "model.setEnabled",
                    pool=name,
                    call=call,
                    version=routes.get(call, {}).get("model_version"),
                    enabled=True,
                )
        auth = target.get("authorization", {})
        if not auth.get("enabled"):
            self.action("pool.setAuthorization", pool=name, version=auth.get("version", 0))
        listing = self.listed.get(pid, {}).get("listing", {})
        if not listing.get("enabled"):
            self.action("pool.setListing", pool=name, version=listing.get("version"))

    def draft_file(self, pool, call):
        return self.journal / ("draft-" + digest([self.env, self.p.id, pool, call]) + ".json")

    def was_added(self, pool, call, current):
        path = self.draft_file(pool, call)
        if not path.is_file():
            return False
        draft = load(path)
        return (
            draft["model_id"] == current.get("model_id")
            and draft["pool_id"] == current.get("pool_id")
            and draft["call_name"] == call
        )

    def preview(self, names):
        require(names and len(set(names)) == len(names), "select one or more distinct pools")
        for name in names:
            self.prepare(name)
        data = dict(
            environment=self.env,
            platform=self.p.id,
            oem=self.o.id,
            source=digest(self.prices),
            mapping=digest(self.cfg),
            bindings=self.bindings,
            changes=self.changes,
            review=self.held,
        )
        self.plan_digest = digest(data)
        return dict(data, digest=self.plan_digest)

    def apply(self, expected):
        require(
            self.bindings and self.changes and expected == self.plan_digest,
            "preview changed or empty plan",
        )
        deferred = set()
        for action in self.changes:
            name = action.get("pool")
            if name in deferred and (
                action["method"].startswith("pool.set")
                or action["method"] == "model.setEnabled"
                and action["enabled"]
            ):
                continue
            pending = len(self.p.scheduled) + len(self.o.scheduled)
            self.dispatch(action)
            if len(self.p.scheduled) + len(self.o.scheduled) > pending:
                deferred.add(name)

    def dispatch(self, a):
        method = a["method"]

        def write(**params):
            return self.p.write(method, params, self.allowed)

        if method.startswith("group."):
            if method == "group.create":
                self.prepared[a["name"]] = write(name=a["name"])
            else:
                group = self.prepared[a["family"]]
                write(
                    group_id=group["group_id"],
                    names=a["names"],
                    mode="replace",
                    expected_version=group["version"],
                )
            return
        name = a["pool"]
        b = self.bindings[name]
        pid = b["pool_id"]
        conn = b["connection"]
        cid = conn["id"]
        if method == "supplier.create":
            result = write(
                name=a["name"],
                api_key=self.keys[name],
                base_url=ORIGIN,
                adapter=a["adapter"],
                enabled=True,
            )
            conn.update(id=result["connection_id"], version=result["version"])
        elif method in ("pool.create", "pool.update"):
            group_id = self.prepared[a["family"]]["group_id"]
            more = {"pool_id": pid, "expected_version": a["version"]} if pid else {}
            result = write(name=name, group_id=group_id, description=a["description"], **more)
            b.update(pool_id=result["pool_id"], version=result["version"])
        elif method == "pool.updateContent":
            write(
                pool_id=pid,
                expected_version=b.get("version", a["version"]),
                mode="replace",
                names=a["names"],
                descriptions=a["descriptions"],
            )
        elif method == "supplierModel.save":
            write(
                view="configured",
                connection_id=cid,
                supplier_model_id=a["supplier_model_id"],
                expected_version=a["expected_version"],
                **a["model"],
            )
        elif method == "supplierModel.batchSave":
            write(connection_id=cid, models=a["models"], expected_version=conn["version"])
            self.suppliers = [s for s in self.suppliers if s["connection_id"] != cid]
            self.suppliers.extend(self.p.pages("supplierModel.list", connection_id=cid, view="configured"))
        elif method == "model.batchCreate":
            result = write(pool_id=pid, call_names=a["call_names"])
            require(
                len(result["items"]) == len(a["call_names"])
                and all(
                    item["status"] == "created" and item["call_name"] == call
                    for item, call in zip(result["items"], a["call_names"])
                ),
                "concurrent or incomplete creation",
            )
            # A removal in this same pool may already have populated the route index.
            b.pop("models", None)
            for item in result["items"]:
                call = item["call_name"]
                private_json(
                    self.draft_file(name, call),
                    dict(pool_id=pid, model_id=item["model_id"], call_name=call),
                )
        elif method == "price.setPoolMultiplier":
            write(pool_id=pid, expected_version=a["version"], multiplier=a["multiplier"])
        elif method in ("pool.setAuthorization", "pool.setListing"):
            ready = self.p.post("pool.check", {"pool_id": pid, "buyer_id": self.o.id})
            require(ready["ready_count"] > 0, "no model ready for sale")
            if method == "pool.setAuthorization":
                write(pool_id=pid, expected_version=a["version"], buyer_id=self.o.id, enabled=True)
            else:
                live = self.o.post("pool.get", {"pool_id": pid})["listing"]
                require(
                    not live.get("pending") and a["version"] in (None, live["version"]), "changed listing"
                )
                if not live["enabled"]:
                    self.o.write(
                        method, dict(pool_id=pid, expected_version=live["version"], enabled=True), []
                    )
        else:
            call = a["call"]
            if "models" not in b:
                b["models"] = unique(self.p.pages("route.list", pool_id=pid), "call_name")
            require(call in b["models"], "refresh required, route missing: " + call)
            current = b["models"][call]
            mid = current["model_id"]
            if method == "route.save":
                matches = [
                    s
                    for s in self.suppliers
                    if s["connection_id"] == cid and s["adapter"] == a["adapter"] and s["model"] == call
                ]
                require(
                    len(matches) == 1 and matches[0]["enabled"], "missing or ambiguous upstream: " + call
                )
                require(
                    a["model_id"] in (None, mid) and current["version"] == a["version"],
                    "changed route: " + call,
                )
                write(
                    model_id=mid,
                    expected_version=a["version"],
                    strategy="priority",
                    bindings=[dict(supplier_model_id=matches[0]["id"], enabled=True)],
                )
                current["changed"] = True
            elif method == "price.setModel":
                state = self.p.post("price.get", dict(model_id=mid))
                require(
                    not state["pending"] and state["price_status"] != "promotion", "price plan changed"
                )
                if not current.get("changed") and a["version"] is not None:
                    require(state["price_version"] == a["version"], "changed price: " + call)
                elif a["previous"] and state["components"] != a["previous"]:
                    require(
                        state["price_status"] == "missing" or self.was_added(name, call, current),
                        "price changed during route update",
                    )
                write(
                    model_id=mid,
                    expected_version=state["price_version"],
                    price=a["price"],
                    billing=a["billing"],
                    operations=a["operations"],
                )
                current["changed"] = True
            elif method in ("model.update", "model.setEnabled"):
                state = self.p.post("model.check", dict(model_id=mid))
                if not current.get("changed") and a.get("version") is not None:
                    require(a["version"] == state["version"], "changed model: " + call)
                if method == "model.update":
                    write(model_id=mid, expected_version=state["version"], capability_mode="route")
                    current["changed"] = True
                else:
                    if a["enabled"]:
                        require(
                            state["configured"] and all(x["ready"] for x in state["checks"]),
                            "unready: " + call,
                        )
                    if state["enabled"] != a["enabled"]:
                        write(model_id=mid, expected_version=state["version"], enabled=a["enabled"])
                    self.draft_file(name, call).unlink(missing_ok=True)
            else:
                raise ValueError("unknown operation")


def discovery_names(cfg, names, protected):
    # An unavailable mirror must not block other pools. A protected route still
    # needs a fresh directory check, even when its retail mirror is on hold.
    return [
        name for name in names
        if protected or cfg["pools"][name].get("hold_mirror") is not True
    ]


def cli():
    parser = argparse.ArgumentParser(description=__doc__)
    for arg in ("mapping", "snapshot", "keys", "platform-key", "oem-key", "state"):
        parser.add_argument("--" + arg, required=True, type=Path)
    selection = parser.add_mutually_exclusive_group(required=True)
    selection.add_argument("--pool", action="append")
    selection.add_argument(
        "--protected", action="store_true", help="Only approved route changes in the protected pool"
    )
    parser.add_argument("--apply", metavar="DIGEST")
    args = parser.parse_args()
    cfg, prices, keys = load(args.mapping), parse(load(args.snapshot)), load(local_file(args.keys))
    env = cfg["environment"]
    require(env in ("production", "test"), "unknown environment")
    names = (
        sorted({n for route in cfg["protected"]["routes"].values() for n in route})
        if args.protected
        else args.pool
    )
    if args.protected:
        from aileader_routes import protected_apply, protected_preview
    require(set(names) <= set(prices), "invalid pools")
    discover = discovery_names(cfg, names, args.protected)
    require(len({keys[n] for n in discover}) == len(discover), "reused key")
    import uuid

    for value in (
        cfg["platform_id"],
        cfg["oem_id"],
        cfg["protected"]["operator_id"],
        cfg["protected"]["pool_id"],
    ):
        require(str(uuid.UUID(value)) == value, "expected canonical workspace and pool IDs")
    state = args.state / env / cfg["platform_id"]
    state.mkdir(mode=0o700, parents=True, exist_ok=True)
    journal = state / "commands"

    def operator(key, kind):
        post = Endpoint(env, local_file(key).read_text().strip())
        return Operator(post, env, cfg[kind + "_id"], kind, journal)

    platform = operator(args.platform_key, "platform")
    oem = operator(args.oem_key, "oem")
    directories = {name: directory(keys[name]) for name in discover}
    mirror = Mirror(env, cfg, prices, keys, directories, platform, oem, journal)
    plan = protected_preview(mirror, names) if args.protected else mirror.preview(names)
    path = state / ("preview-" + plan["digest"] + ".json")
    if args.apply:
        require(
            path.is_file() and load(path) == json.loads(json.dumps(plan)),
            "run preview for current state first",
        )
        if args.protected:
            protected_apply(mirror, plan, args.apply)
        else:
            mirror.apply(args.apply)
        if platform.scheduled or oem.scheduled:
            print(
                json.dumps(
                    {
                        "scheduled": platform.scheduled + oem.scheduled,
                        "verify": "Repeat preview after activation. Check deferred publishing actions.",
                    }
                )
            )
            return
        print("Applied. Checking current state.", flush=True)
        mirror = Mirror(env, cfg, prices, keys, directories, platform, oem, journal)
        plan = protected_preview(mirror, names) if args.protected else mirror.preview(names)
        path = state / ("after-" + plan["digest"] + ".json")
    private_json(path, plan)
    summary = dict(
        path=str(path),
        digest=plan["digest"],
        count=len(plan["changes"]),
        actions=dict(collections.Counter(row["method"] for row in plan["changes"])),
        held=[k for k, v in plan["review"].items() if v["decision"] == "hold"]
        if args.protected
        else {k: len(v) for k, v in plan["review"].items()},
    )
    print(json.dumps(summary, ensure_ascii=False))
    if args.apply and plan["changes"]:
        raise SystemExit("Changes remain. Review before retrying.")


if __name__ == "__main__":
    try:
        cli()
    except (OSError, KeyError, TypeError, AttributeError, http.client.HTTPException) as e:
        raise SystemExit(
            "Stopped: " + type(e).__name__ + ". Inspect the scope, inputs and receipts."
        ) from None
    except ValueError as e:
        raise SystemExit(str(e)) from None
