# TokenHub 平台运营 API 接入手册

> **v1 接口设计稿**。本手册约定接口行为，服务尚未开放。示例使用虚构的编号和数据。

平台运营 API 供内部运营人员授权的 AI 工具和自动化程序使用。可在一次任务中依次进入多个经营空间，办理与管理后台相同的业务。人工和工具读取同一份数据，遵守相同的归属、价格、库存、生效时间和通知规则。

直属渠道管理本方产品的客户、模型 Key 和外部余额，请使用[经营方管理 API](TokenHub经营方管理API接入手册-v1.md)。客户查询模型、余额和用量，请使用[用户 API](TokenHub用户API接入手册-v1.md)。三类 Key 各自独立。

[连接与权限](#连接与权限) · [调用约定](#调用约定) · [上架一个模型池](#上架一个模型池) · [多语言内容](#多语言内容) · [删除供应商密钥](#删除供应商密钥) · [经营与财务](#经营与财务) · [方法索引](#方法索引) · [异常与重试](#异常与重试)

## 连接与权限

在管理后台「组织与设置 → 平台运营 API」为每个工具单独签发 Key，逐个选择空间及允许的操作。Key 可停用、恢复、轮换或撤销。工具从受控的凭据存储加载 Key，避免把密钥写入对话、操作记录或版本库。

| 环境 | 请求地址 |
| --- | --- |
| 测试 | `POST https://test.tokpath.com/api/admin/v1` |
| 正式 | `POST https://inner.tokpath.com/api/admin/v1` |

以测试环境为例，将预先配置的环境变量 `TOKENHUB_ADMIN_KEY` 放入请求头。首次连接先确认环境和空间。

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
    "operators": [
      {"operator_id": "00000000-0000-4000-8000-000000000101", "name": "示例平台", "kind": "platform"},
      {"operator_id": "00000000-0000-4000-8000-000000000102", "name": "示例品牌", "kind": "oem"}
    ]
  }
}
```

- 一把 Key 可以同时获得平台、指定 OEM 和指定渠道的权限。每次业务请求只选择一个执行空间，在 `params.operator_id` 明确传入。缺少该字段时拒绝请求。没有全局的「当前空间」可被另一个并发请求切换。
- 服务逐次检查 Key 授权、授权人在该空间仍持有的权限及当前业务状态。撤销某个空间的权限后，其他空间的授权仍按原设置生效。
- 平台可向直属下级授权模型池。以该下级身份上架、查看私有数据或办理收款，需要该空间相应的权限。新建下级不会自动加入 Key 的授权范围。
- 查询、内容维护、调价、上下架、密钥管理、删除供应商密钥、发放资产、财务办理和人员授权等可分开授予。工具不能扩大自身权限，也不能通过创建其他 Key 或调整成员角色绕过限制。
- 后台可按空间、时间、操作人、Key 名称和请求编号查询变更。记录变更对象、结果和必要的变更摘要。密钥明文、密码、私有附件及完整收款资料不进入操作摘要。

## 调用约定

| 字段或请求头 | 用法 |
| --- | --- |
| `Authorization` | 每次传入 `Bearer <平台运营 Key>`。测试与正式环境的 Key 分开保管。 |
| `Content-Type` | 通常为 `application/json`，使用 UTF-8。文件传输见方法索引。 |
| `method` | 操作名，区分大小写。 |
| `params` | 参数对象，未知字段会报错。无参数时传 `{}`。 |
| `Idempotency-Key` | 实际写入和有外部副作用的操作使用新的 UUID。同一操作超时重试时沿用原值。查询和预览免填。 |
| `params.expected_version` | 按方法要求传入目标的当前版本。读取后若有人改过相同对象，重新查看差异。不同对象的版本不能互换。 |
| `params.dry_run` | 支持预览的方法传 `true` 仅校验并返回影响，不写入业务数据、不发送通知、不发起付费调用。实际提交时省略或传 `false`。 |
| `params.effective_at` | 需要预约生效时提供 UTC RFC 3339 时间。留空是否允许立即生效取决于当前业务状态。 |
| `params.limit`、`params.cursor` | 列表默认每页 50 条，最多 100 条。下一页沿用原筛选条件和上次的 `next_cursor`，直到返回 `null`。 |
| `params.from`、`params.to` | UTC RFC 3339 时间，包含起点、不含终点。按当地自然日查询时先转换时区。 |

金额、ATG 数量、单价和倍率均用十进制字符串。写入目标用查询返回的稳定 ID。分组名、池名、邮箱、调用名可以辅助查找，同名时不可任取第一条。

成功响应包含 `request_id` 和 `result`。任务已入队、已预约生效和已生效分别返回 `queued`、`scheduled`、`applied`。目标已符合要求时返回 `unchanged`。需要核实客户当前可用状态时，再查目标空间。

### 让工具查找可用方法

1. `system.info` 返回环境、支持的语言和可进入的空间。
2. `system.methods` 按 `operator_id` 列出该 Key 可用的方法，支持按 `prefix` 筛选。结果标明读写性质、是否支持预览、是否可能产生外部费用。
3. `system.describe` 按空间和方法名返回输入与输出结构、必填字段、枚举、数量限制、所需权限、可用示例和重试规则。工具可只读取本次任务涉及的方法。

```json
{
  "method": "system.describe",
  "params": {"operator_id": "00000000-0000-4000-8000-000000000102", "method": "pool.setListing"}
}
```

## 上架一个模型池

以下示例让一个已有模型池在指定 OEM 首次上架。平台编号以 `101` 结尾，OEM 以 `102` 结尾，池以 `201` 结尾。实际使用时从查询结果取完整编号，每次正式写入分别发送 `Idempotency-Key`。

### 1. 检查模型和影响范围

```json
{
  "method": "pool.check",
  "params": {
    "operator_id": "00000000-0000-4000-8000-000000000101",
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
| 设置路由 | `route.save` 按 `model_id` 绑定供应商模型、选择策略。池转发方式为 `direct` 或 `standard`，单个模型还可用 `inherit` 跟随池。 |
| 核对价格 | `price.get` 查看已含倍率的实际 ATG 单价、单位、上下文档位、计费模板、价格来源和生效计划。新模型缺少可靠报价时明确报告，禁止猜价。 |
| 检查发布范围 | `model.check` 核实具体模型，`pool.check` 核实整池。对已授权、已上架的池新增可用模型，原有经营方也可能直接获得该模型。 |

平台统一设价。调整池倍率时保留单独定价的模型。需要改回跟随时明确指定模型。若任务只允许影响一个 OEM，而共享池的价格或成员变更会波及其他经营方，先返回影响清单，保留共享池原配置。

例如，预览某池的跟随倍率调至 0.75。这里的版本取自池的定价记录。预览应列出调价前后各计费项的实际单价、保留单独定价的模型、缺少报价的模型及受影响的经营范围。

```json
{
  "method": "price.setPoolMultiplier",
  "params": {
    "operator_id": "00000000-0000-4000-8000-000000000101",
    "pool_id": "00000000-0000-4000-8000-000000000201",
    "multiplier": "0.75",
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
    "operator_id": "00000000-0000-4000-8000-000000000101",
    "pool_id": "00000000-0000-4000-8000-000000000201",
    "buyer_id": "00000000-0000-4000-8000-000000000102",
    "enabled": true,
    "expected_version": 0,
    "dry_run": true
  }
}
```

`buyer_id` 是收到授权的直属下级。`expected_version` 取该池对该下级的授权版本。预览只包含本次指定的目标。核对影响后去掉 `dry_run` 并正式提交。其他下级的授权保持原样。

### 3. OEM 在本空间上架

先用 OEM 的 `operator_id` 调用 `pool.get`。确认上级授权已生效，检查当前上架状态、`listing_version` 和待生效计划。示例中上架版本为 0，且没有预约。

```json
{
  "method": "pool.setListing",
  "params": {
    "operator_id": "00000000-0000-4000-8000-000000000102",
    "pool_id": "00000000-0000-4000-8000-000000000201",
    "enabled": true,
    "expected_version": 0
  }
}
```

```json
{
  "request_id": "00000000-0000-4000-8000-000000000003",
  "result": {"status": "applied", "listing_enabled": true, "listing_version": 1}
}
```

首次授权、上架满足条件可立即生效。后续调整按后台规则填写 `effective_at`。撤销授权和下架分别对原方法传入 `enabled: false`。最后在 OEM 空间调用 `pool.check`，检查营业开关、有效授权、上架状态和实际可用模型数。

跨空间的两步各自生效。若授权成功、上架失败，汇报已完成的授权及失败原因，修复后只补办上架。不能自动撤销已经成功的授权。

## 多语言内容

维护两类内容。分组名称由同组所有池共享，模型池简介只属于指定池。模型池名称、公开模型调用名、供应商模型名、协议标识和价格数值保持原样。公开模型没有独立介绍字段。

| 对象 | 读取 | 写入 | 字段 |
| --- | --- | --- | --- |
| 分组 | `group.get` | `group.updateNames` | `group_id`、`names`，各语言名称最多 80 个字符 |
| 模型池 | `pool.get` | `pool.updateDescriptions` | `pool_id`、`descriptions`，各语言简介最多 1,000 个字符 |

读取时分别返回原文、已保存的各语言文本和版本。工具根据缺失的语言自行生成译文。支持 `zh` 中文、`en` 英语、`ja` 日语、`ru` 俄语、`hi` 印地语、`ms` 马来语、`th` 泰语。品牌名按需保持原文。

```json
{
  "method": "group.updateNames",
  "params": {
    "operator_id": "00000000-0000-4000-8000-000000000101",
    "group_id": "00000000-0000-4000-8000-000000000301",
    "expected_version": 2,
    "mode": "fill_missing",
    "names": {"zh": "图像生成", "en": "Image generation", "ja": "画像生成"}
  }
}
```

```json
{
  "method": "pool.updateDescriptions",
  "params": {
    "operator_id": "00000000-0000-4000-8000-000000000101",
    "pool_id": "00000000-0000-4000-8000-000000000201",
    "expected_version": 7,
    "mode": "fill_missing",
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
  "result": {"status": "applied", "version": 8, "updated_locales": ["en"], "skipped_locales": ["zh"]}
}
```

默认 `fill_missing` 只补空缺，`replace` 只覆盖明确传入的语言。未提交的语言始终保留。切换显示语言时依次使用所选语言、英语、原文。回退得到的显示值不计作已翻译。人工编辑同样保留其他语言，改分组名不改变组内池的归属。

批量维护使用 `group.batchUpdateNames` 或 `pool.batchUpdateDescriptions`。在 `params` 传入一次 `operator_id` 和 `mode`，在 `items` 数组中逐项传入对象 ID、`expected_version` 和语言映射。按稳定 ID 合并同一分组的任务，避免对组内每个池重复翻译组名。

## 删除供应商密钥

有删除权限的工具可以完成预览和删除两步。先按 `connection_id` 核对对象，尤其注意同一供应商可能存在多把密钥。

```json
{
  "method": "supplier.previewDelete",
  "params": {
    "operator_id": "00000000-0000-4000-8000-000000000101",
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
    "operator_id": "00000000-0000-4000-8000-000000000101",
    "connection_id": "00000000-0000-4000-8000-000000000401",
    "confirmation_token": "<本次预览返回的确认值>"
  }
}
```

提交时重新核对密钥、关联模型、路由和在途依赖。成功后移除本系统内该连接、密钥、关联的供应商模型和路由。保留公开模型、历史调用及账单。供应商网站上的原始密钥仍由供应商管理。删除后用 `model.check` 复核受影响模型。

## 经营与财务

### 登记供货

平台向直属经营方供货，或 OEM 向自己的渠道供货。下面的请求仅预览。实际登记依据已核实的线下收款凭证，使用双方约定的交付量。

```json
{
  "method": "supply.register",
  "params": {
    "operator_id": "00000000-0000-4000-8000-000000000101",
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

### 收款和客户资产

| 任务 | 关键参数和结果 |
| --- | --- |
| 登记零售收款 | `receipt.register` 传 `order_id`、`reference`、`currency`、`amount`、`paid_at`，可附 `note`。以返回的订单、交付及异常状态判断结果。 |
| 处理异常 | `receipt.supplement` 对已核实按时付款且符合条件的原单补交付一次。`receipt.resolve` 登记其他异常的外部处理结果。两者均指定异常记录 ID 和原因。 |
| 赠送或补偿 | `gift.issue` 传 `customer_id`、`quantity`、`kind` 和 `reason`。类型为 `gift` 或 `compensation`，发放扣本方库存。直属渠道的外部发放余额仍按经营方管理 API 的原规则处理。 |
| 核实扣费 | `request.get` 查询请求的原扣、冲正和净额。更正时使用 `request.correctCharge` 关联原请求，保留资金来源和历史。 |
| 办理佣金提现 | 通过 `payout.list` 确认申请，有权者使用 `payout.destination` 核对收款资料。用 `payout.decide` 据实登记处理状态和备注。 |

线下收款、供货及付款登记均不会向银行发起转账。HTTP 成功只说明该次操作已受理或完成。核对业务结果时读取交付状态、实际入账量及对应业务编号。

### 导出前先查数量

```json
{
  "method": "export.preview",
  "params": {
    "operator_id": "00000000-0000-4000-8000-000000000102",
    "kind": "requests",
    "from": "2026-12-01T00:00:00Z",
    "to": "2026-12-02T00:00:00Z"
  }
}
```

```json
{
  "request_id": "00000000-0000-4000-8000-000000000006",
  "result": {"kind": "requests", "record_count": 1286, "over_limit": false, "can_export": true}
}
```

明细类型包括 `orders`、`payments`、`requests`、`procurement`、`ledger`，由经营空间及权限决定可选项。明细为零时无需生成文件。超过 10 万条时 `over_limit` 为 `true`，请缩短期间。预览不创建导出任务。

经营报表使用 `financial`，支持 `filter` 中的 `subject_id`、`pool_id`、`model_id`、`currency`、`provider`。预览分别列出调用次数、收支明细数量等。即使当期没有交易，仍可导出库存和客户等汇总。原币收支分币种统计。

用相同的期间和筛选条件提交 `export.create`，按返回的任务 ID 查询 `export.get`。文件就绪后用 `export.download` 下载，最终 CSV 数据行数以任务的 `row_count` 为准，不含表头。

## 方法索引

下面按管理后台的业务列出 v1 范围。空间类型、营业状态、合作关系与授权共同决定能办理的事项。可用 `system.methods` 获取实际可调用的子集。附属方法如文件下载也逐次校验原业务的访问权限。

### 工具与工作台

| 任务 | 方法 |
| --- | --- |
| 环境、空间、方法及字段说明 | `system.info` · `system.methods` · `system.describe` |
| 工作台、查找业务对象、操作记录 | `overview.get` · `reference.list` · `audit.list` · `audit.get` |
| 平台运营 Key 的范围与生命周期 | `adminKey.list` · `adminKey.get` · `adminKey.create` · `adminKey.update` · `adminKey.disable` · `adminKey.enable` · `adminKey.rotate` · `adminKey.revoke` |

### 模型与技术运营

| 任务 | 方法 |
| --- | --- |
| 外部数据同步，分别管理 Bifrost 和 models.dev | `source.list` · `source.sync` · `source.setInterval` · `directory.list` · `directory.get` |
| 查询和配置供应商连接、更新密钥、发现模型、实际验证 | `supplier.list` · `supplier.get` · `supplier.create` · `supplier.update` · `supplier.discover` · `supplier.verify` |
| 核对并删除连接和关联资源 | `supplier.previewDelete` · `supplier.delete` |
| 供应商模型及能力 | `supplierModel.list` · `supplierModel.get` · `supplierModel.save` · `supplierModel.batchSave` |
| 分组、原名和翻译 | `group.list` · `group.get` · `group.create` · `group.rename` · `group.updateNames` · `group.batchUpdateNames` |
| 模型池、分组归属、转发方式及简介 | `pool.list` · `pool.get` · `pool.create` · `pool.update` · `pool.copy` · `pool.delete` · `pool.updateDescriptions` · `pool.batchUpdateDescriptions` |
| 公开模型、能力、启停、归档和恢复 | `model.list` · `model.get` · `model.batchCreate` · `model.update` · `model.setEnabled` · `model.archive` · `model.restore` |
| 路由、策略及可用性 | `route.list` · `route.get` · `route.save` · `model.check` · `pool.check` |
| 调用价格、模板、上下文档位及倍率 | `price.list` · `price.get` · `price.setPoolMultiplier` · `price.setModel` · `price.followPool` |
| 按池授权、撤销、上架及下架 | `pool.setAuthorization` · `pool.batchSetAuthorization` · `pool.setListing` · `pool.batchSetListing` |
| 调用、扣费冲正和异常任务 | `request.list` · `request.get` · `request.correctCharge` · `job.list` · `job.get` · `job.redrive` |

批量授权的 `targets` 逐项指定 `pool_id`、`buyer_id` 和 `expected_version`。批量上架只处理当前经营空间，目标项省略 `buyer_id`。两者均明确传入 `enabled`。批量操作按目标返回新增、变更、跳过或错误及原因。预览结果列出影响范围，正式提交仍重新校验。复制模型池可复用池内模型和路由，价格、授权和上架需分别核对。

### 客户、库存与收款

| 任务 | 方法 |
| --- | --- |
| 搜索客户、客户工作台、直属邀请入口 | `customer.list` · `customer.get` · `customer.invitation` |
| 赠送与服务补偿 | `gift.list` · `gift.issue` |
| 管理直属渠道的经营方管理 Key | `partnerKey.list` · `partnerKey.create` · `partnerKey.rotate` · `partnerKey.revoke` |
| 订单、收款登记、异常补交付或结案 | `order.list` · `order.get` · `receipt.register` · `receipt.exceptions` · `receipt.supplement` · `receipt.resolve` |
| 库存、采购入库、对下供货与冲正 | `inventory.get` · `supply.incoming` · `supply.list` · `supply.register` · `supply.proof` · `supply.reverse` |
| 收款方式、币种、阶梯折扣、提现起点及试算 | `sales.get` · `sales.save` · `sales.quote` |
| 佣金提现申请、收款资料和办理 | `payout.list` · `payout.destination` · `payout.decide` |
| 客户及下级发票、开票说明 | `invoice.list` · `invoice.get` · `invoice.setInstructions` · `invoice.issue` · `invoice.reject` · `invoice.void` |
| 我方收票、申请、重开 | `purchaseInvoice.list` · `purchaseInvoice.request` · `purchaseInvoice.requestReplacement` |
| 票据附件、私有凭证 | `invoiceFile.list` · `invoiceFile.upload` · `invoiceFile.download` · `invoiceFile.delete` · `evidence.upload` · `evidence.download` |
| 资产账户、记账流水、历史单据 | `ledger.accounts` · `ledger.journals` · `history.list` |

### 推广与经营分析

| 任务 | 方法 |
| --- | --- |
| 邀请奖励、KOL 门槛、分佣规则及客户推广资格 | `promotion.getPolicy` · `promotion.setPolicy` · `promotion.grantKOL` · `promotion.setStatus` |
| 活动与佣金查询 | `campaign.list` · `commission.list` |
| 经营报表、原币收支和调用统计 | `report.summary` · `report.financial` |
| 供应商实际成本登记和更正 | `supplierCost.list` · `supplierCost.register` · `supplierCost.update` |
| 导出数量预览、生成、查进度和下载 | `export.preview` · `export.create` · `export.list` · `export.get` · `export.download` |

### 组织与设置

| 任务 | 方法 |
| --- | --- |
| 下级经营方、开通或邀请首位负责人 | `operator.list` · `operator.get` · `operator.create` · `operator.inviteOwner` |
| 人员和权限、营业设置 | `staff.list` · `staff.invite` · `staff.setMembership` · `business.get` · `business.set` |
| 品牌或渠道外观、Logo | `appearance.get` · `appearance.save` · `appearance.uploadLogo` · `appearance.downloadLogo` |
| 品牌域名 | `domain.list` · `domain.register` · `domain.verify` · `domain.enable` · `domain.disable` |
| 合作合同 | `contract.list` · `contract.upload` · `contract.download` |
| 停业、退出和客户接管 | `exit.notify` · `takeover.list` · `takeover.begin` · `takeover.refresh` · `takeover.execute` · `takeover.cancel` |
| 业务限制与调整 | `restriction.list` · `restriction.create` · `restriction.update` |
| 站内通知、未读统计及发送 | `notice.list` · `notice.unreadCount` · `notice.read` · `notice.readAll` · `notice.announce` |
| 邮件服务、发送测试邮件 | `mail.get` · `mail.configure` · `mail.test` |

上传文件时沿用同一地址，使用 `multipart/form-data`，`request` 字段放完整 JSON 请求，`file` 字段放原始文件。下载成功返回文件流和 `X-Request-ID`，失败返回 JSON。私有内容只在有对应单据和附件权限时可读。

## 异常与重试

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
| 400 | `invalid_params` | 按字段提示和 `system.describe` 修正。 |
| 401 / 403 | `invalid_admin_key` / `forbidden` | 核对环境、Key、执行空间及具体操作权限。 |
| 404 | `not_found` | 在已授权的空间内重新查找对象。 |
| 409 | `version_conflict` | 重新读取并比较差异，保留人工修改。 |
| 409 | `idempotency_conflict` | 同一个幂等编号已用于不同内容，先核实原操作。 |
| 409 | `supplier_connection_delete_preview_changed` | 密钥或关联配置变化，重新预览后核对影响。 |
| 409 | `supplier_connection_delete_in_use` | 请求或视频结果仍依赖该密钥，处理完毕后再预览。 |
| 409 | `insufficient_sales_capacity` | 本方可售库存不足，核对库存和预留。 |
| 429 / 503 | `rate_limited` / `service_unavailable` | 仅对允许重试的结果退避重试，遵循返回的等待时间。 |

发生超时或网络中断，沿用原空间、原方法、原参数和原幂等编号查询或重试。不得用新编号重复发放、登记、扣费或发起供应商验证。确认原操作未成功且决定改变内容时，为新操作生成新编号。创建或轮换密钥时，明文只在首次成功交付时返回，列表和操作记录不提供明文。
