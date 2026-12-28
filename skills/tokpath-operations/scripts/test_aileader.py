"""Regression cases use fictitious labels, keys and in-process transports."""

import copy
import tempfile
import unittest
from pathlib import Path
from unittest.mock import Mock

from aileader_api import Operator, digest
from aileader_catalog import COLUMNS, parse
from aileader_routes import (
    check_binding,
    check_coverage,
    oem_scope,
    price_fingerprint,
    protected_apply,
)
from aileader_sync import (
    Mirror,
    checked_connection,
    discovery_names,
    matches_public_capabilities,
    resolve,
    same_price,
)


def snapshot():
    return {
        "families": ["Group 1 个分组"],
        "rows": [
            {
                "family": "Group",
                "pool": "Demo",
                "summary": "0.4× 1 个模型",
                "table": [
                    COLUMNS,
                    ["test-model", "全长度标准", "¥ 3\nUS$ 7.5", "¥ 6", "—", "¥ 0", "¥ 0.3", "0.4×"],
                ],
            }
        ],
    }


class TestSnapshot(unittest.TestCase):
    def test_source_numbers_only_once(self):
        s = snapshot()
        row = s["rows"][0]["table"][1]
        row[0] += "\n长上下文阶梯"
        row[1] = "≤200K\n>200K"
        for j in range(2, 7):
            row[j] += "\n" + row[j].replace("¥ 3", "¥ 5")
        m = parse(s)["Demo"]["models"]["test-model"]
        self.assertEqual(m["billing"]["input"][0]["cache_write"], ["1h"])
        components = {c["key"]: c["rate"] for c in m["price"]["components"]}
        self.assertEqual(
            components, {"input": "300", "output": "600", "cache_write_1h": "0", "cache": "30"}
        )
        tier = m["price"]["context_tiers"][0]
        self.assertEqual(tier["above_input_tokens"], 200000)
        self.assertEqual(tier["rates"]["input"], "500")
        live = {
            "price_status": "override",
            "billing": {"chat": m["billing"]},
            "components": [
                {
                    "component": k,
                    "unit": "token",
                    "amount_atg": rate,
                    "per": "1000000",
                    "context_tiers": [{"above_input_tokens": 200000, "amount_atg": tier["rates"][k]}],
                }
                for k, rate in components.items()
            ],
        }
        self.assertTrue(same_price(live, m, ["chat"]))
        live["components"][0]["context_tiers"][0]["amount_atg"] = "300"
        self.assertFalse(same_price(live, m, ["chat"]))

    def test_schedule_and_protected_pool(self):
        s = snapshot()
        table = s["rows"][0]["table"]
        peak = table[1].copy()
        peak[0] += "\n工作日 09:00–12:00 (3×)"
        peak[2], peak[-1] = "¥ 9", "1.2×"
        table.insert(1, peak)
        pool = parse(s)["Demo"]
        row = pool["models"]["test-model"]
        self.assertEqual(row["price"]["workday_windows"][0]["rates"]["input"], "900")
        with self.assertRaises(ValueError):
            check_binding("test-model", "Demo", pool, row, ["test-model"], {}, ["chat"])
        peak[0] = peak[0].replace("3×", "2×")
        peak[-1] = "0.8×"
        pool = parse(s)["Demo"]
        check_binding(
            "test-model", "Demo", pool, pool["models"]["test-model"], ["test-model"], {}, ["chat"]
        )
        table.append(peak)
        with self.assertRaises(ValueError):
            parse(s)

    def test_restricted_public_model_and_partial_backup(self):
        requested = dict(operations=["chat"], streaming_operations=["chat"], native_protocols=[])
        supplier = dict(
            enabled=True,
            capabilities=[
                dict(operation="chat"),
                dict(operation="chat", streaming=True),
                dict(operation="transcription"),
            ],
        )
        manual = dict(operations=["chat"], capability_mode="manual")
        self.assertTrue(matches_public_capabilities(supplier, requested, manual))
        self.assertFalse(
            matches_public_capabilities(supplier, requested, dict(manual, capability_mode="route"))
        )
        self.assertFalse(
            matches_public_capabilities(supplier, dict(requested, native_protocols=["messages"]), manual)
        )
        full = {"operations": ["chat", "responses"]}
        check_coverage("demo", full["operations"], [requested, full])
        with self.assertRaises(ValueError):
            check_coverage("demo", full["operations"], [requested])
        with self.assertRaises(ValueError):
            check_coverage("demo", requested["operations"], [full])

    def test_fixed_rates_and_unknown_events(self):
        s = snapshot()
        table = s["rows"][0]["table"]
        table[1] = ["im\n按张生图", "1K\n2K", "¥ 0.06 / 张\n¥ 0.06 / 张", "0.4×"]
        self.assertEqual(parse(s)["Demo"]["models"]["im"]["price"]["components"][0]["rate"], "6")
        table[1][2] = "¥ 0.06 / 张\n¥ 0.09 / 张"
        self.assertIn("review", parse(s)["Demo"]["models"]["im"])
        table[1] = ["search\n按次计费", "标准单次", "¥ 0.05 / 次", "0.4×"]
        self.assertIn("review", parse(s)["Demo"]["models"]["search"])

    def test_missing_and_ambiguous_are_not_disables(self):
        fixtures = []
        for field, value in [("rows", []), ("families", []), ("families", ["Group 2 个分组"])]:
            fixtures.append(dict(snapshot(), **{field: value}))
        for bad in ["3", "US$ 3", "¥ -1", "¥ 3 / 张", "—"]:
            s = snapshot()
            s["rows"][0]["table"][1][2] = bad
            fixtures.append(s)
        for bad in [[], ["模型 ID"]]:
            s = snapshot()
            s["rows"][0]["table"][0] = bad
            fixtures.append(s)
        s = snapshot()
        s["rows"][0]["table"].append(s["rows"][0]["table"][1])
        fixtures.append(s)
        for f in fixtures:
            with self.assertRaises(ValueError):
                parse(f)
        with self.assertRaises(ValueError):
            resolve([{"name": "one", "id": "a"}, {"name": "two", "id": "b"}], "id", "a", "two")
        with self.assertRaises(ValueError):
            checked_connection(
                {"enabled": True, "key_preview": "demo••••test", "base_url": "https://example.invalid/v1"},
                "demo-private-test",
                "demo",
            )

    def test_protected_price_identity(self):
        book = {"a": {"price_version": 1, "components": [{"amount_atg": "10"}], "billing": {"chat": {}}}}
        before = price_fingerprint(book)
        for k, v in [("price_version", 2), ("components", [{"amount_atg": "11"}]), ("billing", {})]:
            changed = copy.deepcopy(book)
            changed["a"][k] = v
            self.assertNotEqual(before, price_fingerprint(changed))


