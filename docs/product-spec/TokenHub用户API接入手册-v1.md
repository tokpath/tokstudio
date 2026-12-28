# TokenHub 用户 API 接入手册

使用品牌模型 Key 查询可用模型和价格、发起推理、查看整户和当前 Key 的可用 ATG，以及核对当前 Key 的用量和扣费。

## 公共调用约定

请将 `TOKENHUB_MODEL_ORIGIN` 设为品牌提供的 HTTPS 模型源站，省略末尾斜杠和 `/v1`。直属渠道使用 `https://inner.tokpath.com`。获准在过渡期继续使用 `https://www.tokpath.com` 的渠道，切换时只需更换源站，保留原 Key 和原请求编号。其他品牌请按本品牌提供的地址接入。

将 `TOKENHUB_MODEL_KEY` 设为有效的模型 Key。目录、余额和用量查询使用 `Authorization: Bearer <模型 Key>`，无需登录或提供管理 Key。推理使用同一把 Key，按目录指定的协议传入。

GET 查询均只读，无请求体，无需幂等键，也不扣 ATG。超时后可原样重试。收到 `retryable: true` 的查询错误时可退避重试。

查询成功返回 HTTP 200。响应头 `X-Request-ID` 可用于排查本次查询。查询错误中的 `error.request_id` 与该响应头一致。客户端按 `error.code` 处理，`message` 供阅读，`retryable` 表示是否适合重试。例如，无效 Key 返回 HTTP 401。

```json
{
  "error": {
    "request_id": "00000000-0000-4000-8000-000000001901",
    "code": "invalid_api_key",
    "message": "API Key 不可用或不属于当前品牌",
    "retryable": false
  }
}
```

时间使用 UTC RFC 3339 字符串。ATG 金额用十进制字符串表示，例如 `"1.25"`。

## 模型目录

只需模型 ID 时用简版，需要调用协议、路径或价格时用详版。

### GET `/v1/models` 简版

列出当前模型 Key 获准使用且在该品牌当前可用的模型。请求不需要查询参数。

```bash
curl -sS -i "$TOKENHUB_MODEL_ORIGIN/v1/models" \
  -H "Authorization: Bearer $TOKENHUB_MODEL_KEY"
```

**成功响应**

```json
{
  "object": "list",
  "data": [
    {"id": "demo-dialogue", "object": "model", "owned_by": "示例品牌"},
    {"id": "demo-video", "object": "model", "owned_by": "示例品牌"}
  ]
}
```

| 字段 | 含义 |
| --- | --- |
| `object` | 固定为 `"list"`。 |
| `data` | 模型对象数组。无可用模型时为 `[]`。 |
| `data[].id` | 公开模型 ID，可填入模型调用请求的 `model`。 |
| `data[].object` | 固定为 `"model"`。 |
| `data[].owned_by` | 当前品牌的名称。 |

列表一次返回，不分页，字段限于上表。推理请求仍会单独检查余额、Key 预算、限频和并发等准入条件。

每把模型 Key 绑定一个模型池。同名模型只会匹配该池中的模型。空列表表示当前 Key 暂无可用模型，不能据此判断账户余额。请用 `/v1/balance` 查可用额度。

### GET `/v1/models?view=detail` 详版

详情按当前品牌、经营方开放范围、所绑模型池和 Key 白名单筛选，返回支持的调用入口和生效中的模型服务价。

```bash
curl -sS -i -G "$TOKENHUB_MODEL_ORIGIN/v1/models" \
  -H "Authorization: Bearer $TOKENHUB_MODEL_KEY" \
  --data-urlencode 'view=detail' \
  --data-urlencode 'limit=1'
```

| 查询参数 | 要求与含义 |
| --- | --- |
| `view` | 请求详版时填 `detail`。省略时返回简版。 |
| `limit` | 详版选填整数，1–100，默认 50。按公开模型 `id` 升序返回。 |
| `cursor` | 详版选填字符串，首页省略。翻页时保留 `view=detail` 与原来的 `limit`，将上一页的 `next_cursor` 原样传入并做 URL 编码。 |

**成功响应**

示例中的模型、价格与游标均用于说明格式。

```json
{
  "object": "list",
  "data": [
    {
      "id": "demo-dialogue",
      "object": "model",
      "owned_by": "示例品牌",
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
      ],
      "prices": [
        {"component": "input", "label": "输入 Token", "amount_atg": "500", "per": "1000000", "unit": "token",
         "context_tiers": [{"above_input_tokens": 200000, "amount_atg": "800"}]},
        {"component": "output", "amount_atg": "3000", "per": "1000000", "unit": "token"}
      ]
    }
  ],
  "as_of": "2026-12-04T08:10:00Z",
  "next_cursor": "example-next-page-cursor"
}
```

