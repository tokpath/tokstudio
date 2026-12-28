"""Route-only maintenance for a separately priced pool.

Every binding must be reviewed by name. Nothing is inferred from model
similarity. Absent offers, disabled models and unapproved calls are held.
"""

from decimal import Decimal

from aileader_api import digest
from aileader_catalog import require


def peak_multiplier(pool, offer):
    return max(
        [Decimal(pool["multiplier"])]
        + [Decimal(row["multiplier"]) for row in offer.get("price", {}).get("workday_windows", [])]
    )


def price_fingerprint(books):
    # Include the actual active rules, overrides, versions and reference, but
    # not supplier health, route IDs or the time the request was made.
    return digest(
        {
            call: {
                k: row.get(k)
                for k in (
                    "model_id",
                    "price_version",
                    "pool_price_version",
                    "price_status",
                    "components",
                    "billing",
                    "version_id",
                    "reference",
                    "pool_multiplier",
                    "multiplier",
                    "pending",
                )
            }
            for call, row in books.items()
        }
    )


def check_binding(call, pool_name, pool, offer, ids, protected, required):
    require(
        offer and call in ids and not offer.get("review"), "unverified route: " + pool_name + "/" + call
    )
    require(
        Decimal(0) < peak_multiplier(pool, offer) <= Decimal(1),
        "peak multiplier exceeds protected limit: " + pool_name,
    )
    require(
        (offer["kind"] == "image") == bool(set(required) & {"image_generation", "image_edit"}),
        "incompatible billing: " + call,
    )
    if offer["kind"] == "image":
        price = offer["price"]["components"]
        require(
            len(price) == 1
            and price[0]["unit"] == "image"
            and Decimal(price[0]["per"]) == 1
            and Decimal(price[0]["rate"]) <= Decimal(protected["max_atg_per_image"]),
            "unreviewed image rate: " + call,
        )


def check_coverage(call, operations, candidates):
    # A second supplier can, for example, provide only a Chat fallback.
    # Do not remove Responses or add an unpriced operation when changing routes.
    required = set(operations)
    sets = [set(c["operations"]) for c in candidates]
    require(
        all(required.intersection(ops) for ops in sets) and set().union(*sets) == required,
        "incomplete or unexpected route coverage: " + call,
    )


def oem_scope(mirror):
    """A retained listing counts toward server-side impact even if the grant was withdrawn."""
    from aileader_sync import unique

    row = unique(mirror.pools, "pool_id")[mirror.protected["pool_id"]]
    require(row["buyer_id"] == mirror.o.id, "wrong OEM scope")
    sides = {key: row[key] for key in ("authorization", "listing")}
    require(
        all(isinstance(side["enabled"], bool) and not side.get("pending") for side in sides.values()),
        "pending OEM authorization or listing for protected pool",
    )
    return dict(operator_id=mirror.o.id, **sides)


