# 调用约定与模型操作

## 请求与凭据

| 环境 | POST 地址 |
| --- | --- |
| test | `https://test.tokpath.com/api/admin/v1` |
| production | `https://inner.tokpath.com/api/admin/v1` |

使用 `Content-Type: application/json`，`Authorization: Bearer <运营 Key>`。不要跟随重定向。请求体只放 `method` 和 `params`。成功读 `result`，错误读 `error.code` 和顶层 `request_id`。所有实际写入和外部操作使用 `Idempotency-Key: <新 UUID>`。支持 `task_ref` 时用相同的非敏感任务标识串起多个步骤。不在请求中传身份覆盖参数。不要把私有数据发到外部翻译网站。

首次查询 `system.info`，核对后查询 `system.methods` 和 `system.describe`。列表按 `next_cursor` 原样翻页，保留筛选条件、Key 和环境。如果缺少某方法，提供需要开通的方法名。不要假定该环境具备所有能力。

## 从接入到客户可用

| 步骤 | 查证和执行 | 完成标准 |
| --- | --- | --- |
| 选中对象 | `group.list`、`pool.list`、`model.list`、`model.get` | 按稳定 ID 确认正确池。重名时列出候选，不用译名猜 ID |
| 供应商 | `supplier.list`、`supplier.get`、`supplierModel.list` | 核对连接 ID、Base URL、脱敏首尾、协议、上游调用名。仅在有明确授权时读取外部目录或付费测试 |
| 补齐资源 | `supplierModel.save` 或 `supplierModel.batchSave`，按需 `group.create`、`pool.create` 和 `model.batchCreate` | 先排除重复，确认是否存在可恢复的归档记录。按分组和模型池落实译文 |
| 路由 | `route.list`、`route.get`、`route.save`，`model.check` | 保留仍在用的绑定。检查实际可用协议和能力、主协议和已验证的额外直转接口、上游型号和路由版本 |
| 价格 | `price.get`、`price.setPoolMultiplier`、`price.setModel`、`price.followPool` | 验证各能力和计费单位、上下文档位、缓存、跟随或单独调价、生效时间和未定价项。未获调价授权时只报告差异 |
| 授权 | 平台用 `pool.get` 和 `pool.setAuthorization` | 按 `buyer_id` 和授权版本核对指定下级。复查现在生效和预约状态 |
| 上架 | 指定零售空间用 `pool.get` 和 `pool.setListing` | 更换对应空间 Key 并重新核对 `system.info`。复查 `pool.check` 的可用数、异常和经营开关 |

办理前先取 `system.describe`。以其 `version_source` 和输入字段为准，池版本、价格版本、路由版本、授权和上架版本互不代用。可预览的写入先预览。根据 `impact` 对照授权的下级清单。`allowed_affected_operator_ids` 不能传空数组。对多个目标使用接口支持的批量方法，同一批不得重复同一对象。

移除单个公开模型用 `model.archive`，恢复用 `model.restore`。若用户明确要求删除供应商密钥，按运营手册走 `supplier.previewDelete` 和 `supplier.delete` 的专用确认流程。核实连接、在途依赖、受影响的供应商模型和剩余路由。仅在受控内存中传递预览的 `confirmation_token`，不把确认值贴进聊天。普通脚本的脱敏输出不能用于这项操作。

## 排查调用

先分清 HTTP 追踪号和模型请求号。`request.get` 传后者。`request.list` 在本空间按客户、Key、池、来源、状态和时间筛选。经营方只能查看本方调用，平台审计权限另算。客户扣费读 `net_charged_atg`，同时核对 `components` 和 `unmeasured`。看上游质量时按相同模型、能力和流式模式比较 `report.supplierQuality` 的 `rows`。分母为上游尝试次数。不要用它计算客户调用笔数或断言模型真伪。