| 字段 | 含义 |
| --- | --- |
| `object`、`data` | `"list"` 和本页模型数组。无模型时 `data` 为 `[]`。 |
| `data[].id`、`object`、`owned_by` | 公开模型 ID、固定值 `"model"` 和品牌名称，含义同简版。 |
| `data[].name` | 模型展示名称。调用时使用 `id`。 |
| `data[].capabilities` | 当前可用的调用入口数组，多个入口可对应同一模型。 |
| `data[].prices` | 截至 `as_of` 已生效的模型服务价分项。 |
| `as_of`、`next_cursor` | 本页目录的 UTC 判定时间和下一页游标。末页游标为 `null`。 |

#### 调用入口 `capabilities[]`

| 字段 | 含义 |
| --- | --- |
| `capability` | 调用能力，如 `chat` 或 `image_generation`。 |
| `protocol` | 请求体和响应采用的协议，取值为 `openai`、`anthropic`、`gemini` 或 `elevenlabs`。 |
| `method`、`path` | HTTP 方法和含版本的路径。将路径拼到品牌模型源站。`{model}` 填公开模型 `id`，`{voice_id}` 填音色 ID，替换时按路径段做 URL 编码。 |
| `transports` | 该入口支持的方式。`sync` 为普通响应，`sse` 为 HTTP 流式，`ws` 为 WebSocket，`async` 为异步任务，`batch` 为批量任务。 |
| `auth_header`、`auth_scheme` | 鉴权头及其值的格式。`bearer` 传 `Bearer <模型 Key>`，`raw` 传模型 Key 原值。 |
| `headers`、`query` | 随请求发送的固定协议头和查询参数，无固定值时为 `{}`。按协议提交 JSON 或文件表单，查询值做 URL 编码。 |

调用时选择该模型实际列出的协议和传输方式。`sse` 入口按协议设置流式选项，例如 Chat 请求传 `"stream": true`，Gemini 使用目录中的流式路径及 `alt=sse`。`ws` 入口改用 `wss` 连接，Responses 使用 `response.create` 事件。`async` 或 `batch` 提交后，按返回的 `Location` 或任务 ID 查询进度和结果。

| 能力 | 请求体与入口速查 |
| --- | --- |
| `chat`、`responses` | OpenAI 兼容请求在 JSON 的 `model` 填公开 ID，Chat 用 `messages`，Responses 用 `input`。Gemini 原生文本入口如 `/v1beta/models/{model}:generateContent`，在路径填公开 ID，JSON 传 `contents`，使用 `x-goog-api-key`。 |
| `messages` | Anthropic Messages 的 JSON 使用 `model`、`messages` 和 `max_tokens`，按目录发送 `x-api-key` 和 `anthropic-version`。 |
| `embedding` | 在 JSON 中传 `model` 和要生成向量的 `input`。 |
| `image_generation`、`image_edit` | OpenAI 兼容入口生成时传 `model` 和 `prompt`，编辑时按所选入口提交原图，例如表单中的 `image`。Gemini 原生入口使用 `contents`，示例见下文。 |
| `speech`、`transcription` | OpenAI 兼容合成传 `model`、`input`、`voice`。ElevenLabs 合成使用 `/v1/text-to-speech/{voice_id}`，在 `xi-api-key` 传模型 Key 原值，JSON 传公开 `model_id` 和 `text`，响应为 MP3。语音转写用表单上传 `file` 并填 `model`。 |
| `video_generation` | 提交 `model` 和 `prompt`，按入口要求补充参数。收到任务 ID 时可按对应视频入口查询。 |

#### 模型服务价 `prices[]`

| 字段 | 含义 |
| --- | --- |
| `component`、`label` | 计费分项标识和可省略的展示名称，例如 `input` 和「输入 Token」。 |
| `amount_atg`、`per`、`unit` | 每 `per` 个 `unit` 的价格为 `amount_atg` ATG。金额和计量数量均为十进制字符串，`unit` 为计量单位。 |
| `context_tiers[]` | 可选。输入总 Token 数严格大于 `above_input_tokens` 时，整笔请求的该分项使用档内的 `amount_atg`。同时超过多个门槛时取最高档，单位和计量数量与基础价相同。 |
| `workday_windows[]` | 可选。UTC+8 周一至周五按受理时刻匹配 `start` 至 `end`（含开始、不含结束），不随节假日调休调整。匹配时该分项使用对应 `amount_atg`，其余时间使用基础价。若提供 `multiplier`，无需再乘。 |

