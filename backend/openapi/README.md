# TokenHub API contract

[tokenhub.json](tokenhub.json) contains the OpenAPI 3.1 contract. All amounts are decimal strings. Model prices and customer balances use ATG. Orders and receipts also carry their original currency and amount.

- [平台运营 API 接入手册](../../docs/product-spec/TokenHub平台运营API接入手册-v1.md)
- [经营方管理 API 接入手册](../../docs/product-spec/TokenHub经营方管理API接入手册-v1.md)
- [用户 API 接入手册](../../docs/product-spec/TokenHub用户API接入手册-v1.md)

## Entry points

| Audience | Public endpoint | Credential |
| --- | --- | --- |
| Operations tool | `POST /api/admin/v1` | Per-workspace operations Key, issued by its owner in the staff console |
| Direct platform channel | `POST /api/partner/v1` | Management Key in a Bearer header, method and params in the request body |
| End user | `GET /v1/models`, `GET /v1/balance`, `GET /v1/usage` | Model Key for one pool |
| Model client | `/v1/*` or `/v1beta/models/*` | Model Key in the header documented for that protocol |
| Browser | `/api/v1/*` | Session cookie, same origin, CSRF token and UUID idempotency key on writes |

The edge strips `/api` from browser, channel and operations requests. Server routes are `/partner/v1` and `/admin/v1`. Model traffic uses the public path unchanged. A channel can only manage its own customers. The partner wallet covers external issuance only. A model Key can use eligible customer ATG from all sources, subject to its own budget and scope.

Operations are limited to the management hostname or the standalone test host. The legacy channel alias does not apply. The RPC variants, permissions and examples use [one method registry](../internal/portal/adminspec/). Use `system.methods` and `system.describe` for the actual grants. Use a unique UUID per write, repeat the same key and body after a timeout, and reconcile an unconfirmed external action via its operation ID. The credential-management routes under `/v1/operators/{operatorId}/operation-keys` and owner-only invitation delivery require a staff session. They are unavailable to operations tools.

The platform channel API uses the configured internal host. A legacy public hostname may also serve that channel while the migration setting is enabled. Replays on either host use the same identities and idempotency scope. Retail customers use their own brand. A contact email on a managed customer does not create login credentials.

A model call accepts an optional stable `Idempotency-Key` up to 150 characters. The browser playground passes an active `key_id`. For an interrupted submission, use `GET /v1/me/playground/request` with the same `key_id` and `idempotency_key`. Use the admitted request ID for billing and any retained result. Successful direct responses follow the client protocol. Streaming uses SSE and binary outputs use their media type.

Usage queries look back one UTC calendar month and paginate in reverse chronological order. A failed upstream response may contain billable usage. Use `charged_atg`, `corrected_charged_atg` and `net_charged_atg` to reconcile the original charge, reversals and net charge. The user endpoint is limited to the current model Key. The channel query remains limited to the operator's integrated pool and service relationship.

The following paths are internal. Browser retail operations are under `/v1/me/atg/`. Operator inventory, supply, retail, exceptions, promotion and payouts are under `/v1/operators/{operatorId}/atg/`. Purchase quotes expire and do not reserve inventory. Accept the signed quote before paying. Order stock reservations expire after 15 minutes. A trusted payment confirmation and delivery are separate events. Replaying a transaction cannot double-credit a customer. Closeouts retain the original order and any exceptional receipts. Staff may fulfill a proven timely payment once after rechecking inventory and eligibility.

The server-only callback at `POST /v1/payments/{provider}/notify` requires an installed adapter. No live online gateway is bundled. Browser actions cannot confirm online payment. Financial exports retain each amount's original currency and time.

## Contract maintenance

Install locked web dependencies and run from the repository root.

```sh
node scripts/refactor-openapi.cjs
node scripts/refactor-openapi.cjs --check
node --test backend/openapi/contract.test.cjs
```

The generator reads the Zod contracts in `web/lib` and reviewed inputs from this directory. Update `operator-operations.json` and `operator-inputs.cjs` for operator workflows. Update `atg-contract.cjs` for retail, supply and commission paths. Keep concurrent versions from authorized reads when a mutation requires them. The server validates identity, scope, permission and state independently. Validate the resulting references, paths and mutation permissions with `--check`.
