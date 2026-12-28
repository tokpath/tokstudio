"""Normalize a complete, signed-in price page snapshot. No network or write actions."""

import argparse
import json
import re
from decimal import Decimal, localcontext
from pathlib import Path

from ops import unique_object

COLUMNS = [
    "模型 ID",
    "计费档位",
    "输入 (Input)",
    "输出 (Output)",
    "缓存写 · 5m",
    "缓存写 · 1h",
    "缓存读取 (Hit)",
    "生效倍率",
]
METERS = ("input", "output", "cache_write_5m", "cache_write_1h", "cache")
NUMBER = r"(?:0|[1-9]\d{0,14})(?:\.\d{1,24})?"


def require(ok, message):
    if not ok:
        raise ValueError(message)


def decimal(raw, factor=1):
    require(re.fullmatch(NUMBER, raw), "expected an unsigned decimal")
    with localcontext() as ctx:
        ctx.prec = 50
        return format((Decimal(raw) * factor).normalize(), "f")


def load(path):
    return json.loads(Path(path).read_text(encoding="utf-8"), object_pairs_hook=unique_object)


def component(key, value):
    unit = {"output_image_images": "image", "request": "request"}.get(key, "token")
    return dict(key=key, unit=unit, per="1000000" if unit == "token" else "1", rate=value)


def token_price(row):
    tier = re.fullmatch(r"≤(\d+)K\n>\1K", row[1])
    require(tier or row[1] == "全长度标准", "unknown context tier")
    count = 2 if tier else 1
    rates = [{} for _ in range(count)]
    for key, cell in zip(METERS, row[2:7]):
        if key.startswith("cache_write") and cell.splitlines() == ["—"] * count:
            continue
        amounts = []
        for line in cell.splitlines():
            if re.fullmatch(r"US\$ " + NUMBER, line):
                continue
            require(line.startswith("¥ "), "unexpected currency or missing rate " + key)
            amounts.append(decimal(line[2:], 100))
        require(len(amounts) == count, "incomplete price " + key)
        for bucket, amount in zip(rates, amounts):
            bucket[key] = amount
    ttls = [ttl for ttl in ("5m", "1h") if "cache_write_" + ttl in rates[0]]
    inp = dict(modality="all", template="tokens")
    if ttls:
        inp["cache_write"] = ttls
    price = dict(components=[component(k, v) for k, v in rates[0].items()])
    if tier:
        require(0 < int(tier[1]) <= 9007199254740, "invalid context threshold")
        price["context_tiers"] = [dict(above_input_tokens=int(tier[1]) * 1000, rates=rates[1])]
    return dict(
        kind="token",
        billing=dict(input=[inp], output=[dict(modality="all", template="tokens")]),
        price=price,
    )


def fixed_price(row, by_image):
    unit = "张" if by_image else "次"
    specs = row[1].splitlines()
    require(
        specs == ["标准单次"]
        or (by_image and specs and all(re.fullmatch(r"\d+K", spec) for spec in specs)),
        "unknown specification",
    )
    rates, default = [], None
    for line in row[2].splitlines():
        if re.fullmatch(r"基准 US\$ " + NUMBER + "(?: / " + unit + ")?", line):
            continue
        m = re.fullmatch(r"(默认单价：)?¥ (" + NUMBER + ") / " + unit, line)
        require(m, "unexpected fixed price or unit")
        value = decimal(m[2], 100)
        if m[1]:
            require(default is None, "duplicate default rate")
            default = value
        else:
            rates.append(value)
    require(
        len(rates) == len(specs) and len(set(specs)) == len(specs),
        "missing or duplicate price specification",
    )
    if len(set(rates + ([default] if default is not None else []))) != 1:
        return dict(
            kind="variant",
            rates=dict(zip(specs, rates)),
            default=default,
            review="verify_resolution_mapping",
        )
    if not by_image:
        return dict(
            kind="request",
            price=dict(components=[component("request", rates[0])]),
            review="verify_billable_event",
        )
    return dict(
        kind="image",
        billing=dict(input=[], output=[dict(modality="image", template="images")]),
        price=dict(components=[component("output_image_images", rates[0])]),
    )


