# TokenHub 平台运营 API 接入手册

> **v1** · 本手册以测试站为例。示例编号、经营空间和金额均为虚构值。正式站须由负责人另行开通。

平台运营 API 供获得授权的 AI 工具和自动化程序使用。**一把运营 Key 只代表一个经营空间，所有运营 Key 均由人工在后台管理。** 人工和工具读取同一份业务数据，遵守相同的归属、价格、库存、生效时间和通知规则。

直属渠道管理本方产品的客户、模型 Key 和外部余额，请使用[经营方管理 API](TokenHub经营方管理API接入手册-v1.md)。客户查询模型、余额和用量，请使用[用户 API](TokenHub用户API接入手册-v1.md)。三类 Key 各自独立。

[连接与权限](#连接与权限) · [调用约定](#调用约定) · [上架一个模型池](#上架一个模型池) · [多语言内容](#多语言内容) · [删除供应商密钥](#删除供应商密钥) · [经营与财务](#经营与财务) · [方法索引](#方法索引) · [异常与重试](#异常与重试)

## 使用 AI 运营助手

将项目中的 [tokpath-operations](../../skills/tokpath-operations/SKILL.md) **整个目录**安装到支持 Skill 的工具。由负责人在后台给当前经营空间签发操作所需的最小权限。通过工具的凭据管理注入 `TOKENHUB_ADMIN_KEY`，按目标设置 `TOKPATH_ENV=test` 或 `production`。先核对 `system.info`，再设置 `TOKPATH_OPERATOR_ID`。切换空间时重新核对。

可以直接交给助手这样的任务。

> 在测试站的平台空间，核对指定池现有模型。补齐所在分组名、池展示名和简介中缺失的语言，保留已有译文。先给出影响范围和逐项预览，暂不上架。

脚本默认只读或预览。实施前核对预览摘要和业务授权，保留每一步的幂等编号。支持写入的方法和权限以 `system.methods` 和 `system.describe` 的实时结果为准。无法安装 Skill 的工具也可以按本手册直接调用。

## 连接与权限

### 在后台管理运营 Key

1. 经营空间负责人登录内部管理后台，进入要办理业务的经营空间，打开「组织与设置 → 平台运营 API」。
2. 为工具填写名称，勾选允许的业务操作，创建运营 Key。建议保留默认的 `system.info`、`system.methods` 和 `system.describe` 三项，便于工具自行核对授权。当前空间自动绑定，之后不能改绑。同一个空间可为多个工具分别创建 Key。
3. 创建或轮换成功时，后台只展示一次完整密钥。将它存入工具的凭据存储，避免写入对话、请求正文、日志或版本库。丢失时由有权人员在后台轮换。

| 人工后台操作 | 结果 |
| --- | --- |
| 查看列表、查看详情 | 只显示本空间工具的脱敏标识、状态、权限等信息，不提供密钥原文。 |
| 创建、编辑 | 创建后可改名称及允许的操作。需要另一个空间的权限时，在该空间单独创建 Key。 |
| 停用、恢复 | 停用后拒绝新调用。恢复时复核人员资格和权限，其他 Key 保持原状态。 |
| 轮换、撤销 | 轮换后旧密钥立即失效，归属和权限不变。撤销永久生效，操作历史保留。 |

运营 API 不提供上表中的任何管理操作。工具只能核对自己当前代表的空间及可用方法。供应商密钥和直属渠道的经营方管理 Key 仍按各自的业务权限办理。

### 使用运营 Key 连接

| 环境 | 请求地址 |
| --- | --- |
| 测试 | `POST https://test.tokpath.com/api/admin/v1` |
| 正式 | `POST https://inner.tokpath.com/api/admin/v1` |

两个环境使用不同的凭据。请通过管理域名连接，`www.tokpath.com` 等零售站不接受运营 Key。以下示例从环境变量 `TOKENHUB_ADMIN_KEY` 读取测试站的**平台运营 Key**，首次连接先核实环境和所属空间。

```bash
curl -sS --fail-with-body -X POST 'https://test.tokpath.com/api/admin/v1' \
  -H "Authorization: Bearer $TOKENHUB_ADMIN_KEY" \
  -H 'Content-Type: application/json' \
  --data '{"method":"system.info","params":{}}'
```

```json
{
  "request_id": "00000000-0000-4000-8000-000000000001",
  "result": {
    "environment": "test",
    "key_name": "模型运营",
    "locales": ["zh", "en", "ja", "ru", "hi", "ms", "th"],
    "operator": {
      "id": "00000000-0000-4000-8000-000000000101",
      "name": "示例平台",
      "kind": "platform"
    }
  }
}
```

- `result.operator` 是当前 Key 唯一绑定的经营空间。业务请求不传执行空间参数。传入 `params.operator_id` 会返回 `400 invalid_params`，即使值与本空间相同也会拒绝。
- 每次调用都检查 Key 状态、允许的方法、签发人在该空间仍持有的权限及业务条件。员工在后台切换空间不会影响工具。需要办理另一空间的业务时，使用该空间单独签发的运营 Key，或交由该空间负责人在后台办理。
- `buyer_id` 指接受授权或供货的直属下级，报表的 `subject_id` 指获准查看的统计对象。两者都不能切换身份。平台能给 OEM 授权模型池，OEM 用自己的权限决定是否上架。
- 查询、内容维护、调价、上下架、供应商密钥管理、真实验证、发放资产、财务办理和人员授权等权限分别授予。人员、组织或其他业务操作不能代为签发运营 Key，也不能扩大工具自身的权限。
- 有权人员可在当前空间按时间、操作人、工具和请求编号追溯变更。记录包含业务对象、结果和必要的摘要，不包含密钥明文、密码、私有附件或完整收款资料。

## 调用约定

| 字段或请求头 | 用法 |
| --- | --- |
| `Authorization` | `Bearer <运营 Key>`。每次请求只使用当前业务所属空间的一把 Key。 |
| `Content-Type` | 通常为 `application/json`，使用 UTF-8。文件传输见方法索引。 |
| `method` | 操作名，区分大小写。 |
| `params` | 参数对象。无参数时传 `{}`，未知字段会报错。执行空间由 Key 确定。 |
| `Idempotency-Key` | 实际写入和有外部副作用的操作各用一个新 UUID。同一操作超时重试时沿用同一把运营 Key 和原 UUID。查询和预览免填。 |
| `params.task_ref` | 写入时可选。将多个步骤关联到同一个任务，例如 `release/2026-12-a`。只能用 1–100 位字母、数字或 `._:/-`。每步仍使用不同的幂等编号。 |
| `params.allowed_affected_operator_ids` | 仅在方法的输入结构含此字段时使用。传入允许受影响的下游经营方 ID 数组，不能为空。它只会缩小操作范围。 |
| `params.expected_version` | 按方法要求传入目标的当前版本。读取后若有人改过相同对象，重新查看差异。不同对象的版本不能互换。 |
| `params.dry_run` | 支持预览的方法传 `true` 仅校验并返回影响，不写入业务数据、不发送通知、不发起付费调用。实际提交时省略或传 `false`。 |
| `params.effective_at` | 需要预约生效时提供 UTC RFC 3339 时间。留空是否允许立即生效取决于当前业务状态。 |
| `params.limit`、`params.cursor` | 列表默认每页 50 条，最多 100 条。下一页沿用同一把 Key、原筛选条件和上次的 `next_cursor`，直到返回 `null`。 |
| `params.from`、`params.to` | UTC RFC 3339 时间，包含起点、不含终点。按当地自然日查询时先转换时区。 |

金额、ATG 数量、单价和倍率均用十进制字符串。写入目标用查询返回的稳定 ID。分组名、池名、邮箱、调用名可以辅助查找，同名时不可任取第一条。

JSON 成功响应包含 HTTP 追踪编号 `request_id` 和 `result`。正式写入会返回 `result.operation_id`，获授 `audit.get` 后可据此查办理记录和预约的生效结果。预览返回 `dry_run: true`，不产生可交付的业务编号。`queued` 表示任务已入队，`scheduled` 表示已预约，`applied` 表示本步已生效，`unchanged` 表示目标已符合要求。核查客户实际可用状态时，用客户所属经营方的运营 Key 查询。

### 让工具查找可用方法

1. `system.info` 返回当前环境、工具名称、支持的语言和唯一绑定的经营空间。
2. `system.methods` 只列当前 Key 可用的方法，支持按 `prefix` 筛选和游标分页。结果标明读写性质、是否支持预览、是否可能产生外部费用。
3. `system.describe` 按方法名查询字段。用 `input.required`、`input.properties` 核对参数和限制，按 `version_source` 读取版本。查看 `example`、`output`、`errors` 和 `retry` 了解示例、响应、常见错误及重试规则。`paid: true` 表示该方法可能实际消耗供应商额度。
4. 只授予方法清单中的写入项不一定能完成整项业务。例如，批量接入时同步新建供应商连接还需 `supplier.create`。使用 `price.setModel` 同时更改模板还需 `model.update`。请一并授予这些步骤需要的查询和核实权限。

组合查询也会检查对应业务的授权。仅勾选 `overview.get` 时只提供工作台基础汇总。查询或导出经营报表，需要另授 `report.financial`。查询客户资料中的订单、用量、发票等分区需要分别授予相应列表方法。

`customer.invitation` 仅供渠道查询自己的邀请信息。`partnerKey.*` 仅供平台直属渠道的负责人管理本渠道的经营方管理 Key。平台和 OEM 的运营 Key 调用这些方法或查询其方法说明均会返回 `403 forbidden`。切换业务身份时，请使用相应渠道在后台签发的运营 Key。

| `reference.list` 的 `purpose` | 需要同时授予 |
| --- | --- |
| `buyer`、`customer` | 分别为 `operator.list`、`customer.list` |
| `supplier`、`model` | 分别为 `supplier.list`、`model.list` |
| `recipient`、`invoice` | 分别为 `notice.announce`、`purchaseInvoice.list` |

例如，用平台运营 Key 查看整池授权所需的字段。

```json
{
  "method": "system.describe",
  "params": {"method": "pool.setAuthorization"}
}
```

## 读取供应商目录和验证推理

先用 `supplier.get` 读取 `connection.version` 和 `connection.credential_version`。下列两步都要发送 `Idempotency-Key`，每一步使用独立编号。

```json
{
  "method": "supplier.discover",
  "params": {"connection_id": "demo", "expected_version": 1, "expected_credential_version": 1}
}
```

```json
{
  "request_id": "00000000-0000-4000-8000-000000000011",
  "result": {
    "operation_id": "00000000-0000-4000-8000-000000000012",
    "connection_id": "demo", "status": "discovered", "discovery_status": "discovered",
    "http_status": 200, "count": 10, "revision": 2
  }
}
```

`status` 与 `discovery_status` 相同。`discovered` 表示读到候选模型，`empty` 表示目录为空，`unauthorized` 表示访问被拒，`unsupported` 表示上游不支持目录接口，`failed` 表示读取失败。`count` 为本次读取数量。供应商可能按密钥权限过滤目录，找不到模型时先核实上游调用名和权限。确认后可以用 `supplierModel.save` 的 `view=candidates` 手工录入。

用 `supplierModel.list` 传入 `connection_id` 和 `view=candidates`，从目标条目取 `candidate_id`。`expected_revision` 取最新目录修订号，可从 `supplier.get` 的 `connection.revision` 读取。**以下验证会实际调用上游，可能产生费用。** 验证图片、音频或视频能力还需传 `allow_media: true`。

```json
{
  "method": "supplier.verify",
  "params": {
    "connection_id": "demo", "candidate_id": "candidate-chat", "operation": "chat",
    "expected_version": 1, "expected_credential_version": 1, "expected_revision": 2
  }
}
```

收到 HTTP 200 后继续检查 `result.status`。下例展示上游返回 502 时的完整响应。

```json
{
  "request_id": "00000000-0000-4000-8000-000000000013",
  "result": {
    "operation_id": "00000000-0000-4000-8000-000000000014",
    "connection_id": "demo", "candidate_id": "candidate-chat",
    "status": "failed", "error_code": "upstream_error", "http_status": 502,
    "verification": {
      "operation": "chat", "status": "failed", "code": "upstream_error",
      "http_status": 502, "checked_at": "2026-12-17T12:00:00Z"
    }
  }
}
```

| `result.status` | 下一步 |
| --- | --- |
| `verified` | 本次验证通过。按已验证的模型和能力配置路由。 |
| `submitted` | 视频任务已受理，`verification.code` 为 `submission_accepted`。向供应商确认最终生成结果。 |
| `failed` | 查看 `error_code` 和 `verification.code`，排查后再决定是否重新验证。 |

`http_status` 只在收到上游 HTTP 响应时提供。`invalid_credential`、`permission_denied`、`insufficient_credit` 分别提示检查密钥、权限、供应商余额。`invalid_model` 需检查模型名和接口路径。`invalid_request` 需核对协议和参数。`rate_limited`、`timeout`、`network_error`、`upstream_error` 分别表示限流、超时、连接失败和上游服务异常。`invalid_response` 表示无法验证响应内容，即使上游返回 200 也可能出现。

用 `audit.get` 传入 `operation_id` 查看这一次的 `result` 和脱敏 `summary`。用 `supplier.get` 的 `probes` 查看当前候选模型各能力最近的验证记录。系统不回传上游响应正文。**重复提交相同内容和幂等编号只回放原结果**，重新验证要用新编号。若收到 `operation_unconfirmed`，先核实原操作，避免重复产生费用。实际费用以供应商账单为准。

## 上架一个模型池

示例中的池编号以 `201` 结尾，目标 OEM 编号以 `102` 结尾。请从查询结果取完整 ID。平台和 OEM 调用同一个 HTTPS 地址，分别使用各自的运营 Key。每次正式写入使用独立的幂等编号。

| 业务步骤 | 请求头使用的凭据 | 目标 |
| --- | --- | --- |
| 平台检查、定价、授权 | `Authorization: Bearer <平台的运营 Key>` | 用 `pool_id` 选池，授权时用 `buyer_id` 指定直属下级。 |
| OEM 核对、上架 | `Authorization: Bearer <目标 OEM 的运营 Key>` | 通过 `pool_id` 指定本方要上架的池。 |

工具可以预先配置两份独立连接。只有平台凭据时，完成授权后交由 OEM 在后台上架。对尚未上架的池，此时应报告“平台已授权，待 OEM 上架”。

### 1. 平台检查模型和影响范围

```json
{
  "method": "pool.check",
  "params": {
    "pool_id": "00000000-0000-4000-8000-000000000201",
    "buyer_id": "00000000-0000-4000-8000-000000000102"
  }
}
```

```json
{
  "request_id": "00000000-0000-4000-8000-000000000002",
  "result": {
    "pool_id": "00000000-0000-4000-8000-000000000201",
    "model_count": 8,
    "ready_count": 8,
    "issues": [],
    "authorization": {"enabled": false, "version": 0, "pending": null}
  }
}
```

`ready_count` 表示通过当前配置检查的模型数。`issues` 按模型及能力列出缺失路由、缺少计费依据等具体原因。检查不会向供应商发送推理请求。需要真实调用时单独使用 `supplier.verify`，可能产生费用。

若需新增模型，按下列顺序只补缺项。

| 步骤 | 操作 |
| --- | --- |
| 找到供应商 | 用 `supplier.list` 核对连接 ID、地址和脱敏密钥，使用 `directory.list` 查询参考数据。 |
| 配置供应商模型 | `supplierModel.batchSave` 指定 `connection_id` 和 `models`。每项说明真实调用名、适配协议、能力及可流式调用的能力。供应商不提供模型列表时可直接配置。 |
| 建立公开模型 | `model.batchCreate` 传入 `pool_id` 和 `call_names`。同池调用名唯一，不同池中的同名模型具有不同的 `model_id`。 |
| 设置路由 | `route.save` 按 `model_id` 绑定供应商模型、选择策略。同协议优先直转，跨协议自动转换。 |
| 核对价格 | `price.get` 查看已含倍率的实际 ATG 单价、单位、上下文档位、计费模板、价格来源和生效计划。新模型缺少可靠报价时明确报告，禁止猜价。 |
| 检查发布范围 | `model.check` 核实具体模型，`pool.check` 核实整池。对已授权、已上架的池新增可用模型，原有经营方也可能直接获得该模型。 |

**供应商接口。** `supplierModel.save` 或 `supplierModel.batchSave.models[]` 的 `adapter` 指主协议。只有同一地址和密钥已确认能直接处理其他接口时，才填写 `native_protocols`。可用值为 `openai_chat`、`openai_responses`、`anthropic_messages`、`gemini_generate_content`。此项不单独授予调用能力。原连接、协议和模型不变时省略可保留设置，传 `[]` 清除。平台按每条候选线路选择转发方式，兼容旧客户端传入的 `forwarding` 值，实际使用 `auto`。

**换线保价。** 平台查询 `pool.list`、`pool.get`、`pool.check` 可读 `active_key_count`（已启用且绑定本池的 Key 数，未细分模型白名单）。`next_multiplier` 和 `next_effective_at` 提示已预约的整池调价。替换线路时先读 `route.get` 和 `price.get`，在 `route.save` 传入路由的 `expected_version` 与价格的 `keep_price_version`。后者填 `price.get.price_version`。系统跳过参考价刷新并核对路由变更前后的计价能力、模板、版本及单价，发生变化时整笔拒绝。新接入或有意改变计价能力时省略该字段。

**工作日价格。** `price.setModel` 在 `price.components` 外可传 `price.workday_windows` 数组。按 UTC+8 周一至周五计算，不随节假日和调休改变。最多八段，按时间顺序排列，各段不能重叠。每段含 `start`、`end`（HH:mm，含开始、不含结束，结束可为 24:00）及 `rates`。例如 `{"start":"09:00","end":"12:00","multiplier":"0.7","rates":{"input":"300","output":"900"}}`。分项键必须对应基础 Token 价格，单位及计价基数不变，未列项沿用原价。`multiplier` 只作展示，`rates` 是最终 ATG 价格。不能同时设置 `context_tiers`。读回的 `components[].workday_windows[].amount_atg` 也是最终价。以请求受理时间锁定，跨段完成按原时段扣费。

平台统一设价。调整池倍率时保留单独定价的模型。需要改回跟随时明确指定模型。若任务只允许影响指定 OEM，预览和正式提交都传 `allowed_affected_operator_ids`。省略时允许影响全部关联方。检查范围包括已生效与已预约的授权，以及下游经营方。共享价格、成员和线路的调整若超出范围，整笔拒绝，不会只调整共享池的一部分。

核对 `impact.affected_operator_count` 和可见的 `impact.affected_operator_ids`。未获经营方查询权限时不会披露其他经营方的身份。预约变更生效前会复查影响范围。请通过 `audit.get` 核实最终结果。

例如，预览某池的跟随倍率调至 0.75。这里的版本取自池的定价记录。预览应列出调价前后各计费项的实际单价、保留单独定价的模型、缺少报价的模型及受影响的经营范围。

```json
{
  "method": "price.setPoolMultiplier",
  "params": {
    "pool_id": "00000000-0000-4000-8000-000000000201",
    "multiplier": "0.75",
    "allowed_affected_operator_ids": ["00000000-0000-4000-8000-000000000102"],
    "expected_version": 3,
    "effective_at": "2030-01-01T00:00:00Z",
    "dry_run": true
  }
}
```

倍率只应用一次。某项基准为每百万 Token 300 ATG 时，0.75 倍后的实际单价为每百万 Token 225 ATG。发布前逐项核对单位，按张计费、按 Token 计费、长短上下文档位分别比较。需要调整单个模型的模板和价格时使用 `price.setModel`，以 `system.describe` 返回的对应能力字段为准。

### 2. 平台授权给指定 OEM

```json
{
  "method": "pool.setAuthorization",
  "params": {
    "pool_id": "00000000-0000-4000-8000-000000000201",
    "buyer_id": "00000000-0000-4000-8000-000000000102",
    "enabled": true,
    "expected_version": 0,
    "dry_run": true
  }
}
```

`buyer_id` 是收到授权的直属下级。`expected_version` 取该池对该下级的授权版本，首次为 0，此后从 `pool.get` 指定 `buyer_id` 的返回值 `authorization.version` 读取。核对预览后，使用同一把平台运营 Key，去掉 `dry_run`，带上本次授权的 `Idempotency-Key` 正式提交。其他下级的授权保持原样。

### 3. OEM 在本空间上架

**这一步使用目标 OEM 的运营 Key。** 先调 `system.info`，确认 `result.operator.id` 与上一步的 `buyer_id` 一致。再调 `pool.get` 确认上级授权已生效，检查当前上架状态、`listing.version` 和待生效计划。已上架且无需调整时跳过。示例为首次上架，版本为 0，没有预约。

```json
{
  "method": "pool.setListing",
  "params": {
    "pool_id": "00000000-0000-4000-8000-000000000201",
    "enabled": true,
    "expected_version": 0,
    "task_ref": "release/2026-12-a"
  }
}
```

```json
{
  "request_id": "00000000-0000-4000-8000-000000000003",
  "result": {"status": "applied", "operation_id": "00000000-0000-4000-8000-000000000302", "listing_enabled": true, "listing_version": 1}
}
```

首次授权、上架满足条件可立即生效。后续调整按后台规则填写 `effective_at`。平台撤销授权和 OEM 下架分别使用各自的 Key，对相应方法传 `enabled: false`。最后用 OEM 的 Key 调用 `pool.check`，检查营业开关、有效授权、上架状态和实际可用模型数。

平台授权和 OEM 上架各自生效。若授权成功、上架失败，保留已完成的授权，说明失败原因，修复后只补办上架。

## 多语言内容

`group_id=ungrouped` 是「未分组」模型池的只读集合。需要设置分组名称和译文时，先创建实际分组，再使用它的 `group_id` 和 `version`。

使用获授相应方法的平台运营 Key 维护文案。分组名称由同组所有池共享。各池分别维护自己的展示名和简介，已获授权的经营方共用这些译文。池原名、公开模型调用名、供应商模型名、协议和价格保持原样。公开模型没有独立介绍字段。

| 对象 | 读取 | 写入 | 字段 |
| --- | --- | --- | --- |
| 分组 | `group.get` | `group.updateNames` | `group_id`、`names`，各语言名称最多 80 个字符 |
| 模型池 | `pool.get` | `pool.updateContent` | `pool_id`，以及 `names` 和 `descriptions` 中至少一项。各语言名称最多 200 个字符，简介最多 1,000 个字符 |
| 只改简介 | `pool.get` | `pool.updateDescriptions` | `pool_id` 和 `descriptions`。该授权仅限简介 |

读取时分别返回原文、已保存的各语言文本和版本。工具根据缺失的语言自行生成译文。支持 `zh` 中文、`en` 英语、`ja` 日语、`ru` 俄语、`hi` 印地语、`ms` 马来语、`th` 泰语。品牌名按需保持原文。

```json
{
  "method": "group.updateNames",
  "params": {
    "group_id": "00000000-0000-4000-8000-000000000301",
    "expected_version": 2,
    "mode": "fill_missing",
    "names": {"zh": "图像生成", "en": "Image generation", "ja": "画像生成"}
  }
}
```

```json
{
  "method": "pool.updateContent",
  "params": {
    "pool_id": "00000000-0000-4000-8000-000000000201",
    "expected_version": 7,
    "mode": "fill_missing",
    "names": {"zh": "图片创作", "en": "Image creation"},
    "descriptions": {
      "zh": "支持图片生成和编辑，输入、输出图片分别按张计费。",
      "en": "Generate and edit images. Input and output images are billed separately per image."
    }
  }
}
```

```json
{
  "request_id": "00000000-0000-4000-8000-000000000004",
  "result": {
    "status": "applied",
    "operation_id": "00000000-0000-4000-8000-000000000104",
    "pool_id": "00000000-0000-4000-8000-000000000201",
    "version": 8,
    "updated_locales": ["en"], "skipped_locales": ["zh"], "review_locales": [],
    "name_changes": {"updated_locales": ["zh", "en"], "skipped_locales": [], "review_locales": []}
  }
}
```

默认 `fill_missing` 只补空缺，`replace` 只覆盖明确传入的语言。未提交的语言始终保留。切换显示语言时依次使用所选语言、英语、原文。回退得到的显示值不计作已翻译。人工编辑同样保留其他语言，改分组名不改变组内池的归属。

`pool.get` 和 `pool.list` 的 `name`、`description` 为原文，`names`、`descriptions` 为已保存的译文。指定 `locale` 后用 `display_name`、`display_description` 核对显示效果。名称缺失和待复核语言分别读 `missing_name_locales`、`review_pool_names`，简介读 `missing_locales`、`review_locales`。`review_names` 专指分组名。

一个池在同一次提交中修改名称和简介，共用一个 `expected_version`。响应的 `name_changes` 汇报名称的处理结果，外层的 `updated_locales`、`skipped_locales` 和 `review_locales` 对应简介。只有实际变更才递增池版本。原文有变时，人工核对后可用 `replace` 重交确认的译文。遇到 `version_conflict` 先重读原文和译文。

批量维护使用 `group.batchUpdateNames`、`pool.batchUpdateContent` 或只改简介的 `pool.batchUpdateDescriptions`。同一个批次中的对象不得重复，任何一项失败则整批不生效。在 `params` 传入 `mode` 和 `items`，数组中每项包含对象 ID、`expected_version` 和语言映射。提交前按稳定 ID 合并同一分组，避免对组内每个池重复翻译组名。

## 删除供应商密钥

使用已获供应商密钥删除权限的平台运营 Key。先按 `connection_id` 核对供应商连接，同一供应商可能存在多把密钥。以下两步只处理目标供应商连接，不会变更工具的运营 Key。

```json
{
  "method": "supplier.previewDelete",
  "params": {
    "connection_id": "00000000-0000-4000-8000-000000000401"
  }
}
```

```json
{
  "request_id": "00000000-0000-4000-8000-000000000005",
  "result": {
    "name": "示例供应商 A",
    "directory_model_count": 1,
    "supplier_model_count": 1,
    "route_count": 1,
    "public_model_count": 1,
    "pending_request_count": 0,
    "public_models": [
      {"id": "00000000-0000-4000-8000-000000000501", "pool_name": "示例池", "call_name": "demo-chat", "remaining_routes": 1, "remaining_enabled_routes": 1}
    ],
    "confirmation_token": "<本次预览返回的确认值>"
  }
}
```

核对受影响的公开模型和剩余可用线路。若 `remaining_enabled_routes` 为 0，该模型可能停止服务。只需更换密钥时，使用 `supplier.update` 保留连接关系。

```json
{
  "method": "supplier.delete",
  "params": {
    "connection_id": "00000000-0000-4000-8000-000000000401",
    "confirmation_token": "<本次预览返回的确认值>"
  }
}
```

提交时重新核对密钥、关联模型、路由和在途依赖。成功后移除本系统内该连接、密钥、关联的供应商模型和路由。保留公开模型、历史调用及账单。供应商网站上的原始密钥仍由供应商管理。删除后用 `model.check` 复核受影响模型。

## 经营与财务

### 登记供货

使用供货方的运营 Key。平台可以向直属经营方供货，OEM 可以向自己的渠道供货。示例用平台的 Key 预览向指定 OEM 供货，`buyer_id` 表示收货方。实际登记依据已核实的线下收款凭证，使用双方约定的交付量。

```json
{
  "method": "supply.register",
  "params": {
    "buyer_id": "00000000-0000-4000-8000-000000000102",
    "currency": "CNY",
    "amount": "700.00",
    "quantity": "10000",
    "reference": "EXAMPLE-RECEIPT-001",
    "received_at": "2026-12-15T03:00:00Z",
    "dry_run": true
  }
}
```

`amount` 是原币实收金额，`quantity` 是交付 ATG 数量。平台登记成功后发行相应库存，OEM 供货时扣减自身等额库存。重复提交同一收款流水不能再次发放。登记错误时使用原供货记录 ID 和原因办理 `supply.reverse`，下级可售库存须足够返还。

### 设置 USDT 直收

用零售经营方的运营 Key 调用 `sales.get`，保留已有的 `currencies`、`tiers`、`withdrawal_minimum` 和全部 `methods`。将返回的 `version` 作为 `sales.save` 的 `expected_version`。先传 `dry_run: true` 核对变更，正式提交时去掉预览标志并提供幂等键。

下面示例为尚未设置收款方式的新店预览两种网络。使用前将占位值换为经营方专用主网收款地址。修改已有方式时保留原 `id`。不要上传钱包密钥或助记词。

```json
{
  "method": "sales.save",
  "params": {
    "expected_version": 0,
    "currencies": ["USD"],
    "tiers": [],
    "withdrawal_minimum": "0",
    "methods": [
      {"name":"USDT-TRC20","provider":"usdt_trc20","address":"<TRON 主网地址>","currencies":["USDT"],"instructions":"","enabled":true},
      {"name":"USDT-BEP20","provider":"usdt_bep20","address":"<BNB Smart Chain 主网地址>","currencies":["USDT"],"instructions":"","enabled":true}
    ],
    "dry_run": true
  }
}
```

每条网络最多一种收款方式。仅对应方式的 `currencies` 填 `["USDT"]`，顶层币种仍为线下收款与提现使用的三位代码。调整地址或停用只影响新单。`sales.quote` 传 `currency` 为 `USDT` 时按美元等值试算，不分配尾数。客户应按订单精确金额单笔足额支付，手续费另付。应付金额优先四位小数，尾数用尽时扩展到五位、六位，增加的金额也计入购买价值。同一网络和地址下，尾数与完整金额自下单起隔离一小时。核验异常时相关金额继续隔离。

USDT 由系统核实链上到账，无需调用 `receipt.register`。第 15 分钟关闭付款入口，第 30 分钟内的链上到账仍可自动补交付。`receipt.exceptions` 返回网络标识 `provider`、收款地址 `receiving_address` 和包含交易哈希及日志序号的 `reference`。当 `exception_code` 为 `unmatched`，`order_id` 为空字符串，核实后用 `receipt.resolve` 登记处理结果，不能直接补交付。

### KVoucher 在线收款

在管理台的「销售设置」连接当前空间的 KVoucher 商户。商户凭据、回调签名和付款表单由系统处理。运营 API 不接受这些值。通过 `sales.get` 取得版本和全部设置。`sales.save` 是完整替换，提交时保留仍在使用的方式、原 ID、币种、折扣和最低提现额。每个空间最多一个 `provider="kvoucher"`，该方式的 `currencies` 只能填 `["MYR"]`，不传收款地址。`kvoucher_account` 表示需在后台检查商户配置。

`sales.quote` 试算商品金额，不生成付款单。客户在收银台操作后，使用 `order.list` 或 `order.get` 查询实际订单。

```json
{"method":"order.get","params":{"order_id":"00000000-0000-4000-8000-000000000601"}}
```

| `result.order` 字段 | 含义 |
| --- | --- |
| `amount`、`currency`、`quantity` | 商品金额、币种和交付 ATG 数量 |
| `quote.provider`、`kvoucher.order_no` | 收款渠道及可选的渠道订单号 |
| `kvoucher.gross`、`payer_fee` | 收银台含费应付总额、付款人承担的附加费。若商品 4 MYR、应付 4.10 MYR，附加费为 0.10 MYR。附加费不增加 ATG。尚未取得总额时不要把缺失的附加费当作零 |
| `kvoucher.generation`、`kvoucher.state` | 表单签发版本、渠道处理状态。重复签发不等于重复收款 |
| `payment_status`、`delivery_status` | `order.list` 可按 `payment_status` 筛选。`confirming` 表示 USDT 已检测到转账，仍待链上最终确认，请勿要求客户重复付款。已确认收款看 `paid`，已交付看 `delivered` 或 `supplemented`。异常通过 `receipt.exceptions` 核对 |
| `transaction_id` | USDT 链上交易哈希，有查询权限且已取得交易信息时返回。仅凭交易哈希无法认定到账 |

KVoucher 和 USDT 在线收款由系统核实。`receipt.register` 仅用于线下收款。`order.get` 的 `receipts` 还需 `receipt.exceptions` 权限。

### 收款和客户资产

使用该笔业务所属经营方的运营 Key。客户及单据 ID 必须在本方可操作范围内。

| 任务 | 关键参数和结果 |
| --- | --- |
| 登记零售收款 | `receipt.register` 传 `order_id`、`reference`、`currency`、`amount`、`paid_at`，可附 `note`。以返回的订单、交付及异常状态判断结果。 |
| 处理异常 | `receipt.supplement` 对已核实按时付款且符合条件的原单补交付一次。`receipt.resolve` 登记其他异常的外部处理结果。两者均指定异常记录 ID 和原因。 |
| 赠送或补偿 | `gift.issue` 传 `customer_id`、`quantity`、`kind` 和 `reason`。类型为 `gift` 或 `compensation`，发放扣本方库存。直属渠道的外部发放余额仍按经营方管理 API 的原规则处理。 |
| 核实扣费 | `request.get` 查询请求的原扣、冲正和净额。更正时使用 `request.correctCharge` 关联原请求，保留资金来源和历史。 |
| 办理佣金提现 | 通过 `payout.list` 确认申请，有权者使用 `payout.destination` 核对收款资料。用 `payout.decide` 据实登记处理状态和备注。 |

线下收款、供货及付款登记均不会向银行发起转账。HTTP 成功只说明该次操作已受理或完成。核对业务结果时读取交付状态、实际入账量及对应业务编号。

### 导出前先查数量

以下示例使用获授导出权限的 OEM 运营 Key。预览、生成、查进度和下载使用同一把 Key，每一步都检查当前权限。

```json
{
  "method": "export.preview",
  "params": {
    "kind": "requests",
    "from": "2026-12-01T00:00:00Z",
    "to": "2026-12-02T00:00:00Z"
  }
}
```

```json
{
  "request_id": "00000000-0000-4000-8000-000000000006",
  "result": {
    "kind": "requests", "request_scope": "self", "locale": "zh",
    "from": "2026-12-01T00:00:00Z", "to": "2026-12-02T00:00:00Z",
    "record_count": 1286, "row_count": 1286, "request_count": 1286, "movement_count": 0,
    "limit": 100000, "over_limit": false, "can_export": true
  }
}
```

明细类型包括 `orders`、`payments`、`requests`、`procurement`、`ledger`，由经营空间及权限决定可选项。查询区间最长 366 天。明细为零时不能生成文件。CSV 预计超过 10 万行时 `over_limit` 为 `true`，请缩短期间。此时计数可能在确认超限后停止，不能用作精确总数。预览不创建导出任务。

经营报表使用 `financial`，支持 `filter` 中的 `subject_id`、`pool_id`、`model_id`、`currency`、`provider`。`request_count` 是调用次数，`movement_count` 是收支明细数，`record_count` 是两项之和。`row_count` 是含汇总的预计 CSV 数据行数。即使当期没有交易，仍可导出库存和客户等汇总。原币收支分币种统计。

### 供应商质量

平台使用获授 `report.supplierQuality` 的运营 Key 查询真实业务。`period` 可选 `24h`、`7d`（默认）或 `30d`。查询不发起模型请求。

```json
{"method":"report.supplierQuality","params":{"period":"7d"}}
```

`rows` 按连接、线路、模型、能力和流式模式分组。`attempts` 统计上游尝试，同一客户请求可能产生多次尝试。对比 `succeeded`、`timeouts`、`limited`、`retries` 和 `retry_succeeded` 时请同时核对样本数。`duration_p95_ms` 为上游耗时的第 95 百分位，`first_p50_ms` 为首段输出耗时中位数，单位均为毫秒。`effective_tps` 与 `stream_tps` 分别衡量整体和流式输出速率。无对应样本的指标为 `null`。这些指标不能证明模型真伪或 Token 计量是否准确。

### 调用明细的经营范围

平台技术人员可用 `request.list` 和 `request.get` 审计各经营空间的请求。OEM 和渠道只能查本空间。`request.correctCharge` 仅供获授权的零售经营方冲正本空间调用。审计权限不允许代其他经营方冲正。

`request.list` 支持 `from`、`to`、`customer_id`、`model_id`、`pool_id`、`key_id`、`source`（`api` 或 `playground`）、`status`、`limit` 和 `cursor`。默认按受理时间倒序查近一个日历月。`key_id` 是应用 Key 编号，不传密钥。按 `model_id` 可检索模型内部 ID 或调用名片段。同名模型可用 `pool_id` 区分。

```json
{"method":"request.list","params":{"pool_id":"00000000-0000-4000-8000-000000000201","source":"api","limit":10}}
```

`result.items[].id` 为模型请求编号。查单笔可以跨越列表时间范围。使用推理响应的 `X-TokenHub-Request-ID`，勿填单次 HTTP 追踪编号 `X-Request-ID`。

```json
{"method":"request.get","params":{"request_id":"00000000-0000-4000-8000-000000000701"}}
```

`result.request` 的 `measurements` 表示计量结果，`components` 为可还原的计价明细，`unmeasured` 为缺失项。`charged_atg` 为原扣，`corrected_charged_atg` 为已返还，`net_charged_atg` 为实际净扣费。未完成的调用应待终态后再核账。`streaming` 表示流式方式，`completed_at` 为可取得的结束时间。用量与上游线路尝试次数分开统计。

`kind=requests` 时，`record_count` 和 `request_count` 均为调用条数，`movement_count` 为零。核对预览和生成响应中的 `request_scope`，可确定下列范围。

| 运营 Key 及筛选条件 | `request_scope` | 导出范围 |
| --- | --- | --- |
| 平台技术人员已授予导出方法及 `request.list`，未传 `filter.subject_id` | `platform` | 全部经营空间 |
| 同上，指定其他经营方的 UUID | `subject` | 该经营方自身的调用 |
| 指定本方 UUID，或运营 Key 仅具本空间导出权限 | `self` | 仅本经营空间 |

按经营方导出时，`filter` 只传 `subject_id`。可从 `request.list` 记录的 `operator_id` 取值。权限不足时指定其他经营方会返回 403。跨空间的 CSV 提供经营方名称、经营方编号、客户编号与请求编号，其他空间的客户名称留空。调用明细范围不改变收款、账务和经营报表的权限。

```json
{
  "method": "export.preview",
  "params": {
    "kind": "requests", "from": "2026-12-01T00:00:00Z", "to": "2026-12-02T00:00:00Z",
    "filter": {"subject_id": "00000000-0000-4000-8000-000000000123"}
  }
}
```

### 生成、下载和校验文件

1. 保持 `params` 不变，将方法换成 `export.create` 并提供新的 `Idempotency-Key`。在请求头中用 `Accept-Language: zh` 或 `Accept-Language: en` 等选择生成语言，默认中文。响应中的 `locale` 为文件语言。同一任务只生成一个版本。需要另一种语言时，使用新的幂等编号重新创建任务。
2. 将返回的 `export_id` 用于 `export.get`。`pending` 或 `processing` 表示任务尚未完成，`failed` 时查看 `error_code`。预览不锁定数据，生成前可能新增记录，以 `ready` 时的 `row_count` 为准，不含表头。
3. 用同一把 Key 调用 `export.download`。成功时响应体是 CSV 文件。保存响应体原始字节，计算 SHA-256，与 `export.get` 的 `sha256` 小写十六进制值比较。计算前保留文件开头的 UTF-8 BOM 和原换行符，不要用表格软件另存。macOS 可执行 `shasum -a 256 export.csv`。更换下载请求的语言不会改变文件内容。
4. 文件有效期为申请后 24 小时。任务生成、查询和下载均会复核权限。申请后若移除 `request.list`，跨空间任务将无法继续获取。`export.list` 中失去权限的记录显示 `forbidden` 并隐藏明细。

```json
{
  "method": "export.get",
  "params": {"export_id": "00000000-0000-4000-8000-000000000124"}
}
```

```json
{
  "method": "export.download",
  "params": {"export_id": "00000000-0000-4000-8000-000000000124"}
}
```

## 方法索引

v1 共 **167 个方法**。当前 Key 能调用哪些方法由所属空间、业务状态、合作关系与权限共同决定。通过 `system.methods` 查询实际可用的子集。文件下载等操作会再次核验原业务的访问权限。业务审计仅提供必要的操作来源，无法通过审计查询运营 Key 清单或授权详情。

### 工具、工作台和操作记录（7）

| 任务 | 方法 |
| --- | --- |
| 当前身份、空间、方法及字段说明 <!-- M001-M003 --> | `system.info` · `system.methods` · `system.describe` |
| 工作台、查找业务对象、操作记录 <!-- M004-M007 --> | `overview.get` · `reference.list` · `audit.list` · `audit.get` |

### 模型与技术运营（61）

| 任务 | 方法 |
| --- | --- |
| 外部数据同步，分别管理 Bifrost 和 models.dev <!-- M016-M020 --> | `source.list` · `source.sync` · `source.setInterval` · `directory.list` · `directory.get` |
| 查询和配置供应商连接、更新密钥、发现模型、实际验证 <!-- M021-M026 --> | `supplier.list` · `supplier.get` · `supplier.create` · `supplier.update` · `supplier.discover` · `supplier.verify` |
| 按真实请求查看供应商质量 <!-- M175-M175 --> | `report.supplierQuality` |
| 核对并删除连接和关联资源 <!-- M027-M028 --> | `supplier.previewDelete` · `supplier.delete` |
| 供应商模型及能力 <!-- M029-M032 --> | `supplierModel.list` · `supplierModel.get` · `supplierModel.save` · `supplierModel.batchSave` |
| 分组、原名和翻译 <!-- M033-M038 --> | `group.list` · `group.get` · `group.create` · `group.rename` · `group.updateNames` · `group.batchUpdateNames` |
| 模型池、分组归属及简介 <!-- M039-M046 --> | `pool.list` · `pool.get` · `pool.create` · `pool.update` · `pool.copy` · `pool.delete` · `pool.updateDescriptions` · `pool.batchUpdateDescriptions` |
| 模型池名称和简介译文 <!-- M173-M174 --> | `pool.updateContent` · `pool.batchUpdateContent` |
| 公开模型、能力、启停、归档和恢复 <!-- M047-M053 --> | `model.list` · `model.get` · `model.batchCreate` · `model.update` · `model.setEnabled` · `model.archive` · `model.restore` |
| 路由、策略及可用性 <!-- M054-M058 --> | `route.list` · `route.get` · `route.save` · `model.check` · `pool.check` |
| 调用价格、模板、上下文档位及倍率 <!-- M059-M063 --> | `price.list` · `price.get` · `price.setPoolMultiplier` · `price.setModel` · `price.followPool` |
| 按池授权、撤销、上架及下架 <!-- M064-M067 --> | `pool.setAuthorization` · `pool.batchSetAuthorization` · `pool.setListing` · `pool.batchSetListing` |
| 调用、扣费冲正和异常任务 <!-- M068-M073 --> | `request.list` · `request.get` · `request.correctCharge` · `job.list` · `job.get` · `job.redrive` |

批量授权的 `targets` 逐项指定 `pool_id`、`buyer_id` 和 `expected_version`。批量上架只处理当前 Key 所属空间，目标项只传 `pool_id` 和 `expected_version`。两者均明确传入 `enabled`。同一批次先全部校验，任一项无效则整批不写，并按目标标明错误或未执行原因。预览后正式提交仍会重新校验。复制模型池可复用池内模型和路由，价格、授权和上架需分别核对。

### 客户、库存与收款（45）

| 任务 | 方法 |
| --- | --- |
| 搜索客户、客户工作台、直属邀请入口 <!-- M074-M076 --> | `customer.list` · `customer.get` · `customer.invitation` |
| 赠送与服务补偿 <!-- M077-M078 --> | `gift.list` · `gift.issue` |
| 平台直属渠道负责人管理本渠道的经营方管理 Key <!-- M079-M082 --> | `partnerKey.list` · `partnerKey.create` · `partnerKey.rotate` · `partnerKey.revoke` |
| 订单、收款登记、异常补交付或结案 <!-- M083-M088 --> | `order.list` · `order.get` · `receipt.register` · `receipt.exceptions` · `receipt.supplement` · `receipt.resolve` |
| 库存、采购入库、对下供货与冲正 <!-- M089-M094 --> | `inventory.get` · `supply.incoming` · `supply.list` · `supply.register` · `supply.proof` · `supply.reverse` |
| 收款方式、币种、阶梯折扣、提现起点及试算 <!-- M095-M097 --> | `sales.get` · `sales.save` · `sales.quote` |
| 佣金提现申请、收款资料和办理 <!-- M098-M100 --> | `payout.list` · `payout.destination` · `payout.decide` |
| 客户及下级发票、开票说明 <!-- M101-M106 --> | `invoice.list` · `invoice.get` · `invoice.setInstructions` · `invoice.issue` · `invoice.reject` · `invoice.void` |
| 我方收票、申请、重开 <!-- M107-M109 --> | `purchaseInvoice.list` · `purchaseInvoice.request` · `purchaseInvoice.requestReplacement` |
| 票据附件、私有凭证 <!-- M110-M115 --> | `invoiceFile.list` · `invoiceFile.upload` · `invoiceFile.download` · `invoiceFile.delete` · `evidence.upload` · `evidence.download` |
| 资产账户、记账流水、历史单据 <!-- M116-M118 --> | `ledger.accounts` · `ledger.journals` · `history.list` |

以上 `partnerKey` 系列方法只管理直属渠道调用[经营方管理 API](TokenHub经营方管理API接入手册-v1.md) 的凭据。这些凭据不能调用平台运营 API，也不能用来创建运营 Key。`partnerKey.create` 或 `partnerKey.rotate` 首次成功时返回一次 `secret`。丢失时重新轮换，不要通过重复提交找回明文。

### 推广与经营分析（16）

| 任务 | 方法 |
| --- | --- |
| 邀请奖励、KOL 门槛、分佣规则及客户推广资格 <!-- M119-M122 --> | `promotion.getPolicy` · `promotion.setPolicy` · `promotion.grantKOL` · `promotion.setStatus` |
| 活动与佣金查询 <!-- M123-M124 --> | `campaign.list` · `commission.list` |
| 经营报表、原币收支和调用统计 <!-- M125-M126 --> | `report.summary` · `report.financial` |
| 供应商实际成本登记和更正 <!-- M127-M129 --> | `supplierCost.list` · `supplierCost.register` · `supplierCost.update` |
| 导出数量预览、生成、查进度和下载 <!-- M130-M134 --> | `export.preview` · `export.create` · `export.list` · `export.get` · `export.download` |

### 组织与设置（38）

| 任务 | 方法 |
| --- | --- |
| 下级经营方、开通或邀请首位负责人 <!-- M135-M138 --> | `operator.list` · `operator.get` · `operator.create` · `operator.inviteOwner` |
| 人员和权限、营业设置 <!-- M139-M143 --> | `staff.list` · `staff.invite` · `staff.setMembership` · `business.get` · `business.set` |
| 品牌或渠道外观、Logo <!-- M144-M147 --> | `appearance.get` · `appearance.save` · `appearance.uploadLogo` · `appearance.downloadLogo` |
| 品牌域名 <!-- M148-M152 --> | `domain.list` · `domain.register` · `domain.verify` · `domain.enable` · `domain.disable` |
| 合作合同 <!-- M153-M155 --> | `contract.list` · `contract.upload` · `contract.download` |
| 停业、退出和客户接管 <!-- M156-M161 --> | `exit.notify` · `takeover.list` · `takeover.begin` · `takeover.refresh` · `takeover.execute` · `takeover.cancel` |
| 业务限制与调整 <!-- M162-M164 --> | `restriction.list` · `restriction.create` · `restriction.update` |
| 站内通知、未读统计及发送 <!-- M165-M169 --> | `notice.list` · `notice.unreadCount` · `notice.read` · `notice.readAll` · `notice.announce` |
| 邮件服务、发送测试邮件 <!-- M170-M172 --> | `mail.get` · `mail.configure` · `mail.test` |

首管与员工邀请传 `delivery_mode: "manual"` 时，人工交付资料仅由原签发人在后台领取一次。不要向工具索要员工密码、登录链接或任何运营 Key。

上传文件时沿用同一地址，使用 `multipart/form-data`，`request` 字段放完整 JSON 请求，`file` 字段放原始文件。每次一份，文件最多 10 MiB，具体类型和大小还须符合业务限制。`supply.register` 不附凭证时也能用 JSON 提交。下载成功返回文件流和 `X-Request-ID`，失败返回 JSON。私有内容只在有对应单据和附件权限时可读。

## 异常与重试

按返回的 `error.code` 和 `retryable` 判断，勿依赖显示语言或提示文案。`details` 可为空。遇到 `details.operation_id` 时先查询操作记录。普通 JSON 请求体不超过 2 MiB。同一把 Key 每分钟可查询 600 次、一般写入 240 次、外部请求或上传 60 次、付费探测 20 次、提交导出 15 次。各类独立计数，遇到 429 按 `Retry-After` 的秒数等待。

```json
{
  "request_id": "00000000-0000-4000-8000-000000000007",
  "error": {
    "code": "version_conflict",
    "message": "模型池内容已经变更，请重新读取后再提交。",
    "retryable": false,
    "details": {"expected_version": 7, "current_version": 8}
  }
}
```

| HTTP | 错误码 | 建议处理 |
| --- | --- | --- |
| 400 | `invalid_params` | 按字段提示和 `system.describe` 修正，检查是否误传了执行空间参数。 |
| 401 / 403 | `invalid_admin_key` / `forbidden` | 先核对环境和凭据。若凭据有效，检查其绑定空间和实际权限。需要调整运营 Key 时请有权人员在后台办理。 |
| 404 | `not_found` | 在当前 Key 所属空间重新查找对象，核对目标 ID。 |
| 409 | `version_conflict` | 重新读取并比较差异，保留人工修改。 |
| 409 | `idempotency_conflict` | 同一个幂等编号已用于不同内容，先核实原操作。 |
| 409 | `supplier_connection_delete_preview_changed` | 密钥或关联配置变化，重新预览后核对影响。 |
| 409 | `supplier_connection_delete_in_use` | 请求或视频结果仍依赖该密钥，处理完毕后再预览。 |
| 409 | `insufficient_sales_capacity` | 本方可售库存不足，核对库存和预留。 |
| 409 | `impact_out_of_scope` / `impact_unconfirmed` | 涉及未获本次许可的其他经营方，或无法核实影响。先查清关系，保留原配置。 |
| 409 | `operation_unconfirmed` | 外部操作可能已执行。先用原操作编号和外部记录核实，禁止自动重新发起。 |
| 409 / 400 | `empty_export` / `range_too_large` | 核对期间和筛选条件，必要时拆分导出。 |
| 400 / 409 | `effective_time_required` / `advance_notice_required` | 前者需要预约生效时间，后者表示通知暂时无法安排。核实计划后再提交。 |
| 429 / 503 | `rate_limited` / `temporary_storage_unavailable` | 仅对允许重试的结果退避重试，遵循返回的等待时间。 |

发生超时或网络中断，保留原运营 Key、方法、参数和幂等编号，按错误提示查询或重试。不要改用另一把 Key 或新编号重复发放、登记、扣费或发起供应商验证。如果原 Key 已经轮换，使用轮换后的新密钥和原幂等编号，系统仍按同一把 Key 识别。若 Key 已停用或撤销，由有权人员在后台查明办理结果。确认原操作未成功且决定更改内容时，才为新操作生成新编号。