def protected_preview(mirror, names):
    # No catalogue creation, pricing, enable, listing, authorization or
    # credential changes are permitted on this path.
    from aileader_sync import (
        binding_ids,
        checked_connection,
        endpoint,
        resolve,
        same_capabilities,
        unique,
    )

    p, cfg = mirror.p, mirror.protected
    pid, buyer = cfg["pool_id"], cfg["operator_id"]
    require(
        not any(x.get("pool_id") == pid for x in mirror.cfg["pools"].values()),
        "dedicated pool overlaps a mirrored pool",
    )
    rules = cfg["routes"]
    require(
        rules and set(names) == {n for row in rules.values() for n in row},
        "incomplete protected selection",
    )
    available = p.pages("pool.list", buyer_id=buyer)
    require(
        {x["pool_id"] for x in available if x.get("authorization", {}).get("enabled")} == {pid},
        "unexpected channel authorization",
    )
    target = unique(available, "pool_id")[pid]
    require(
        not target.get("next_multiplier")
        and not target["listing"].get("pending")
        and not target["authorization"].get("pending")
        and Decimal(target["multiplier"]) == Decimal(cfg["multiplier"]),
        "protected pool has a different multiplier or pending change",
    )
    routes = unique(p.pages("route.list", pool_id=pid), "call_name")
    books = unique(p.pages("price.list", pool_id=pid), "call_name")
    require(
        routes.keys() == books.keys()
        and sum(not row["archived"] for row in routes.values()) == target["model_count"],
        "incomplete protected pool",
    )
    eligible = {call for call, r in routes.items() if r["enabled"] and not r["archived"]}
    require(
        eligible == set(rules) | set(cfg.get("hold", [])) and not set(rules) & set(cfg.get("hold", [])),
        "review every active protected model",
    )
    fingerprint = price_fingerprint(books)
    if cfg.get("price_digest"):
        require(fingerprint == cfg["price_digest"], "protected price baseline changed")
    index = {}
    for name in names:
        pool = mirror.cfg["pools"][name]
        require(pool.get("quality_approved") is True, "quality not approved: " + name)
        conn = resolve(mirror.connections, "id", pool.get("connection_id"), pool["connection_name"])
        require(conn, "missing dedicated supplier connection: " + name)
        checked_connection(conn, mirror.keys[name], name)
        suppliers = [r for r in mirror.suppliers if r["connection_id"] == conn["id"]]
        index[name] = unique([dict(r, identity=(r["adapter"], r["model"])) for r in suppliers], "identity")
    changes, review = [], {}
    for call in sorted(eligible):
        r, book = routes[call], books[call]
        old = binding_ids(r)
        review[call] = dict(
            previous=old,
            operations=r["operations"],
            candidates=[],
            strategy=r["strategy"],
            decision="hold",
        )
        if call not in rules:
            continue
        require(
            r["operations"]
            and not book.get("pending")
            and book["price_status"] not in ("missing", "promotion"),
            "protected price not stable: " + call,
        )
        wanted = []
        for name in rules[call]:
            pool = mirror.prices[name]
            offer = pool["models"].get(call)
            mapping = mirror.cfg["pools"][name]
            check_binding(call, name, pool, offer, mirror.directories[name], cfg, r["operations"])
            require(call not in mapping.get("paused", []), "paused: " + call)
            spec = endpoint(mapping, call, offer)
            upstream = index[name][(spec["adapter"], call)]
            require(
                same_capabilities(upstream, spec),
                "capability mismatch: " + call,
            )
            wanted.append(upstream["id"])
            review[call]["candidates"].append(
                dict(
                    pool=name,
                    supplier_model_id=upstream["id"],
                    adapter=spec["adapter"],
                    upstream_version=upstream["version"],
                    max_multiplier=str(peak_multiplier(pool, offer)),
                    rates=offer["price"],
                    operations=spec["operations"],
                    streaming=spec["streaming_operations"],
                )
            )
        require(wanted and len(wanted) == len(set(wanted)), "missing or duplicate route: " + call)
        check_coverage(call, r["operations"], review[call]["candidates"])
        if old == [(sid, True) for sid in wanted]:
            review[call]["decision"] = "keep"
            continue
        review[call]["decision"] = "route_only"
        changes.append(
            dict(
                method="route.save",
                call=call,
                params=dict(
                    model_id=r["model_id"],
                    expected_version=r["version"],
                    keep_price_version=book["price_version"],
                    strategy=r["strategy"],
                    bindings=[dict(supplier_model_id=i, enabled=True) for i in wanted],
                ),
            )
        )
    audit = dict(
        environment=mirror.env,
        platform=p.id,
        channel=buyer,
        pool_id=pid,
        active_keys=target["active_key_count"],
        authorization=target["authorization"],
        listing=target["listing"],
        oem_scope=oem_scope(mirror),
        price_digest=fingerprint,
        mapping=digest(cfg),
        source=digest(mirror.prices),
        credentials=digest({n: mirror.keys[n] for n in names}),
        review=review,
        changes=changes,
    )
    return dict(audit, digest=digest(audit))


def protected_apply(mirror, plan, expected):
    require(plan["digest"] == expected and plan["changes"], "protected preview changed or empty")
    allowed = [mirror.protected["operator_id"]]
    scope = oem_scope(mirror)
    require(scope == plan["oem_scope"], "protected OEM impact changed")
    if scope["authorization"]["enabled"] or scope["listing"]["enabled"]:
        allowed.append(mirror.o.id)
    for action in plan["changes"]:
        mirror.p.write("route.save", action["params"], allowed)
    books = mirror.p.pages("price.list", pool_id=mirror.protected["pool_id"])
    require(
        plan["price_digest"] == price_fingerprint({row["call_name"]: row for row in books}),
        "post-change price mismatch",
    )
