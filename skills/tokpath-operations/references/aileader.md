# 按需同步 Aileader 目录

工具用两把不同经营空间的运营 Key，按确认的池逐批执行。它不会签发 Key、充值、主动推理或清空模型。每次在新的私有工作目录中准备材料。同一批中断重跑要沿用原目录和凭据。

## 准备权限和文件

- 平台需要 `group.list/create/updateNames`、`pool.list/create/update/updateContent/check/setAuthorization`、`supplier.list/create`、`supplierModel.list/get/batchSave/save`、`model.batchCreate/update/check/setEnabled`、`price.list/get/setModel/setPoolMultiplier`、`route.list/save`。只换专属线路时平台仅需其中的查询和 `route.save`。需要人工复查时额外授予对应的查询方法。
- OEM 只需 `pool.list`、`pool.get`、`pool.setListing`。两把 Key 都要能用 `system.info` 和 `system.describe`。专属池检查只读 OEM 的池列表。用完在原经营空间后台撤销临时 Key。
- `platform.key` 和 `oem.key` 各放一把运营 Key。`supplier-keys.json` 是以来源池完整原名为键、对应供应商 Key 为值的对象。由获授权的人员在供应商后台查找或创建，每把都要检查所属池。三份文件仅限当前用户读取，不放入 Git、命令参数、截图或日志。正式凭据不能用于测试站。
- 以下命令在项目根目录执行。Python 3.9 及以上，无第三方 Python 依赖。采集页面可复用项目 web 的 Playwright 和已安装的浏览器。设置 `WORK` 指向项目外的私有目录。

```sh
umask 077
tool=skills/tokpath-operations/scripts
PLAYWRIGHT_BROWSER_CHANNEL=chrome node "$tool/aileader_capture.mjs" "$WORK/prices.json"
python3 -B "$tool/aileader_catalog.py" "$WORK/prices.json" > "$WORK/normalized.json"
python3 -B "$tool/aileader_catalog.py" "$WORK/prices.json" --new-mapping test > "$WORK/mapping.new.json"
```

采集器会打开独立窗口。手动登录，切换中文并打开模型价格页后，在终端按回车。采集只读取页面上的分组、池、说明和表格。已有脱敏快照时可跳过浏览器。快照格式为 `{"families":["示例 1 个分组"],"rows":[{"family":"示例","pool":"池 A","summary":"0.5× 1 个模型","notes":"服务限制","table":[["表头"],["数据行"]]}]}`。`table` 须按中文价目逐格保留完整表头、换行、单位和倍率。

## 复核映射

首次使用时填写模板并另存为 `mapping.json`。生产环境模板参数为 `production`。后续沿用已确认的绑定，比较新模板中的变化。先确认 `platform_id`、`oem_id` 及 `protected.operator_id`、`protected.pool_id`。不要把跨环境 ID 混用。

| 字段 | 含义 |
| --- | --- |
| `groups`、`pools` | 用当前完整原名作为唯一键。复用时填写 `group_id`、`pool_id`、`connection_id`。确认源池改名、拆分、已有客户 Key 绑定后才能重用 ID。没有指定 ID 时只按唯一同名匹配。 |
| `names`、`descriptions` | 填写 zh、en、ja、ru、hi、ms、th 七种译文。保留人工译文及真实规格、质量与用途限制。人工复核后会整体替换。不得出现供应商名称、域名或内部编号。 |
| `family`、`connection_name`、`adapter` | 上级来源分组、内部连接名和主协议。检查供应商原生接口和部署地址。现有连接的地址、开头和末尾必须一致，不能只凭倍率认定为同一条线路。 |
| `overrides` | 按精确模型名覆盖 `adapter`、`operations`、`streaming_operations`、`native_protocols`。默认文本使用 Chat 与 Responses 并支持流式，按张生图使用生成和编辑。确认实际支持范围，有差异时明确缩小。额外直转接口只在相同地址与 Key 验证后填写。 |
| `paused`、`resume`、`disable` | 均为调用名数组。跳过、恢复已确认可开的旧模型、停用明确移除或主动暂停的模型。缺目录、未知计费事件不会自动触发下架。停用前另查在途请求和替代线路。 |
| `hold_mirror` | 供应商整池异常时，在对应池填布尔值 `true`，同步会跳过该池的镜像变更，防止批量重跑时重新上架。已上架的池另在 OEM 下架并核实生效。原连接及专属池的独立路由保留。恢复后先复测，再改为 `false` 并重新预览。 |
| `update_capabilities`、`follow_routes` | 逐个批准修改非共享供应商模型能力、解除已有手工的公开能力限制。共享连接有冲突时另外配置连接，不修改原共享项。 |

