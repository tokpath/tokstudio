# TokenHub 经营方管理 API 接入手册

管理 API 面向已开通此服务的平台直属渠道。负责人在管理台签发管理 Key，经营方在自己的服务端保管和使用。请勿将管理 Key 放入客户端或写入日志。

经营方可以管理本方直属客户，包括站内注册和通过 API 创建的客户。每位客户可持有多把模型 Key。管理 API 使用渠道约定的模型池，创建 Key 或查询目录均无需传入池编号。

## 公共调用约定

### 入口和请求头

**所有管理方法共用 `POST /api/partner/v1`。** 查询模型、创建客户和发放 ATG 时，使用相同的地址和管理 Key，通过请求体中的 `method` 选择操作，用 `params` 传入参数。

| 请求头 | 何时传 | 值 |
| --- | --- | --- |
| `Authorization` | 每次 | `Bearer <经营方管理 Key>`。操作范围由该 Key 决定，可管理本经营方的直属客户。 |
| `Content-Type` | 每次 | `application/json`。请求和响应均使用 UTF-8。 |
| `Idempotency-Key` | 创建或绑定客户，创建、启停或轮换模型 Key | 经营方为本次业务操作生成的 UUID。超时重试时沿用原值。钱包加减用请求体的 `transaction_id` 去重。 |

正式接入请将 `TOKENHUB_ORIGIN` 设为 `https://inner.tokpath.com`，将 `TOKENHUB_PARTNER_KEY` 设为管理 Key。仍处于过渡期的直属渠道可继续使用 `https://www.tokpath.com`，切换时只改源地址，保留原客户、密钥和业务编号。无需换 Key、重新建户或重复发放。

初次接入可用下面的只读请求查询模型目录。接口可能增加响应字段，解析时请忽略未使用的字段。

```bash
curl -sS -X POST "$TOKENHUB_ORIGIN/api/partner/v1" \
  -H "Authorization: Bearer $TOKENHUB_PARTNER_KEY" \
  -H "Content-Type: application/json" \
  --data '{"method":"model.list","params":{"limit":1}}'
```

### 请求体和响应体

请求体只有两个顶层字段。名称区分大小写，未知字段会被拒绝。

| 请求字段 | 类型 | 必填 | 含义 |
| --- | --- | --- | --- |
| `method` | string | 是 | 要执行的管理方法，例如 `wallet.getBalance`。 |
| `params` | object | 是 | 该方法的参数。没有参数时传 `{}`。 |

**成功返回 HTTP 200。** `request_id` 是 TokenHub 为这一次 HTTP 请求生成的 UUID，`result` 是该方法的结果。下面是一次余额查询的完整响应。

```json
{
  "request_id": "00000000-0000-4000-8000-000000000900",
  "result": {
    "customer_id": "00000000-0000-4000-8000-000000000101",
    "balance_atg": "25.5",
    "held_atg": "2",
    "available_atg": "23.5"
  }
}
```

**失败时返回相应的 HTTP 状态和 `error`。** 程序根据 `code` 处理，`message` 可展示给用户。`retryable` 表示是否适合按原请求退避重试。`details` 为可选对象。向 TokenHub 反馈问题时请提供 `request_id`。

```json
{
  "request_id": "00000000-0000-4000-8000-000000000917",
  "error": {
    "code": "insufficient_external_atg",
    "message": "外部可用额度不足，本次未扣减。当前可扣 23.5 ATG。",
    "retryable": false,
    "details": {"available_atg": "23.5"}
  }
}
```

### 通用字段和重试

| 约定 | 使用方式 |
| --- | --- |
| 客户标识 | 方法要求“客户标识”时，两个字段只填一个。`customer_id` 为 TokenHub 客户 UUID。`external_user_id` 为经营方自己的用户 ID，区分大小写，1–128 字符，在本经营方内唯一。绑定方法需要同时提供两个 ID。 |
| ATG 数量 | 用十进制字符串，例如 `"25.5"`。整数最多 20 位，小数最多 18 位，不使用千分位或科学计数法。 |
| 时间 | 使用 UTC RFC 3339 字符串，例如 `2026-12-04T08:00:00Z`。时间筛选包含 `from`，不包含 `to`。 |
| 分页 | `limit` 为可选整数，范围 1–100，默认 50。首页省略 `cursor`。下一页将上次返回的 `next_cursor` 原样传作 `cursor`，其他参数保持一致。`next_cursor: null` 表示末页。 |

客户和 Key 的写操作按经营方及 `Idempotency-Key` 去重，记录随业务记录保留。钱包加减按经营方及 `transaction_id` 去重，同一经营方内跨客户、跨加减方向永久唯一。**遇到超时，用原编号、原方法和原参数重试。** 已成功的写入只返回原操作结果。同一编号改用于其他操作或参数会得到 `idempotency_conflict`。