同一分项不会同时按时段和上下文分档。单次请求从受理到完成使用同一价格，跨时段返回的流式结果也一样。

例如，上例输入恰好 200,000 Token 时，全部输入按每百万 500 ATG 计费。输入达到 200,001 Token 时，全部输入按每百万 800 ATG 计费。输出单价保持每百万 3,000 ATG。

示例服务价按每 1,000,000 token 计，输入 500 ATG、输出 3,000 ATG。若[用量示例](#user-api-usage)中的对话调用结算时同一价格有效，且只计这两个分项，1,000 输入 token 和 250 输出 token 分别计 0.50 和 0.75 ATG，原扣合计 1.25 ATG。实际用量、扣费和更正可按调用记录核对。

分项可按不同单位结算。例如图片按 `image` 标价时，分别按实际输入张数和成功交付的输出张数计费。文本另按适用的 Token 单价计算。查看 `component`、`per` 和 `unit` 确认具体计量方式。

## 发起模型调用

从目录或品牌接入信息选择支持同步响应的公开模型 ID，将它分别设为 `TOKENHUB_CHAT_MODEL_ID` 或 `TOKENHUB_MESSAGES_MODEL_ID`。同一模型提供两个入口时可使用同一个 ID。下列命令用 Python 3 生成幂等 UUID 并编码模型 ID，执行推理会按实际用量计费。

每次新推理使用新的 `Idempotency-Key`。超时或断线后，只重发下面对应的 curl 命令和请求体，保留原模型 Key、请求路径和幂等编号。服务端用原编号识别同一次调用。修改请求内容时请使用新编号。

### OpenAI 兼容 Chat

```bash
CHAT_IDEMPOTENCY_KEY="$(python3 -c 'import uuid; print(uuid.uuid4())')"
CHAT_MODEL_JSON="$(python3 -c 'import json, sys; print(json.dumps(sys.argv[1]))' "$TOKENHUB_CHAT_MODEL_ID")"
curl -sS -i "$TOKENHUB_MODEL_ORIGIN/v1/chat/completions" \
  -H "Authorization: Bearer $TOKENHUB_MODEL_KEY" \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: $CHAT_IDEMPOTENCY_KEY" \
  --data-binary @- <<JSON
{
  "model": $CHAT_MODEL_JSON,
  "messages": [{"role": "user", "content": "请用一句话介绍杭州。"}],
  "max_completion_tokens": 64
}
JSON
```

成功时，普通文本回复在 `choices[0].message.content`。

若模型支持工具调用，可在上面的 JSON 中增加 `tools`。没有必填参数的函数可以使用空数组。

```json
{
  "tools": [{
    "type": "function",
    "function": {
      "name": "current_time",
      "description": "查询当前 UTC 时间",
      "parameters": {"type":"object","properties":{},"required":[]}
    }
  }]
}
```

收到 `choices[0].message.tool_calls` 后，应用核对函数名称和参数，执行允许的操作。将原助手消息连同 `tool_calls` 加入 `messages`，随后为每次调用追加一条 `role` 为 `tool` 的消息，`tool_call_id` 填对应的 `id`，`content` 填字符串结果。携带完整历史发起下一轮推理，使用新幂等编号。每轮推理分别记录用量。

### Anthropic 原生 Messages

```bash
MESSAGES_IDEMPOTENCY_KEY="$(python3 -c 'import uuid; print(uuid.uuid4())')"
MESSAGES_MODEL_JSON="$(python3 -c 'import json, sys; print(json.dumps(sys.argv[1]))' "$TOKENHUB_MESSAGES_MODEL_ID")"
curl -sS -i "$TOKENHUB_MODEL_ORIGIN/v1/messages" \
  -H "x-api-key: $TOKENHUB_MODEL_KEY" \
  -H 'anthropic-version: 2023-06-01' \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: $MESSAGES_IDEMPOTENCY_KEY" \
  --data-binary @- <<JSON
{
  "model": $MESSAGES_MODEL_JSON,
  "messages": [{"role": "user", "content": "请用一句话介绍杭州。"}],
  "max_tokens": 64
}
JSON
```

成功时，从 `content[]` 中读取 `type` 为 `text` 的块的 `text` 字段。推理错误按对应协议解析。

### Gemini 原生图片生成和编辑

从详版目录选取 `protocol=gemini`、`capability=image_generation` 并支持 `sync` 的模型，将公开 ID 设为 `TOKENHUB_GEMINI_IMAGE_ID`。同一 `generateContent` 地址也用于文本和图片编辑，不能仅看路径判断模型是否能出图。

```bash
GEMINI_REQUEST_ID="$(python3 -c 'import uuid; print(uuid.uuid4())')"
GEMINI_MODEL_PATH="$(python3 -c 'from urllib.parse import quote; import sys; print(quote(sys.argv[1],safe=""))' "$TOKENHUB_GEMINI_IMAGE_ID")"
curl -sS "$TOKENHUB_MODEL_ORIGIN/v1beta/models/${GEMINI_MODEL_PATH}:generateContent" \
  -H "x-goog-api-key: $TOKENHUB_MODEL_KEY" \
  -H "Idempotency-Key: $GEMINI_REQUEST_ID" \
  -H 'Content-Type: application/json' \
  --data-binary '{"contents":[{"role":"user","parts":[{"text":"画一只窗边的小猫"}]}],"generationConfig":{"responseModalities":["TEXT","IMAGE"]}}'
```

读取 `candidates[].content.parts[]`，忽略 `thought=true` 的部分。图片在 `inlineData.data`，按 Base64 解码并根据 `inlineData.mimeType` 保存。可能同时返回文字，不能假设首段是图片。

编辑时选择目录列明 `image_edit` 的同步 Gemini 入口，在 `parts` 中同时传修改说明和 `{"inlineData":{"mimeType":"image/png","data":"<原图的 Base64>"}}`。替换为真实图片类型和原始 Base64，不加 `data:` 前缀。按所选模型的计价项核对费用。

### 排查不兼容的调用

推理接口返回 HTTP 400 `unsupported_request` 时，先对照模型详情确认接口和流式能力。能够定位到参数时，OpenAI 格式错误体会带 `error.param`，例如 `tools`。其他协议在错误消息末尾标明字段名，例如 `[tool_choice]`。请核对该参数的格式或改用支持它的接口。修改请求内容后使用新的幂等编号。

### 核对调用编号

推理返回的 `X-TokenHub-Request-ID` 是模型调用记录号，对应[用量查询](#user-api-usage)的 `model_request_id`。`X-Request-ID` 用于追踪单次 HTTP 请求。在模型受理前被拒绝的请求可能只有 HTTP 追踪编号。查用量时请使用原来调用模型的同一把 Key。

## GET `/v1/balance` 查询可用 ATG

查看整户当前可用于推理的 ATG，以及当前模型 Key 可用的 ATG。无需查询参数。持有有效 Key 时，余额为零也可查询。

普通 ATG 和经营方通过管理 API 发放的外部 ATG 都永久有效。同一客户的多把 Key 共用余额。推理优先扣外部余额，不足部分再扣普通余额。不同模型池不产生独立钱包。

```bash
curl -sS -i "$TOKENHUB_MODEL_ORIGIN/v1/balance" \
  -H "Authorization: Bearer $TOKENHUB_MODEL_KEY"
```

**成功响应**

```json
{
  "account_available_atg": "18",
  "key_available_atg": "4",
  "as_of": "2026-12-04T08:10:00Z"
}
```

| 字段 | 含义 |
| --- | --- |
| `account_available_atg` | 非负 ATG 字符串。整户普通余额与外部余额之和，扣除全部 Key 的在途预占。 |
| `key_available_atg` | 必返，非负 ATG 字符串。Key 设有预算上限时，取整户可用额与本期剩余预算中的较小值，最低为零。Key 无预算上限时，等于整户可用额。 |
| `as_of` | 必返，本次两个余额值的 UTC 快照时间。 |

本期剩余预算等于当前周期预算上限减去本 Key 该周期已计入预算的用量，再减去该周期的在途预占。两个口径各自扣除预占后取较小值，取值后无需再次扣减预占。

例如，整户在预占前共有 20 ATG，所有 Key 共预占 2 ATG，整户可用 18 ATG。当前 Key 的本期预算上限为 6 ATG，已计入预算的用量为 1 ATG，同时预占 1 ATG，本期剩余 4 ATG，因此本 Key 当前可用 4 ATG。同户各 Key 均可查询整户可用额。两个金额不可累加。

<a id="user-api-usage"></a>

## GET `/v1/usage` 查询当前 Key 用量

查询当前模型 Key 的调用记录。轮换密钥后，用新密钥仍可查询同一把 Key 在可查窗口内的记录。只接受下表的四个查询参数，不能指定其他客户或 Key。每条只返回调用元数据、计量和账务字段。

一把 Key 在 API 和在线体验中受理的请求都在查询范围内。曾随品牌迁移的客户，可查询已确认归属的同一把 Key 的历史。密钥轮换后请使用新密钥，已停用的密钥不能查询。

```bash
curl -sS -i -G "$TOKENHUB_MODEL_ORIGIN/v1/usage" \
  -H "Authorization: Bearer $TOKENHUB_MODEL_KEY" \
  --data-urlencode 'limit=20'
```

| 查询参数 | 要求与含义 |
| --- | --- |
| `from` | 选填 UTC 时间，含此受理时刻，默认取可查窗口起点。 |
| `to` | 选填 UTC 时间，到此受理时刻为止且不含此时刻，默认取首查时刻。 |
| `limit` | 选填整数，1–100，默认 50。 |
| `cursor` | 选填字符串，首页省略。翻页时将上一页的 `next_cursor` 原样传为查询参数并做 URL 编码，其他参数保持一致。 |

首查时刻为可查窗口终点，按 UTC 回推一个日历月得到起点。上个月没有同一天时取月末，保留 UTC 时刻。查询按受理时间取半开区间 `[from, to)`，须满足 `from < to` 且区间在可查窗口内。翻页沿用首查窗口。

查询参数无效或时间越界时返回 HTTP 400 `invalid_params`。游标无效时返回 HTTP 400 `invalid_cursor`，应从首页重新查询。

**成功响应**

```json
{
  "items": [
    {
      "model_request_id": "00000000-0000-4000-8000-000000001402",
      "model_id": "demo-video",
      "operation": "video_generation",
      "status": "submitted",
      "accepted_at": "2026-12-04T08:09:00Z",
      "completed_at": null,
      "charged_atg": null,
      "corrected_charged_atg": null,
      "net_charged_atg": null,
      "measurements": null
    },
    {
      "model_request_id": "00000000-0000-4000-8000-000000001401",
      "model_id": "demo-dialogue",
      "operation": "chat",
      "status": "completed",
      "accepted_at": "2026-12-04T08:06:00Z",
      "completed_at": "2026-12-04T08:06:03Z",
      "charged_atg": "1.25",
      "corrected_charged_atg": "0.25",
      "net_charged_atg": "1",
      "measurements": [
        {"component": "input", "unit": "token", "quantity": "1000"},
        {"component": "output", "unit": "token", "quantity": "250"}
      ]
    }
  ],
  "next_cursor": null
}
```

| 字段 | 含义 |
| --- | --- |
| `items`、`next_cursor` | 记录数组和下一页游标。按 `accepted_at`、`model_request_id` 依次倒序。无记录时数组为 `[]`，末页游标为 `null`。 |
| `model_request_id` | 模型调用记录 UUID，可用来核对某笔费用。 |
| `model_id`、`operation` | 公开模型 ID 和调用类型，例如 `chat` 或 `video_generation`。 |
| `status` | `accepted` 已受理，`executing` 执行中，`submitted` 已提交异步任务，`awaiting_usage` 待核实用量，`completed` 已完成，`failed` 失败，`free` 免扣费，`cancelled` 已取消。 |
| `accepted_at`、`completed_at` | 受理和结束的 UTC 时间。尚无结束时间时 `completed_at` 为 `null`。 |
| `charged_atg` | 原结算从客户余额实际扣收的 ATG。 |
| `corrected_charged_atg` | 后续更正累计实际退回的 ATG，正数表示退回。已结算且无退回时为 `"0"`。 |
| `net_charged_atg` | 当前更正后净扣费，等于 `charged_atg` 减去 `corrected_charged_atg`。后续更正可更新此值。 |
| `measurements` | 计量项数组。每项含 `component`（分项）、`unit`（单位）和 `quantity`（非负十进制字符串）。常见单位有 `token`、`image`（张）、`megapixel`（百万像素）、`character`（字符）和 `second`（秒）。缺少可靠明细时数组为 `null`，缺少分项数量时该 `quantity` 为 `null`。 |

结算未确认时，三个费用字段均为 `null`。已确认且金额为零时返回 `"0"`。在途预占影响可用余额，实际收费以结算字段为准。上例已结算的调用原扣 1.25 ATG，实际退回 0.25 ATG，净扣 1 ATG。

**失败时也要核对费用。** 上游返回错误且无有效用量时，系统释放本次预占，已结算费用为 `"0"`。若上游已返回可确认用量，失败记录仍可能有扣费。网络超时或客户端断开无法证明上游已停止执行，请保留原 `Idempotency-Key` 并按调用记录核对。