class TestReplay(unittest.TestCase):
    def test_protected_scope_tracks_listing_independently_of_grant(self):
        p = Mock()
        p.pages.return_value = []
        row = dict(
            pool_id="pid",
            buyer_id="www",
            authorization=dict(enabled=False, version=2),
            listing=dict(enabled=True, version=1),
        )
        mirror = Mock(
            p=p,
            o=Mock(id="www"),
            pools=[row],
            protected=dict(pool_id="pid", operator_id="channel"),
        )
        for grant, listed in [(False, True), (True, False), (True, True), (False, False)]:
            row["authorization"]["enabled"] = grant
            row["listing"]["enabled"] = listed
            scope = copy.deepcopy(oem_scope(mirror))
            plan = dict(
                oem_scope=scope,
                price_digest=price_fingerprint({}),
                digest="reviewed",
                changes=[{"params": {"model_id": "m"}}],
            )
            protected_apply(mirror, plan, "reviewed")
            allowed = ["channel", "www"] if grant or listed else ["channel"]
            p.write.assert_called_once_with("route.save", {"model_id": "m"}, allowed)
            p.reset_mock()
            row["listing"]["version"] += 1
            with self.assertRaises(ValueError):
                protected_apply(mirror, plan, "reviewed")
            p.write.assert_not_called()
        for kind in ["listing", "authorization"]:
            row[kind]["pending"] = {"enabled": True}
            with self.assertRaises(ValueError):
                oem_scope(mirror)
            del row[kind]["pending"]
        row["buyer_id"] = "unrelated"
        with self.assertRaises(ValueError):
            oem_scope(mirror)

    def test_held_mirror_does_not_relist_or_change_models(self):
        pool = {"hold_mirror": True}
        stub = Mock(
            cfg={"pools": {"Demo": pool}}, prices={"Demo": parse(snapshot())["Demo"]}, held={}
        )
        Mirror.prepare(stub, "Demo")
        self.assertEqual(stub.held, {"Demo": {"test-model": "mirror_on_hold"}})
        self.assertEqual(discovery_names(stub.cfg, ["Demo"], False), [])
        self.assertEqual(discovery_names(stub.cfg, ["Demo"], True), ["Demo"])
        stub.action.assert_not_called()
        pool["hold_mirror"] = "false"
        with self.assertRaises(ValueError):
            Mirror.prepare(stub, "Demo")

    def test_disable_then_add_in_same_pool(self):
        old = dict(call_name="old", model_id="previous", version=1)
        new = dict(call_name="new", model_id="created", version=0)
        p = Mock(id="platform")
        p.pages.return_value = []
        cfg = dict(
            environment="test",
            platform_id=p.id,
            oem_id="oem",
            protected=dict(pool_id="other", operator_id="channel"),
            groups={},
            pools={},
        )
        with tempfile.TemporaryDirectory() as folder:
            mirror = Mirror("test", cfg, {}, {}, {}, p, Mock(id="oem", pages=lambda *_: []), folder)
            mirror.bindings["pool"] = dict(pool_id="pid", connection={"id": "cid"})
            mirror.suppliers = [
                dict(connection_id="cid", adapter="openai", model="new", id="sid", enabled=True)
            ]
            p.pages.side_effect = [[old], [old, new]]
            p.post.return_value = dict(version=1, enabled=True)
            p.write.side_effect = [{}, dict(items=[dict(new, status="created")]), {}]
            mirror.dispatch(
                dict(method="model.setEnabled", pool="pool", call="old", enabled=False, version=1)
            )
            mirror.dispatch(dict(method="model.batchCreate", pool="pool", call_names=["new"]))
            mirror.dispatch(
                dict(
                    method="route.save",
                    pool="pool",
                    call="new",
                    adapter="openai",
                    model_id=None,
                    version=0,
                )
            )
            method, params, _ = p.write.call_args.args
            self.assertEqual((method, params["model_id"]), ("route.save", "created"))
            self.assertEqual(params["bindings"], [dict(supplier_model_id="sid", enabled=True)])

    def test_scope_truncation_and_timeout_after_commit(self):
        commands = []

        def api(method, params, command=None):
            if method == "system.info":
                return dict(
                    environment="test", operator=dict(id="own", kind="platform"), key_name="acceptance"
                )
            if method == "system.describe":
                return dict(method=params["method"], mode="preview", paid=False, external=False)
            if method == "route.list":
                return dict(items=[{"id": "one"}], next_cursor="incomplete", as_of="now")
            if params.get("dry_run"):
                return {"dry_run": True}
            commands.append(command)
            if len(commands) == 1:
                raise TimeoutError()
            return dict(operation_id="done", status="saved")

        with tempfile.TemporaryDirectory() as folder:
            with self.assertRaises(ValueError):
                Operator(api, "production", "own", "platform", folder)
            op = Operator(api, "test", "own", "platform", folder)
            with self.assertRaises(ValueError):
                op.pages("route.list")
            with self.assertRaises(ValueError):
                op.write("route.save", {}, [])
            with self.assertRaises(ValueError):
                op.write("pool.setListing", {}, ["oem"])
            with self.assertRaises(ValueError):
                op.write("supplier.delete", {}, ["oem"])
            params = {"name": "Demo", "api_key": "temporary-secret-do-not-log"}
            with self.assertRaises(TimeoutError):
                op.write("supplier.create", params, [])
            op.write("supplier.create", params, [])
            self.assertEqual(commands[0], commands[1])
            journal = list(Path(folder).glob("*.json"))
            self.assertEqual(len(journal), 1)
            self.assertNotIn(params["api_key"], journal[0].read_text())
            self.assertNotEqual(digest(params), digest(dict(params, name="Altered")))


if __name__ == "__main__":
    unittest.main()