自动签发和轮换只在该写操作首次成功响应中返回完整密钥。要读取某把 Key 的当前密钥和状态，调用 [key.list](#method-key-list)。管理 Key 长期有效，可撤销或轮换，轮换后客户映射和幂等记录继续有效。

### 按任务查找方法

| 我想做什么 | 方法 |
| --- | --- |
| 查询经营方可用模型和调用能力 | [model.list](#method-model-list) |
| 建客户、批量导入、查客户、绑定外部 ID | [customer.create](#method-customer-create) · [customer.batchCreate](#method-customer-batchcreate) · [customer.get](#method-customer-get) · [customer.bindExternalId](#method-customer-bindexternalid) |
| 生成或导入模型 Key、查列表、停用、启用、轮换 | [key.create](#method-key-create) · [key.list](#method-key-list) · [key.disable](#method-key-disable) · [key.enable](#method-key-enable) · [key.rotate](#method-key-rotate) |
| 查外部余额、发放、扣减、查原单、查流水 | [wallet.getBalance](#method-wallet-getbalance) · [wallet.credit](#method-wallet-credit) · [wallet.debit](#method-wallet-debit) · [wallet.getTransaction](#method-wallet-gettransaction) · [wallet.listTransactions](#method-wallet-listtransactions) |
| 查询模型调用用量和实际扣费 | [usage.list](#method-usage-list) |

以下各节的请求示例都是发送到上述 POST 入口的完整 JSON 请求体。示例中的 UUID、金额、密钥和模型名称仅用于说明字段格式。

## 模型目录

<a id="method-model-list"></a>

### `model.list` 查询可用模型及接口能力

返回本渠道约定池中已授权、已上架、可计费且有可用路由的模型与能力。按 `model_id` 升序分页。目录查询不发起推理，不扣 ATG。

**请求**

```json
{
  "method": "model.list",
  "params": {"limit": 50}
}
```

**成功响应**

下例中，经营方当前有一个对话模型，客户可以选择其中一个协议入口调用它。

```json
{
  "request_id": "00000000-0000-4000-8000-000000000901",
  "result": {
    "api_origin": "https://inner.tokpath.com",
    "as_of": "2026-12-04T08:00:00Z",
    "catalog_status": "ready",
    "items": [
      {
        "model_id": "demo-dialogue",
        "name": "示例对话模型",
        "capabilities": [
          {
            "capability": "chat",
            "protocol": "openai",
            "method": "POST",
            "path": "/v1/chat/completions",
            "transports": ["sync", "sse"],
            "auth_header": "Authorization",
            "auth_scheme": "bearer",
            "headers": {},
            "query": {}
          },
          {
            "capability": "messages",
            "protocol": "anthropic",
            "method": "POST",
            "path": "/v1/messages",
            "transports": ["sync"],
            "auth_header": "x-api-key",
            "auth_scheme": "raw",
            "headers": {"anthropic-version": "2023-06-01"},
            "query": {}
          }
        ]
      }
    ],
    "next_cursor": null
  }
}
```

**字段说明**

| 请求参数 | 类型 | 必填 | 含义 |
| --- | --- | --- | --- |
| `limit`、`cursor` | integer、string | 否 | 公共分页参数。模型按公开 `model_id` 升序返回。可用 `params: {}` 查询首页。 |

| 返回字段 | 类型 | 含义 |
| --- | --- | --- |
| `api_origin`、`as_of` | string 或 null、时间 | 客户调用模型所用的品牌源地址，以及本页目录的判定时间。品牌入口未就绪时地址为 `null`。 |
| `catalog_status` | string | `ready` 表示业务已开放，`items` 仍可能因没有符合条件的模型而为空。`business_closed` 表示模型业务未开放，`endpoint_unavailable` 表示品牌入口未就绪。后两种情况均返回 HTTP 200、`items: []` 和 `next_cursor: null`。 |
| `items[]` | object | 每项含公开调用标识 `model_id`、展示名 `name`，以及该模型实际可用的入口数组 `capabilities`。 |
| `next_cursor` | string 或 null | 下一页游标。 |

**选择调用接口。** 按返回的操作、路径及流式标记选择客户端入口，平台自动适配可用线路。管理 API 只查目录，不会产生推理费用。客户用绑定目标池的模型 Key 查询 `GET /v1/models?view=detail` 可核对该 Key 的实际范围和服务价。单价已含倍率。`prices[].workday_windows` 如有值，按 UTC+8 周一至周五受理时刻使用对应分项价，含开始、不含结束，不随节假日调休调整。其余时间使用基础价。上下文分档按 `context_tiers` 的严格大于条件选择。

**如何使用 `capabilities[]`。** 请求体的 `method: "model.list"` 用来查询目录。返回值中的 `method` 和 `path` 则告诉客户，此后使用模型 Key 发起推理时应访问哪个地址。推理地址由 `api_origin` 和 `path` 拼成，再附上 `query` 中的查询参数。

| 入口字段 | 含义 |
| --- | --- |
| `capability`、`protocol` | 能力和协议。能力有 `chat`、`responses`、`messages`、`embedding`、`image_generation`、`image_edit`、`speech`、`transcription`、`video_generation`。协议有 `openai`、`anthropic`、`gemini`、`elevenlabs`。 |
| `method`、`path` | 模型调用的 HTTP 方法和含版本路径。模板中的 `{model}` 使用公开模型 ID，`{voice_id}` 使用音色 ID，按路径段做 URL 编码。 |
| `transports` | 支持方式的非空数组。`sync` 为普通响应，`sse` 为流式，`ws` 为 WebSocket，`async` 为异步任务，`batch` 为批量任务。以该入口实际列出的值为准。 |
| `auth_header`、`auth_scheme` | 模型 Key 的鉴权头名称和传值格式。`bearer` 表示使用 `Bearer <模型 Key>`，`raw` 表示直接传模型 Key 原值。 |
| `headers`、`query` | 固定协议头、查询参数，均为对象，无固定值时为 `{}`。例如 Gemini 文本 SSE 入口要求 `alt=sse`。 |

请用 `capability`、`protocol`、`method`、`path` 和 `transports` 一起匹配入口。同一条路径可对应多项能力，按路径去重会丢失入口。例如 Gemini 同步文本、图片生成和图片编辑都可以使用 `POST /v1beta/models/{model}:generateContent`。只向用户展示该模型实际列出的能力。

- `gemini` 的 `image_generation` 和 `image_edit` 使用 `x-goog-api-key` 传模型 Key 原值，JSON 传 `contents[].parts` 和 `generationConfig.responseModalities`。编辑还需要图片部分和 MIME 类型。同步响应从 `candidates[].content.parts[]` 读取图像。
- `openai` 的 `image_generation` 和 `image_edit` 按目录使用各自的生成或编辑路径。请按所选协议构造请求，避免把同一个请求体发送到所有入口。
- 经营方目录用于获知本方供应范围。替客户展示特定 Key 的可用模型、计价分项或余额时，请使用该客户的模型 Key 和[用户 API](TokenHub用户API接入手册-v1.md)。其中的价格和余额以 ATG 计，经营方外部钱包与整户可用额度含义不同。

实际推理仍需通过客户模型 Key 的白名单、预算和余额检查。使用 SDK 时注意避免重复拼接版本路径。WebSocket 入口用 `wss` 并发送 `response.create`，ElevenLabs 原生语音合成返回 MP3。

目录不按客户余额或经营方库存筛选。客户可用 ATG 不足会在推理受理时返回 `insufficient_asset`。经营方库存不足会影响新增发放，客户已取得的 ATG 仍可使用。

## 客户

创建或绑定客户后，建议保存返回的 `customer_id`，后续按此 ID 操作。手头只有外部 ID 时，可在 [customer.get](#method-customer-get) 中传 `external_user_id` 找回对应的 `customer_id`。

<a id="method-customer-create"></a>

### `customer.create` 创建客户

按外部 ID 为本经营方的直属客户建档。管理 API 已开通时，关闭网站公开注册仍可办理。可选填联系邮箱 `email`，用户无需设置站内密码或填写邀请人，按经营方当前的注册奖励规则办理，未设置奖励时发放额为零。请求须发送 `Idempotency-Key` 请求头。

**请求**

```json
{
  "method": "customer.create",
  "params": {"external_user_id": "U1001", "display_name": "示例客户", "email": "user@example.com"}
}
```

**成功响应**

```json
{
  "request_id": "00000000-0000-4000-8000-000000000902",
  "result": {
    "customer": {
      "customer_id": "00000000-0000-4000-8000-000000000101",
      "external_user_id": "U1001",
      "display_name": "示例客户",
      "email": "user@example.com",
      "email_verified": false,
      "status": "active",
      "created_at": "2026-12-04T07:55:00Z"
    },
    "created": true
  }
}
```

**字段说明**

| 字段 | 要求 | 类型与含义 |
| --- | --- | --- |
| `params.external_user_id` | 必填 | 字符串，1–128 字符。本经营方内唯一，区分大小写。 |
| `params.display_name` | 选填 | 展示名称，1–128 字符的字符串，默认使用外部 ID。 |
| `params.email` | 选填 | 有效的联系邮箱，例如 `user@example.com`。未提供时省略。已绑定同品牌登录身份的邮箱不能用于创建另一个客户，返回 `conflict`。 |
| `result.customer` | 必返 | 客户对象，字段见下方。 |
| `result.created` | 必返 | 布尔值。`true` 为新建。外部 ID 已建档时返回原客户及 `false`，注册奖励只发一次。 |

| `customer` 字段 | 类型与含义 |
| --- | --- |
| `customer_id` | UUID 字符串，TokenHub 客户编号。 |
| `external_user_id` | 字符串，经营方绑定的外部 ID。未绑定时为 `null`。 |
| `display_name` | 字符串，客户展示名称。 |
| `email` | 字符串或 `null`。优先返回站内已验证邮箱，其次为建户时填写的联系邮箱。 |
| `email_verified` | 布尔值，此次返回的邮箱是否已完成站内验证。选填的联系邮箱仅供经营方后台检索和联系。 |
| `status` | 字符串。`active` 可用，`stopped` 已停用，`closing` 注销中，`closed` 已注销。 |
| `created_at` | UTC RFC 3339 字符串，账号创建时间。 |

重复创建同一外部 ID 会返回原客户，保留已有邮箱及资料。录入联系邮箱不会触发注册验证、开通登录或找回密码，也不会按邮箱自动合并客户。如果对方已有站内账号，确认其客户编号与归属后使用 `customer.bindExternalId`。

<a id="method-customer-batchcreate"></a>

### `customer.batchCreate` 批量创建客户

一次导入 1–100 个客户，整个批次使用一个 `Idempotency-Key` 请求头。各项独立处理，按输入顺序返回。以下示例中，`U1001` 已建档，第二项因邮箱已绑定同品牌的登录身份而失败。

**请求**

```json
{
  "method": "customer.batchCreate",
  "params": {
    "items": [
      {"external_user_id": "U1001", "display_name": "示例客户", "email": "user@example.com"},
      {"external_user_id": "U1002", "email": "existing-login@example.com"}
    ]
  }
}
```

**成功响应**

```json
{
  "request_id": "00000000-0000-4000-8000-000000000903",
  "result": {
    "items": [
      {
        "index": 0,
        "result": {
          "customer": {
            "customer_id": "00000000-0000-4000-8000-000000000101",
            "external_user_id": "U1001",
            "display_name": "示例客户",
            "email": "user@example.com",
            "email_verified": false,
            "status": "active",
            "created_at": "2026-12-04T07:55:00Z"
          },
          "created": false
        }
      },
      {
        "index": 1,
        "error": {
          "code": "conflict",
          "message": "联系邮箱与已有登录身份冲突，请核对客户编号后绑定",
          "retryable": false
        }
      }
    ]
  }
}
```

**字段说明**

| 字段 | 要求 | 类型与含义 |
| --- | --- | --- |
| `params.items` | 必填 | 1–100 个对象的数组。每项必填 `external_user_id`（字符串，1–128 字符），选填 `display_name`（字符串，1–128 字符，默认使用外部 ID）和联系邮箱 `email`（有效邮箱字符串）。校验规则同 `customer.create`。 |
| `result.items` | 必返 | 对象数组。每项含 `index`（整数，从 0 开始），以及 `result` 或 `error`。 |
| `result.items[].result` | 单项成功时返回 | 对象，含 `customer`（客户对象）和 `created`（布尔值），与 `customer.create` 的 `result` 相同。 |
| `result.items[].error` | 单项失败时返回 | 对象，含 `code`（错误码字符串）、`message`（说明字符串）、`retryable`（是否可退避重试，布尔值）及可选 `details`（对象）。共用外层 `request_id`。 |

批次格式有效时返回 HTTP 200，请逐项检查结果。整批格式错误或数量超限时返回 HTTP 400。使用原幂等键和原参数重试会返回原批次结果。修正失败项后，用新幂等键单独提交新批次。

<a id="method-customer-get"></a>

### `customer.get` 查询客户

按 TokenHub 客户编号或外部 ID 查询一位直属客户。此方法只读，省略 `Idempotency-Key`。

**请求**

```json
{
  "method": "customer.get",
  "params": {"customer_id": "00000000-0000-4000-8000-000000000101"}
}
```

**成功响应**

```json
{
  "request_id": "00000000-0000-4000-8000-000000000904",
  "result": {
    "customer": {
      "customer_id": "00000000-0000-4000-8000-000000000101",
      "external_user_id": "U1001",
      "display_name": "示例客户",
      "email": "user@example.com",
      "email_verified": false,
      "status": "active",
      "created_at": "2026-12-04T07:55:00Z"
    }
  }
}
```

**字段说明**

| 字段 | 要求 | 类型与含义 |
| --- | --- | --- |
| `params.customer_id` | 二选一 | UUID 字符串，TokenHub 客户编号。 |
| `params.external_user_id` | 二选一 | 字符串，经营方内唯一的外部 ID，区分大小写，1–128 字符。 |
| `result.customer` | 必返 | 客户对象，字段见 [customer.create](#method-customer-create)。未绑定外部 ID 时，`external_user_id` 为 `null`。 |

客户不存在或不归本经营方管理时，返回 `not_found`。

<a id="method-customer-bindexternalid"></a>

### `customer.bindExternalId` 绑定已有客户

将已有的直属客户与外部 ID 一对一关联。请求须发送 `Idempotency-Key` 请求头。下例将一位已在站内注册的客户绑定到 `U1002`。

**请求**

```json
{
  "method": "customer.bindExternalId",
  "params": {
    "customer_id": "00000000-0000-4000-8000-000000000102",
    "external_user_id": "U1002"
  }
}
```

**成功响应**

```json
{
  "request_id": "00000000-0000-4000-8000-000000000905",
  "result": {
    "customer": {
      "customer_id": "00000000-0000-4000-8000-000000000102",
      "external_user_id": "U1002",
      "display_name": "示例站内客户",
      "email": "member@example.com",
      "email_verified": true,
      "status": "active",
      "created_at": "2026-12-01T09:30:00Z"
    }
  }
}
```

**字段说明**

| 字段 | 要求 | 类型与含义 |
| --- | --- | --- |
| `params.customer_id` | 必填 | UUID 字符串，已存在的 TokenHub 客户编号。 |
| `params.external_user_id` | 必填 | 字符串，待绑定的外部 ID，经营方内唯一，区分大小写，1–128 字符。 |
| `result.customer` | 必返 | 绑定后的客户对象，字段见 [customer.create](#method-customer-create)，`created_at` 仍为账号创建时间。 |

已绑定同一对 ID 时，再次提交也会成功。任一 ID 已绑定其他对象时，返回 `conflict`。客户不存在或不归本经营方管理时，返回 `not_found`。

## 模型 Key

启停或轮换可直接提交客户标识和 `key_id`，并携带 `Idempotency-Key` 请求头，无需预先查询。返回的 `version` 为只读。

同一把 Key 的不同命令按实际提交顺序生效。每个幂等命令只执行一次，迟到的重试也只返回原操作快照，后续命令已提交的状态和密钥继续有效。

每把模型 Key 固定使用一个模型池。同名模型只会在这把 Key 的池中解析。管理 API 只管理渠道约定池内的 Key，白名单只能进一步缩小可用范围。

<a id="method-key-create"></a>

### `key.create` 创建模型 Key

为 `active` 客户自动签发或迁入一把模型 Key，必须在请求头提供 UUID 格式的 `Idempotency-Key`。

**请求**

```json
{
  "method": "key.create",
  "params": {
    "customer_id": "00000000-0000-4000-8000-000000000101",
    "name": "应用服务"
  }
}
```

**成功响应**

```json
{
  "request_id": "00000000-0000-4000-8000-000000000906",
  "result": {
    "key": {
      "id": "00000000-0000-4000-8000-000000000301",
      "name": "应用服务", "status": "active",
      "model_ids": null,
      "budget": {
        "limit_atg": null, "period": "lifetime", "timezone": "UTC",
        "spent_atg": "0", "held_atg": "0", "overage_atg": "0",
        "window_start": "2026-12-04T08:00:00Z", "window_end": null
      },
      "rate_limit_rpm": null, "concurrency_limit": null,
      "version": 1, "created_at": "2026-12-04T08:00:00Z"
    },
    "secret": "th_000000000000000000000000000000000000000000000000"
  }
}
```

**字段说明**

| 位置 | 字段 | 要求与含义 |
| --- | --- | --- |
| `params` | `customer_id` 或 `external_user_id` | 必填其一。前者为客户 UUID，后者在经营方内唯一，区分大小写，长度 1–128 字符。 |
| `params` | `name` | 必填，非空字符串，最多 100 个 UTF-8 字节。 |
| `params` | `secret` | 选填字符串。省略则自动签发。迁入时传原值，须为 24–256 字节可见 ASCII（`0x21`–`0x7E`）。 |
| `params` | `model_ids` | 选填，不重复的公开模型 ID 字符串数组。省略或 `null` 无附加限制，`[]` 禁止调用所有模型。 |
| `params` | `budget` | 选填对象，以下三项均可省略。 |
| `params.budget` | `limit_atg` | 非负 ATG 十进制字符串。省略或 `null` 按账号可用额度，`"0"` 禁止需要正数预占的请求。 |
| `params.budget` | `period` | `lifetime`（默认）、`month`、`quarter` 或 `year`。后三项按指定时区划分自然周期。 |
| `params.budget` | `timezone` | IANA 时区，默认 `UTC`。 |
| `params` | `rate_limit_rpm` | 选填正整数，限制过去 60 秒内已受理请求数。省略或 `null` 时无此 Key 级限制。 |
| `params` | `concurrency_limit` | 选填正整数，限制同时未结束的请求数。省略或 `null` 时无此 Key 级限制。 |
| `result` | `key` | 创建的 [Key 对象](#key-fields)。 |
| `result` | `secret` | 自动签发的首次成功响应返回完整密钥。导入或已成功操作的幂等重试返回 `null`。当前密钥可通过 `key.list` 读取。 |

<a id="key-fields"></a>

#### Key 对象字段

| 字段 | 含义 |
| --- | --- |
| `id` | 模型 Key UUID。后续启停和轮换时作为 `key_id` 提交。 |
| `name` | 展示名称。 |
| `status` | `active` 已启用，`disabled` 已停用。 |
| `model_ids` | 公开模型 ID 白名单。`null` 无附加限制，`[]` 禁止调用所有模型。 |
| `budget` | 该 Key 的 [预算对象](#budget-fields)。同一客户的模型 Key 共用账号余额。 |
| `rate_limit_rpm`、`concurrency_limit` | Key 的频率和并发上限，`null` 表示无对应 Key 级限制。 |
| `version` | 只读正整数，创建时为 1，实际启停状态变化或轮换后加 1。 |
| `created_at` | Key 创建时间，UTC RFC 3339 字符串。 |

<a id="budget-fields"></a>

#### 预算对象字段

| 字段 | 含义 |
| --- | --- |
| `limit_atg`、`period`、`timezone` | ATG 上限、预算周期和时区。上限为十进制字符串或 `null`，周期和时区取创建时的配置。 |
| `spent_atg`、`held_atg`、`overage_atg` | 窗口内已结算、预占及超额 ATG，均为十进制字符串。 |
| `window_start`、`window_end` | 窗口起止时间，使用 UTC RFC 3339。`lifetime` 从创建时累计，`window_end` 为 `null`。 |

旧版 `thk_` 加 48 位十六进制的 Key 可按原值迁入，成功后原值继续用于模型调用。传入管理 Key 或格式非法时返回 `invalid_key_format`，密钥已被占用时返回 `key_conflict`。

示例密钥为格式示意。自动签发遇到 HTTP 502 或超时时，按[恢复自动签发或轮换](#secret-recovery)读取当前密钥。

<a id="method-key-list"></a>

### `key.list` 列出模型 Key

分页列出所选直属客户全部未删除的模型 Key，包括启用、停用及导入的 Key。按 `created_at`、`id` 依次倒序，无需 `Idempotency-Key` 请求头。

本方法供经营方后端使用，响应默认含各把 Key 的当前完整密钥。请勿将密钥明文写入日志或共享缓存。客户可在自己的安全凭据存储中保存模型 Key。

**请求**

```json
{
  "method": "key.list",
  "params": {
    "customer_id": "00000000-0000-4000-8000-000000000101",
    "limit": 10
  }
}
```

**成功响应**

```json
{
  "request_id": "00000000-0000-4000-8000-000000000907",
  "result": {
    "items": [
      {
        "id": "00000000-0000-4000-8000-000000000301",
        "name": "应用服务", "status": "active",
        "secret": "th_000000000000000000000000000000000000000000000000",
        "model_ids": null,
        "budget": {
          "limit_atg": null, "period": "lifetime", "timezone": "UTC",
          "spent_atg": "0", "held_atg": "0", "overage_atg": "0",
          "window_start": "2026-12-04T08:00:00Z", "window_end": null
        },
        "rate_limit_rpm": null, "concurrency_limit": null,
        "version": 1, "created_at": "2026-12-04T08:00:00Z"
      }
    ],
    "next_cursor": null
  }
}
```

**字段说明**

| 位置 | 字段 | 要求与含义 |
| --- | --- | --- |
| `params` | `customer_id` 或 `external_user_id` | 必填其一。客户 UUID 或本经营方内的外部用户 ID。 |
| `params` | `limit` | 选填整数，1–100，默认 50。 |
| `params` | `cursor` | 选填字符串，首页省略，翻页时取上一页的 `next_cursor`，其余查询参数保持一致。 |
| `result` | `items` | [Key 对象](#key-fields)数组，每项额外含 `secret`。空列表为 `[]`。 |
| `result.items[]` | `secret` | 字符串或 `null`。返回查询时的当前完整密钥，停用和导入的 Key 也适用。仅保留散列、无法取回原值的历史 Key 返回 `null`。 |
| `result` | `next_cursor` | 下一页游标，末页为 `null`。 |

<a id="method-key-disable"></a>

### `key.disable` 停用模型 Key

停用一把模型 Key 并立即停止受理该密钥的新请求，必须在请求头提供 UUID 格式的 `Idempotency-Key`。

**请求**

```json
{
  "method": "key.disable",
  "params": {
    "customer_id": "00000000-0000-4000-8000-000000000101",
    "key_id": "00000000-0000-4000-8000-000000000301"
  }
}
```

**成功响应**

```json
{
  "request_id": "00000000-0000-4000-8000-000000000908",
  "result": {
    "key": {
      "id": "00000000-0000-4000-8000-000000000301",
      "name": "应用服务", "status": "disabled",
      "model_ids": null,
      "budget": {
        "limit_atg": null, "period": "lifetime", "timezone": "UTC",
        "spent_atg": "0", "held_atg": "0", "overage_atg": "0",
        "window_start": "2026-12-04T08:00:00Z", "window_end": null
      },
      "rate_limit_rpm": null, "concurrency_limit": null,
      "version": 2, "created_at": "2026-12-04T08:00:00Z"
    }
  }
}
```

**字段说明**

| 位置 | 字段 | 要求与含义 |
| --- | --- | --- |
| `params` | `customer_id` 或 `external_user_id` | 必填其一。客户 UUID 或本经营方内的外部用户 ID。 |
| `params` | `key_id` | 必填，模型 Key 的 UUID，取 Key 对象的 `id`。 |
| `result` | `key` | 停用后的 [Key 对象](#key-fields)，`status` 为 `disabled`。实际停用时 `version` 加 1。 |

执行时如果 Key 已停用，直接返回当时的 Key。已受理的请求照常处理和结算。

<a id="method-key-enable"></a>

### `key.enable` 启用模型 Key

恢复一把已停用的模型 Key，必须在请求头提供 UUID 格式的 `Idempotency-Key`。

**请求**

```json
{
  "method": "key.enable",
  "params": {
    "customer_id": "00000000-0000-4000-8000-000000000101",
    "key_id": "00000000-0000-4000-8000-000000000301"
  }
}
```

**成功响应**

```json
{
  "request_id": "00000000-0000-4000-8000-000000000909",
  "result": {
    "key": {
      "id": "00000000-0000-4000-8000-000000000301",
      "name": "应用服务", "status": "active",
      "model_ids": null,
      "budget": {
        "limit_atg": null, "period": "lifetime", "timezone": "UTC",
        "spent_atg": "0", "held_atg": "0", "overage_atg": "0",
        "window_start": "2026-12-04T08:00:00Z", "window_end": null
      },
      "rate_limit_rpm": null, "concurrency_limit": null,
      "version": 3, "created_at": "2026-12-04T08:00:00Z"
    }
  }
}
```

**字段说明**

| 位置 | 字段 | 要求与含义 |
| --- | --- | --- |
| `params` | `customer_id` 或 `external_user_id` | 必填其一。客户 UUID 或本经营方内的外部用户 ID。 |
| `params` | `key_id` | 必填，模型 Key 的 UUID，取 Key 对象的 `id`。 |
| `result` | `key` | 启用后的 [Key 对象](#key-fields)，`status` 为 `active`。实际启用时 `version` 加 1。 |

执行时如果 Key 已启用，直接返回当时的 Key。启用后可使用该 Key 的当前密钥，模型调用仍按当前账号余额和 Key 限制检查。

<a id="method-key-rotate"></a>

### `key.rotate` 轮换模型 Key

为已启用或已停用的模型 Key 签发新密钥，必须在请求头提供 UUID 格式的 `Idempotency-Key`。

**请求**

```json
{
  "method": "key.rotate",
  "params": {
    "customer_id": "00000000-0000-4000-8000-000000000101",
    "key_id": "00000000-0000-4000-8000-000000000301"
  }
}
```

**成功响应**

```json
{
  "request_id": "00000000-0000-4000-8000-000000000910",
  "result": {
    "key": {
      "id": "00000000-0000-4000-8000-000000000301",
      "name": "应用服务", "status": "active",
      "model_ids": null,
      "budget": {
        "limit_atg": null, "period": "lifetime", "timezone": "UTC",
        "spent_atg": "0", "held_atg": "0", "overage_atg": "0",
        "window_start": "2026-12-04T08:00:00Z", "window_end": null
      },
      "rate_limit_rpm": null, "concurrency_limit": null,
      "version": 4, "created_at": "2026-12-04T08:00:00Z"
    },
    "secret": "th_111111111111111111111111111111111111111111111111"
  }
}
```

**字段说明**

| 位置 | 字段 | 要求与含义 |
| --- | --- | --- |
| `params` | `customer_id` 或 `external_user_id` | 必填其一。客户 UUID 或本经营方内的外部用户 ID。 |
| `params` | `key_id` | 必填，模型 Key 的 UUID，取 Key 对象的 `id`。 |
| `result` | `key` | 轮换后的 [Key 对象](#key-fields)。`version` 加 1，保留 Key ID、状态、预算和历史。 |
| `result` | `secret` | 首次成功响应返回完整新密钥，原操作成功后的幂等重试返回 `null`。当前密钥可通过 `key.list` 读取。 |

轮换成功后旧密钥立即停止受理新请求，已受理请求照常处理和结算。示例中的新密钥为格式示意。

<a id="secret-recovery"></a>

#### 恢复自动签发或轮换

1. 超时、收到 HTTP 502 或响应丢失后，使用原 `Idempotency-Key` 和相同方法及参数重试，从 `result.key.id` 获得 Key ID。若原操作已成功，重试返回原操作快照，`result.secret` 为 `null`。
2. 对同一客户调用 [key.list](#method-key-list)，必要时翻页，按该 `id` 找到对应项。原写入快照只用于定位 Key，当前密钥和状态以最新查询返回的 `secret` 和 `status` 为准。
3. 列表中 `secret` 有值时直接取用，无需轮换。若历史 Key 仅保留散列，确需使用且手头没有原密钥时才轮换。

## 外部 ATG 钱包

外部钱包只显示通过管理 API 发放的 ATG。站内购买、奖励、定向赠送和服务补偿计入普通余额。两类 ATG 都永久有效。经营方无需上报外部收款金额，可按 `transaction_id` 与自己的业务对账。

调用 `wallet.credit` 发放多少 ATG，就扣减多少本方可售库存。调用 `wallet.debit` 只收回尚未使用且未预占的外部余额，并将相同数量归还本方库存。外部发放不计入站内收款、KOL 有偿购买进度或佣金。

推理优先使用外部余额，不足部分使用普通余额。模型扣费不再扣减经营方库存。模型 Key 查询整户可用及本 Key 可用时，会计入两类余额。

<a id="method-wallet-getbalance"></a>

### `wallet.getBalance` 查询外部 ATG 余额

查询客户外部子池的账面余额、在途预占和可用余额。扣减前可据此显示当前可扣额度。

**请求**

```json
{
  "method": "wallet.getBalance",
  "params": {
    "customer_id": "00000000-0000-4000-8000-000000000101"
  }
}
```

**成功响应**

```json
{
  "request_id": "00000000-0000-4000-8000-000000000911",
  "result": {
    "customer_id": "00000000-0000-4000-8000-000000000101",
    "balance_atg": "22.75",
    "held_atg": "0",
    "available_atg": "22.75"
  }
}
```

**字段说明**

| 位置 | 字段 | 类型与含义 |
| --- | --- | --- |
| `params` | `customer_id` 或 `external_user_id` | 恰填一个。`customer_id` 为 TokenHub 客户 UUID。`external_user_id` 为经营方绑定的外部用户编号，字符串，1–128 字符。 |
| `result` | `customer_id` | UUID 字符串。TokenHub 客户编号。 |
| `result` | `balance_atg` | ATG 字符串。外部子池账面余额，含在途预占。 |
| `result` | `held_atg` | ATG 字符串。在途模型请求已预占的外部额度。 |
| `result` | `available_atg` | ATG 字符串。当前可扣额度，等于 `balance_atg` 减去 `held_atg`。 |

<a id="method-wallet-credit"></a>

### `wallet.credit` 发放外部 ATG

确认外部订单后，按 ATG 数量给客户发放。经营方的管理 API 已开通且允许该业务时，即使网页零售暂停，仍可发放。每笔发放都要有足够的可售库存。

**请求**

```json
{
  "method": "wallet.credit",
  "params": {
    "customer_id": "00000000-0000-4000-8000-000000000101",
    "transaction_id": "topup-20261204-001",
    "amount_atg": "25.5"
  }
}
```

**成功响应**

```json
{
  "request_id": "00000000-0000-4000-8000-000000000912",
  "result": {
    "entry_id": "00000000-0000-4000-8000-000000000201",
    "customer_id": "00000000-0000-4000-8000-000000000101",
    "transaction_id": "topup-20261204-001",
    "type": "credit",
    "source": "partner_api",
    "amount_atg": "25.5",
    "reason": "经营方管理 API 发放",
    "model_request_id": null,
    "created_at": "2026-12-04T08:05:00Z",
    "after": {
      "balance_atg": "25.5",
      "held_atg": "0",
      "available_atg": "25.5"
    }
  }
}
```

**字段说明**

| `params` 字段 | 类型与含义 |
| --- | --- |
| `customer_id` 或 `external_user_id` | 恰填一个。`customer_id` 为 TokenHub 客户 UUID。`external_user_id` 为经营方绑定的外部用户编号，字符串，1–128 字符。 |
| `transaction_id` | 必填字符串，1–128 字符。同一经营方内跨客户、跨发放和扣减永久唯一。 |
| `amount_atg` | 必填 ATG 字符串，大于零。整数最多 20 位，小数最多 18 位。 |

<a id="wallet-entry-fields"></a>

#### 钱包分录字段

成功响应的 `result` 是一条钱包分录。

| 分录字段 | 类型与含义 |
| --- | --- |
| `entry_id`、`customer_id` | UUID 字符串。分别为 TokenHub 分录编号和客户编号。 |
| `transaction_id` | 字符串或 `null`。经营方对账用的业务编号，模型扣费或更正时为 `null`。 |
| `type` | 字符串。取值为 `credit` 发放、`debit` 扣减、`model_usage` 模型扣费、`correction` 模型扣费更正。 |
| `source` | 只读字符串。`credit` 和 `debit` 为 `partner_api`，`model_usage` 和 `correction` 为 `model_settlement`。 |
| `reason` | 系统生成的只读展示文案，字符串或 `null`。API 发放为「经营方管理 API 发放」，扣减为「经营方管理 API 扣减」，模型扣费或更正为 `null`。程序按 `source` 与 `type` 判断。 |
| `amount_atg` | ATG 字符串。外部 ATG 的有符号变动额，`credit` 为正，`debit` 和 `model_usage` 为负，`correction` 按实际增减取正或负。正数省略加号。 |
| `model_request_id` | UUID 字符串或 `null`。模型扣费或更正对应的调用编号，经营方发放或扣减时为 `null`。 |
| `created_at` | UTC RFC 3339 字符串。分录入账时间。 |
| `after` | 对象。该笔分录入账后的快照，包含 `balance_atg`、`held_atg` 和 `available_atg` 三个 ATG 字符串。 |

可售额度不足时，整笔未入账，返回 HTTP 409 `insufficient_sales_capacity`。补足后用原交易号和原参数重试。并发请求也按整笔处理。

发放和扣减都通过 `transaction_id` 去重，无需另传 `Idempotency-Key`。用原方法和原参数重试已成功的操作，会返回原分录和该笔入账时的 `after`。已成功的交易号改用于其他操作或参数时返回 HTTP 409 `idempotency_conflict`。

<a id="method-wallet-debit"></a>

### `wallet.debit` 扣减外部 ATG

外部订单额度需要收回时，用此方法从本经营方客户的外部 ATG 可用额度中整笔扣减。

**请求**

```json
{
  "method": "wallet.debit",
  "params": {
    "customer_id": "00000000-0000-4000-8000-000000000101",
    "transaction_id": "debit-20261204-001",
    "amount_atg": "2"
  }
}
```

**成功响应**

```json
{
  "request_id": "00000000-0000-4000-8000-000000000913",
  "result": {
    "entry_id": "00000000-0000-4000-8000-000000000202",
    "customer_id": "00000000-0000-4000-8000-000000000101",
    "transaction_id": "debit-20261204-001",
    "type": "debit",
    "source": "partner_api",
    "amount_atg": "-2",
    "reason": "经营方管理 API 扣减",
    "model_request_id": null,
    "created_at": "2026-12-04T08:06:00Z",
    "after": {
      "balance_atg": "23.5",
      "held_atg": "0",
      "available_atg": "23.5"
    }
  }
}
```

**字段说明**

| 位置 | 字段 | 类型与含义 |
| --- | --- | --- |
| `params` | `customer_id` 或 `external_user_id` | 恰填一个。`customer_id` 为 TokenHub 客户 UUID。`external_user_id` 为经营方绑定的外部用户编号，字符串，1–128 字符。 |
| `params` | `transaction_id` | 必填字符串，1–128 字符。与发放共用同一经营方的永久唯一编号。 |
| `params` | `amount_atg` | 必填 ATG 字符串，大于零。按通用 ATG 精度填写。 |
| `result` | 分录对象 | `type` 为 `debit`，`amount_atg` 为负数，`after` 为本次扣减入账后的快照。见 [钱包分录字段](#wallet-entry-fields)。 |

扣减只使用未预占的外部 ATG。可用额不足时整笔未扣，返回 HTTP 409 `insufficient_external_atg`。其中 `error.details.available_atg` 为发生冲突时的可扣额度，补足后用原交易号和原参数重试。

<a id="method-wallet-gettransaction"></a>

### `wallet.getTransaction` 查询单笔钱包分录

需要确认某笔发放或扣减是否入账，或按分录编号定位模型扣费时调用。

**请求**

```json
{
  "method": "wallet.getTransaction",
  "params": {
    "transaction_id": "topup-20261204-001"
  }
}
```

**成功响应**

```json
{
  "request_id": "00000000-0000-4000-8000-000000000914",
  "result": {
    "entry_id": "00000000-0000-4000-8000-000000000201",
    "customer_id": "00000000-0000-4000-8000-000000000101",
    "transaction_id": "topup-20261204-001",
    "type": "credit",
    "source": "partner_api",
    "amount_atg": "25.5",
    "reason": "经营方管理 API 发放",
    "model_request_id": null,
    "created_at": "2026-12-04T08:05:00Z",
    "after": {
      "balance_atg": "25.5",
      "held_atg": "0",
      "available_atg": "25.5"
    }
  }
}
```

**字段说明**

| 位置 | 字段 | 类型与含义 |
| --- | --- | --- |
| `params` | `transaction_id` 或 `entry_id` | 恰填一个。`transaction_id` 是经营方填写的 1–128 字符业务编号。`entry_id` 是 TokenHub 钱包分录 UUID。 |
| `result` | 分录对象 | 返回原分录。可用 `entry_id` 确认入账，用 `after` 读取该笔入账后的余额快照。见 [钱包分录字段](#wallet-entry-fields)。 |

仅查询本经营方外部钱包的分录。查无分录时返回 HTTP 404 `not_found`。写入结果仍未知时，保留并沿用原交易号。

<a id="method-wallet-listtransactions"></a>

### `wallet.listTransactions` 查询外部 ATG 流水

需要按客户和时间段拉取外部 ATG 流水用于对账时调用。

**请求**

```json
{
  "method": "wallet.listTransactions",
  "params": {
    "customer_id": "00000000-0000-4000-8000-000000000101",
    "from": "2026-12-04T08:07:00Z",
    "to": "2026-12-04T08:08:00Z",
    "limit": 50
  }
}
```

**成功响应**

```json
{
  "request_id": "00000000-0000-4000-8000-000000000915",
  "result": {
    "items": [
      {
        "entry_id": "00000000-0000-4000-8000-000000000203",
        "customer_id": "00000000-0000-4000-8000-000000000101",
        "transaction_id": null,
        "type": "model_usage",
        "source": "model_settlement",
        "amount_atg": "-0.75",
        "reason": null,
        "model_request_id": "00000000-0000-4000-8000-000000000401",
        "created_at": "2026-12-04T08:07:03Z",
        "after": {
          "balance_atg": "22.75",
          "held_atg": "0",
          "available_atg": "22.75"
        }
      }
    ],
    "next_cursor": null
  }
}
```

**字段说明**

| 位置 | 字段 | 类型与含义 |
| --- | --- | --- |
| `params` | `customer_id` 或 `external_user_id` | 恰填一个。`customer_id` 为 TokenHub 客户 UUID。`external_user_id` 为经营方绑定的外部用户编号，字符串，1–128 字符。 |
| `params` | `from` | 选填 UTC RFC 3339 字符串。包含此入账时刻，默认取 `to` 前 30 天。 |
| `params` | `to` | 选填 UTC RFC 3339 字符串。截止时刻本身不包含，默认取首次查询时刻。 |
| `params` | `limit` | 选填整数，1–100，默认 50。 |
| `params` | `cursor` | 选填字符串。首页省略，翻页时原样传入上一页的 `next_cursor`。 |
| `result` | `items` | 分录对象数组，空页为 `[]`，按 `created_at`、`entry_id` 依次倒序。见 [钱包分录字段](#wallet-entry-fields)。 |
| `result` | `next_cursor` | 下一页游标字符串，末页为 `null`。 |

每段须满足 `from < to`，最长 31 天。历史流水可分段查询，使用游标翻页时保持其余参数不变。

示例中的模型调用共扣 1.25 ATG。用 `model_request_id` 与用量记录核对时，流水中的 `"-0.75"` 对应外部子池实扣的 0.75 ATG。

## 调用用量

<a id="method-usage-list"></a>

### `usage.list` 查询客户用量和实际扣费

按受理时间查询本方直属客户在约定池内的模型调用，可用 `key_id` 筛选一把 Key。仅返回本方承接的请求，结果按受理时间及调用编号倒序排列。轮换后原 `key_id` 保持不变。

**请求**

```json
{
  "method": "usage.list",
  "params": {
    "customer_id": "00000000-0000-4000-8000-000000000101",
    "key_id": "00000000-0000-4000-8000-000000000301",
    "from": "2026-12-04T08:07:00Z",
    "to": "2026-12-04T08:08:00Z",
    "limit": 50
  }
}
```

**成功响应**

```json
{
  "request_id": "00000000-0000-4000-8000-000000000916",
  "result": {
    "items": [
      {
        "model_request_id": "00000000-0000-4000-8000-000000000401",
        "customer_id": "00000000-0000-4000-8000-000000000101",
        "key_id": "00000000-0000-4000-8000-000000000301",
        "model_id": "demo-dialogue",
        "operation": "chat",
        "status": "completed",
        "accepted_at": "2026-12-04T08:07:00Z",
        "completed_at": "2026-12-04T08:07:03Z",
        "charged_atg": "1.25",
        "corrected_charged_atg": "0",
        "net_charged_atg": "1.25",
        "measurements": [
          {"component": "input", "unit": "token", "quantity": "1024"},
          {"component": "output", "unit": "token", "quantity": "256"}
        ]
      }
    ],
    "next_cursor": null
  }
}
```

**字段说明**

| 请求参数 | 类型 | 必填 | 含义 |
| --- | --- | --- | --- |
| `customer_id` 或 `external_user_id` | string | 二选一 | 指定直属客户。 |
| `key_id` | UUID | 否 | 只查该客户使用这把模型 Key 的请求。 |
| `from`、`to` | UTC 时间 | 否 | 默认查最近一个日历月。可查起点为首次查询时刻按 UTC 向前推一个月，无对应日期时取月末。越界返回 `invalid_params`。 |
| `limit`、`cursor` | integer、string | 否 | 公共分页参数。结果按 `accepted_at`、`model_request_id` 倒序。 |

| `result` 字段 | 类型 | 含义 |
| --- | --- | --- |
| `items`、`next_cursor` | array、string 或 null | 调用记录和下一页游标。无记录时 `items` 是空数组。 |
| `items[].model_request_id` | UUID | 模型调用编号。可与外部钱包流水里的同名字段关联。外层 `request_id` 只标识本次管理查询。 |
| `customer_id`、`key_id`、`model_id` | UUID、UUID、string | 记录所对应的客户、模型 Key、公开模型。以下字段也都位于单条记录内。 |
| `operation` | string | 已记录的调用能力，取值见 `model.list` 的 `capability`。原生协议请求可能记入 `chat` 或 `responses`。 |
| `status` | string | `accepted` 已受理，`executing` 执行中，`submitted` 异步任务已提交，`awaiting_usage` 用量待核实，`completed` 已完成，`failed` 失败，`free` 未收费，`cancelled` 已取消。 |
| `accepted_at`、`completed_at` | 时间、时间或 null | 受理时间、结束时间。尚未结束或缺少结束记录时后者为 `null`。 |
| `charged_atg` | ATG 或 null | 原结算从客户两类余额实际扣收的总额。 |
| `corrected_charged_atg` | ATG 或 null | 已更正退回的累计数量。结算后无更正时为 `"0"`。 |
| `net_charged_atg` | ATG 或 null | 当前净扣费，等于原扣减去已更正退回。 |
| `measurements` | array 或 null | 每项含计量项目 `component`、单位 `unit`、非负十进制数量 `quantity`。单位可为 `token`、`image`、`megapixel`、`character`、`second`。缺少可靠明细时 `measurements` 为 `null`。个别分项数量无法核实时，该项的 `quantity` 为 `null`。 |

尚未结算时，三个扣费字段为 `null`。失败请求也可能产生用量。失败且上游未返回用量时释放预占，已结算的扣费为 `"0"`。上游在失败时返回可确认用量的，按可确认部分收费。核账请按 `model_request_id` 和 `net_charged_atg`，不要根据 HTTP 状态推断费用。

**对账示例。** 上例的总扣费为 1.25 ATG，其中外部子池承担 0.75 ATG。用同一个 `model_request_id` 在 [wallet.listTransactions](#method-wallet-listtransactions) 的响应中可找到 `amount_atg: "-0.75"`。若全部由普通余额支付，外部钱包就没有这笔扣款流水。之后发生的外部钱包更正单列为 `correction`。

## 错误码速查

钱包额度不足时，`retryable` 为 `false`。经营方补足可售额度或客户外部可用余额恢复后，仍可按原业务号和原参数办理。

| HTTP | `error.code` | 客户端处理 |
| --- | --- | --- |
| 400 | `unknown_method`、`invalid_params`、`invalid_cursor` | 核对方法名和字段。游标无效时从首页重新查询。 |
| 400 | `invalid_key_format` | 检查导入密钥的长度、字符和用途。 |
| 401 | `invalid_management_key` | 核对环境、管理 Key 和鉴权头。 |
| 403 | `forbidden` | 核对经营状态与管理权限。 |
| 404 | `not_found` | 对象不存在、流水尚未入账，或对象不在本经营方范围。 |
| 409 | `conflict`、`key_conflict`、`state_conflict` | 分别检查客户 ID 绑定、密钥是否已被占用、对象当前状态是否允许本次操作。 |
| 409 | `idempotency_conflict` | 编号已用于另一笔操作或不同参数。核对原单，确属新操作才换号。 |
| 409 | `insufficient_sales_capacity` | 本方可售 ATG 库存不足，本次未发放。补足后使用原交易号和相同参数重试。 |
| 409 | `insufficient_external_atg` | 外部可用余额不足，本次未扣减。`details.available_atg` 给出当时可扣的数量。 |
| 429、503 | `rate_limited`、`service_unavailable` | 优先等待 `Retry-After` 指定的秒数。没有该响应头时退避重试。写操作沿用原编号。 |
| 500 | `internal_error` | 保留 `request_id`。写入结果未知时，先查原单或以原编号重试。 |