def parse_table(table, expected, base):
    require(table and table[0] == COLUMNS, "price columns changed")
    models, schedules = {}, {}
    for row in table[1:]:
        require(len(row) in (4, 8), "unexpected price row")
        model, _, label = row[0].partition("\n")
        require(re.fullmatch(r"[\w][\w./:+-]{0,192}", model) and ".." not in model, "invalid model name")
        require(row[-1].endswith("×"), "missing multiplier")
        factor = decimal(row[-1][:-1])
        peak = re.fullmatch(r"工作日 (\d\d:\d\d)[–-](\d\d:\d\d) \((" + NUMBER + r")×\)", label)
        if peak:
            require(
                len(row) == 8
                and row[1] == "全长度标准"
                and Decimal(factor) == Decimal(base) * Decimal(peak[3]),
                "unexpected peak price",
            )
            schedule = schedules.setdefault(model, [])
            entries = token_price(row)["price"]["components"]
            schedule.append(
                dict(
                    start=peak[1],
                    end=peak[2],
                    multiplier=factor,
                    rates={r["key"]: r["rate"] for r in entries},
                )
            )
            continue
        require(
            model not in models and factor == base, "duplicate model or unexpected effective multiplier"
        )
        if len(row) == 4:
            require(label in ("按张生图", "按次计费"), "unknown fixed-price basis")
            models[model] = fixed_price(row, label == "按张生图")
        else:
            require(label in ("", "长上下文阶梯"), "unexpected billing condition")
            models[model] = token_price(row)
    for model, slots in schedules.items():
        require(model in models and models[model]["kind"] == "token", "orphan peak rate")
        price = models[model]["price"]
        prior = "00:00"
        for slot in sorted(slots, key=lambda x: x["start"]):
            valid_time = r"(?:[01]\d|2[0-3]):[0-5]\d"
            require(
                re.fullmatch(valid_time, slot["start"])
                and (slot["end"] == "24:00" or re.fullmatch(valid_time, slot["end"]))
                and prior <= slot["start"] < slot["end"] <= "24:00",
                "invalid/overlapping peak rates",
            )
            require(set(slot["rates"]) == {x["key"] for x in price["components"]}, "incomplete peak rate")
            prior = slot["end"]
        price["workday_windows"] = sorted(slots, key=lambda x: x["start"])
    require(len(models) == expected and expected > 0, "partial model list")
    return models


def parse(snapshot):
    counts, pools = {}, {}
    for title in snapshot["families"]:
        match = re.fullmatch(r"(.+) (\d+) 个分组", title)
        require(match and match[1] not in counts and int(match[2]) > 0, "invalid family counter")
        counts[match[1]] = int(match[2])
    for row in snapshot["rows"]:
        name, family = row["pool"], row["family"]
        match = re.fullmatch(r"(" + NUMBER + r")× (\d+) 个模型", row["summary"])
        require(
            family in counts and match and name.strip() and name not in pools,
            "ambiguous or incomplete pool",
        )
        counts[family] -= 1
        base = decimal(match[1])
        require(Decimal(base) > 0, "zero pool multiplier")
        try:
            models = parse_table(row["table"], int(match[2]), base)
        except ValueError as exc:
            raise ValueError(f"{name} / {exc}") from exc
        pools[name] = dict(family=family, multiplier=base, models=models)
    require(pools and not any(counts.values()), "partial or empty catalog")
    return pools


def scaffold(pools, environment):
    """Create a review worksheet without inferring any upstream adapter, key or target identity."""

    def locales():
        return dict.fromkeys(("zh", "en", "ja", "ru", "hi", "ms", "th"), "")

    return {
        "environment": environment,
        "platform_id": "",
        "oem_id": "",
        "groups": {p["family"]: {"names": locales()} for p in pools.values()},
        "pools": {
            name: {
                "family": p["family"],
                "names": locales(),
                "descriptions": locales(),
                "connection_name": "",
                "adapter": "",
                "quality_approved": False,
                "hold_mirror": False,
                "paused": [],
                "overrides": {},
            }
            for name, p in pools.items()
        },
        "protected": {
            "operator_id": "",
            "pool_id": "",
            "multiplier": "0.75",
            "max_atg_per_image": "6",
            "routes": {},
            "hold": [],
        },
    }


if __name__ == "__main__":
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("snapshot")
    cli.add_argument(
        "--new-mapping",
        choices=["production", "test"],
        help="Print a blank review sheet instead of the normalized rates",
    )
    opts = cli.parse_args()
    pools = parse(load(opts.snapshot))
    print(
        json.dumps(
            scaffold(pools, opts.new_mapping) if opts.new_mapping else pools,
            ensure_ascii=False,
            sort_keys=True,
            indent=2,
        )
    )