工具以 `¥` 实际数值乘 100 得到 ATG，保留原计量单位。显示倍率只展示一次，参考美元价另存于来源快照。核对个人优惠、工作日、上下文分档、缓存读写和图片规格。尚未确认独立收费事件的按次服务、无法识别的规格差异留待审核。平台的手工价、活动和待生效变更应在写入前逐项核实。

## 预览、执行和重入

```sh
set -- --mapping "$WORK/mapping.json" --snapshot "$WORK/prices.json" \
  --keys "$WORK/supplier-keys.json" --platform-key "$WORK/platform.key" \
  --oem-key "$WORK/oem.key" --state "$WORK/state"
python3 -B "$tool/aileader_sync.py" "$@" --pool '池 A'
python3 -B "$tool/aileader_sync.py" "$@" --pool '池 A' --apply "$DIGEST"
```

可重复指定 `--pool`。先预览，读出私有差异文件。检查目标环境、池、受影响的启用 Key 数、原路由、单价、翻译、启停和授权，记录暂缓项。需要核实共享关系时查 `supplierModel.get.routes`。应用只接受本次确认的完整摘要 `DIGEST`。工具重新读取目录和版本，平台与 OEM 分别使用各自的写入权限。只创建缺失项，按供应商、模型、路由、价格、启用、授权、上架顺序推进。普通同步不会修改专属池。

每个写入先由服务器预览，提交前保存幂等编号。遇到网络中断时先核实状态，再用同一状态目录重新预览。已提交但尚未确认的新增模型可能保持停用，核对创建记录后再加入 `resume`。已预约的动作等到生效后重新预览，继续补齐剩余启用和上架。版本冲突或范围变化时不要直接换编号强推。发生问题时按原 ID 和最新版本恢复对应配置，保留历史调用、账单和客户 Key。

## 专属池换线

仅在已完成普通池核对后，另用 `--protected` 替代 `--pool`。该路径只允许写入 `route.save`。先核实供货规格、能力、可用性、流式和限制，再将相应池的 `quality_approved` 置为 `true`。`protected.routes` 以专属池调用名为键，值是按优先顺序排列的来源池原名数组。精确模型名须相同，上游包含高峰时段在内的最高倍率不得超过 1。图片单价以 `max_atg_per_image` 为上限。无法确认的调用名列入 `hold`，保留原绑定。

核对渠道只获授权该池、`multiplier` 与其实际服务价倍率一致、所有启用模型均已覆盖。可将基线预览的 `price_digest` 固定在 `protected` 中再预览。每笔换线传 `keep_price_version`，结束后再次核对全部分项和价格摘要。临时联调授权及其回收按用户批准范围另行办理。

专属池预览会分别记录渠道与指定 OEM 的授权和上架状态。即使某一方已撤权，仍有效的历史上架记录也会计入服务端影响范围。工具不会因此恢复授权。若存在预约变更，先等状态稳定再重新预览。遇到范围冲突时，核实实际涉及的经营方，不要省略范围检查。

最后分别核实 `pool.check`、客户目录、售卖范围、价格、授权及真实业务的调用结果。运行 `python3 -B -m unittest discover -s "$tool" -p 'test_aileader.py'` 可离线验证解析和重放保护。
