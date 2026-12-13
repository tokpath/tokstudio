# TokenHub API contract

[tokenhub.json](tokenhub.json) contains the OpenAPI 3.1 contract. All amounts are decimal strings. Model prices and customer balances use ATG. Orders and receipts also carry their original currency and amount.

## Entry points

| Audience | Public endpoint | Credential |
| --- | --- | --- |
| Direct platform channel | `POST /api/partner/v1` | Management Key in a Bearer header, method and params in the request body |
| End user | `GET /v1/models`, `GET /v1/balance`, `GET /v1/usage` | Model Key for one pool |
| Model client | `/v1/*` or `/v1beta/models/*` | Model Key in the header documented for that protocol |
| Browser | `/api/v1/*` | Session cookie, same origin, CSRF token and UUID idempotency key on writes |

The edge strips `/api` from browser and channel requests. The management server route is `/partner/v1`. Model traffic uses the public path unchanged. A channel can only manage its own customers. The partner wallet covers external issuance only. A model Key can use eligible customer ATG from all sources, subject to its own budget and scope.

A model call accepts an optional stable `Idempotency-Key` up to 150 characters. The browser playground passes an active `key_id`. For an interrupted submission, use `GET /v1/me/playground/request` with the same `key_id` and `idempotency_key`. Use the admitted request ID for billing and any retained result. Successful direct responses follow the client protocol. Streaming uses SSE and binary outputs use their media type.

Browser retail operations are under `/v1/me/atg/`. Operator inventory, supply, retail, exceptions, promotion and payouts are under `/v1/operators/{operatorId}/atg/`. Purchase quotes expire and do not reserve inventory. Accept the signed quote before paying. Repeating a payment reference with incompatible details cannot issue a second grant.

## Contract maintenance

Install locked web dependencies and run from the repository root.

```sh
node scripts/refactor-openapi.cjs
node scripts/refactor-openapi.cjs --check
node --test backend/openapi/contract.test.cjs
```

The generator reads the Zod contracts in `web/lib` and reviewed inputs from this directory. Update `operator-operations.json` and `operator-inputs.cjs` for operator workflows. Update `atg-contract.cjs` for retail, supply and commission paths. Keep concurrent versions from authorized reads when a mutation requires them. The server validates identity, scope, permission and state independently. Validate the resulting references, paths and mutation permissions with `--check`.
