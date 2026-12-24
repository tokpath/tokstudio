# TokenHub

TokenHub 用 ATG 结算模型服务。平台管理模型、定价、供货和经营报表，OEM 和渠道从库存向客户发放 ATG。客户可通过网页或模型 Key 使用服务。

- [业务规则和验收路径](docs/product-spec/TokenHub产品说明书.md)
- [经营方管理 API 接入手册](docs/product-spec/TokenHub经营方管理API接入手册-v1.md) · [用户 API 接入手册](docs/product-spec/TokenHub用户API接入手册-v1.md)
- [平台运营 API 接入手册](docs/product-spec/TokenHub平台运营API接入手册-v1.md)
- [API 说明](backend/openapi/README.md) · [OpenAPI 3.1](backend/openapi/tokenhub.json)
- [界面规范](DESIGN.md)
- [KVoucher 与 GKash 收款配置及签名自测](docs/KVoucher.md)

## 运行方式

Next.js 负责网页。Go API 和 worker 共用 Bifrost SDK、PostgreSQL 16、Redis 7 和私有 MinIO 或 S3。Caddy 同源代理浏览器和模型接口。交易、库存、余额和扣费以 PostgreSQL 为准。Redis 承载短期验证和协调，对象桶保存临时结果及业务附件。

首次启动前保留已有 `.env` 和软链接。只有新环境需要复制样例。

```sh
test -e .env || test -L .env || cp .env.example .env
```

填写 `TOKENHUB_APP_KEY`、初始负责人邮箱和密码、品牌及主体名称。为数据库、对象存储和指标端点设置独立凭据。加密密钥至少 32 字符，API、worker 与迁移进程共用。已有环境不要更换密钥。

```sh
docker compose up --build -d
docker compose ps
curl --fail http://localhost:9080/readyz
```

`migrate` 先核对迁移校验和，再安装平台、首个 TokPath OEM 和同一位负责人。未预置客户、库存、上架模型或供应商。首次登录后按[验收路径](docs/product-spec/TokenHub产品说明书.md#从零验收)完成经营配置。客户邮箱验证和员工邀请需要可用的 SMTP。

| 入口 | 用途 |
| --- | --- |
| [本机主页](http://localhost:9080) | 零售站和经营工作台 |
| `/api/v1/` | 浏览器同源业务接口 |
| `/api/admin/v1` | 单一经营空间的运营工具，限管理域名或独立测试站 |
| `/api/partner/v1` | 平台直属渠道的管理接口 |
| `/v1/`、`/v1beta/models/` | 模型调用与客户查询 |
| `/healthz`、`/readyz` | 进程存活和依赖就绪 |

## 与 Edu 共用 Casdoor

在 `auth.tokpath.com` 的 `tokpath` 组织下为测试和正式环境分别建立独立应用。使用普通应用（关闭 Shared），开启组织会话与自动登录，使用授权码、PKCE S256 和 RS256 签名的 ID token。不要复用 Edu 的客户端密钥。认证代理需放行对应应用的登录、注册和应用信息读取，以及授权、换码和 JWKS 端点。

每个应用仅登记本环境的固定回调。测试使用 `https://test.tokpath.com/api/v1/auth/casdoor/callback`，正式使用 `https://www.tokpath.com/api/v1/auth/casdoor/callback`。回调基于 `TOKENHUB_WEB_ORIGIN`。内部和 OEM 登录通过一次性票据回到发起登录的已启用域名，无需通配符。代理应保留原始 Host，避免记录授权码、票据和邀请链接。

在对应服务端的 `.env` 同时配置 `TOKENHUB_CASDOOR_ISSUER=https://auth.tokpath.com`、`TOKENHUB_CASDOOR_CLIENT_ID` 和 `TOKENHUB_CASDOOR_CLIENT_SECRET` 后重新创建服务。配置不完整会拒绝启动。全部留空时沿用本地认证。启用后所有品牌一起切换，原本地会话失效。验证 `/api/v1/public/context` 的 `casdoor` 为真，再分别验证首次开户、再次登录、员工邀请、无权访问及跨品牌隔离。

切换前确认 SMTP 可用、平台初始负责人仍有生效的 owner 权限，原经营人员已改掉初始密码并记得当前密码。切换不会自动绑定或删除既有账号。新员工从邀请邮件进入，新客户按品牌独立开户。详见[日常入口](docs/product-spec/TokenHub产品说明书.md#日常入口)。

原经营人员从内部工作台的 `/login` 选择「经营人员使用 Casdoor 登录」，单域名测试环境使用测试站。首次返回后核对当前 Casdoor 账号，在 10 分钟内输入原经营人员邮箱和密码，点击「确认绑定并登录」。不向原邮箱发验证码，不要求两个邮箱相同。每个 Casdoor 账号只能绑定一名经营人员，同一人员的全部经营空间和权限一并保留。绑定后原密码及旧会话失效，后续通过 Casdoor 登录和找回密码。已关联客户身份的 Casdoor 账号仍可另行绑定本人的经营人员身份。

官网原客户首次通过 Casdoor 登录时，填写原账户当前已验证的邮箱，输入邮件中的专用验证码并确认绑定。此流程只在官方零售入口提供，测试环境使用对应的测试域名。绑定不要求开放新注册，邀请码不会改变原经营归属。同一品牌内，一个 Casdoor 身份只能关联一个客户，已绑定的客户不能换绑。无法使用原邮箱时，请先联系运营人员核验，避免另行开户。

正式切换前确认生产备份可恢复。在测试站核对 `casdoor_account_linking` 与 `casdoor_staff_linking` 均为真。核对绑定前后的客户 ID、经营方、余额、原有模型 Key 和调用历史，以及经营人员 ID、可用空间和角色。退出后再次选择相同身份登录应直接回到原账户。分域名部署时，只有内部工作台开放原经营人员绑定。

应急密码入口只适用于尚未绑定 Casdoor 的平台初始负责人。绑定后即使开启此入口，原密码也已失效。需要时将 `TOKENHUB_CASDOOR_EMERGENCY_UNTIL` 临时设为一小时内的 RFC3339 截止时间并重新创建服务。在内部主机 `/login?emergency=1` 使用原密码，单域名测试环境使用官方主机。时间一到会话失效，恢复后清除变量并重新创建服务。不要在故障时移除整个 Casdoor 配置。

## 域名和经营空间

本机和[测试站](https://test.tokpath.com)可以使用一个域名。`TOKENHUB_INTERNAL_HOST` 留空时，首页归首个 OEM，员工登录后可选择已获授权的空间。其他 OEM 使用各自核准的域名。

正式环境分开设置入口。先在外层 Caddy 准备 `inner.tokpath.com` 的 HTTPS 站点、证书和回源，再将 `TOKENHUB_INTERNAL_HOST` 设为该主机名。`TOKENHUB_OFFICIAL_HOST` 保持 `www.tokpath.com`，`TOKENHUB_PUBLIC_BASE_URL` 和 `TOKENHUB_WEB_ORIGIN` 使用其 HTTPS 地址。域名按原 Host 进入同一正式栈，参考 [Caddy 配置](deploy/caddy-inner.tokpath.com.caddy)。先核验两个主机的证书、登录、空间和模型 Key 边界。测试发布脚本不会装载正式站配置。

直属渠道迁移期间使用 `TOKENHUB_LEGACY_PARTNER_HOST=true`。原 www 地址能识别直属渠道的管理 Key 和模型 Key，凭据留在同一服务内校验。渠道切换到内部域名后改为 `false`。OEM 客户继续使用本品牌域名。

### 平台运营 API

登录管理入口，切到目标空间。由本空间负责人在「组织与设置 → 平台运营 API」中为每个工具签发独立凭据。初始安装和升级都不预置运营 Key。生产部署需配置内部管理域名，`TOKENHUB_LEGACY_PARTNER_HOST` 不能开放运营入口。仅作测试时使用测试站凭据。

方法定义在 [adminspec](backend/internal/portal/adminspec/) 中。Go 使用同一份定义检查请求、列出可授权的方法和返回字段说明。修改后运行 `node scripts/refactor-openapi.cjs` 同步 OpenAPI 和接入手册的索引，核对实际办理结果、权限及示例。手册中的隐藏编号引用方法定义的稳定 ID。

供应商目录和推理验证均以 `result.status` 判断业务结果。仅 `verified` 表示推理验证通过。排查时用 `operation_id` 查询脱敏审计，避免重复付费验证。

平台的调用明细导出同时检查导出权限和技术审计权限。运营 Key 另需 `request.list` 才能跨空间导出，`filter.subject_id` 可限定单个经营方。其他导出沿用各自范围。任务按申请时的语言生成 CSV，`sha256` 对应实际下载的原始文件字节。

需要暂停运营工具时，在目标环境把 `TOKENHUB_DISABLE_OPERATION_API=true` 同时应用到 API 和 worker，更新两者再验证运营入口返回 404。员工仍可以在后台停用和撤销凭据。暂停期间，排队的工具导出会因无法复核授权而失败，恢复后核实原任务再申请。原经营方 API、模型调用、人工导出和已经入账的交易不受此开关控制。迁移提交后使用兼容新结构的应用版本恢复，旧版会拒绝未知迁移。

## 收款和汇率

1 USD 对应 100 ATG。平台按实际收到的币种、金额和商定的 ATG 登记供货。OEM 和经营零售的渠道在「销售设置」配置线下收款、USDT 直收或 KVoucher 在线收款。启用营业前核对库存、可用方式和模型上架状态。

USDT 按 1 USDT = 1 USD 计价。其他非美元购买优先采用所选支付渠道在下单前提供的有效汇率。渠道未提供或报价不可用时，使用 [Frankfurter 的免费参考汇率](https://frankfurter.dev/)。线下收款、法币销售试算和佣金提现也用该参考价，无需汇率密钥。

服务端须能通过 HTTPS 访问 `api.frankfurter.dev`。按需获取每美元对应的目标货币金额，按币对缓存，默认一小时后有新请求才刷新。刷新失败时须同时满足获取未满 24 小时、参考日距今未满 7 天，才能沿用原报价。没有有效汇率时仅暂停相关币种的新报价。已锁定的交易、美元业务、ATG 扣费、供货登记和原币报表不受影响。

通用通知入口为 `POST /api/v1/payments/{provider}/notify`，内部路径为 `/v1/payments/{provider}/notify`。没有已注册的验签适配器时返回 404。接入具体渠道须在服务端核实商户归属、付款流水和终态，按需提供查单接口。网页跳转和浏览器声明都不能代替支付凭据。对沙箱重复通知、漏通知、断线、重启、过期与实际迟付均需验收。

### KVoucher 与 GKash

在「销售设置」连接 MYR 商户。每个经营空间单独保存加密凭据。公网回调为 `POST /api/v1/payments/kvoucher/notify/{operatorId}`，独立验签并向 KVoucher 核对订单后交付。未配置时客户看不到该方式。测试站使用沙箱，正式站使用正式商户。配置时不创建渠道订单。详见[配置与排障手册](docs/KVoucher.md)。

TokPath 站点的[公司资料](web/lib/tokpath-site.ts)和[多语言声明](web/components/legal/)用于本品牌客户站。公开入口为 `/legal/terms`、`/legal/privacy`、`/legal/refunds`、`/legal/acceptable-use`、`/legal/cookies` 和 `/legal/contact`。其他 OEM 域名和内部管理域名不展示这套声明。

### USDT 主网直收

每条网络分别启用，填写经营方控制的专用收款地址。不得填写私钥、助记词或代币合约地址。测试环境启用后也会展示真实主网地址。不同环境和其他收款应用应使用不同地址，以免同一笔款项被多个系统认领。

| 方式 | 唯一识别的合约 | Worker 需要访问的服务 |
| --- | --- | --- |
| TRON 主网 TRC20 | [USDT](https://tether.to/en/supported-protocols/) `TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t` | `https://api.trongrid.io`，可用 `TOKENHUB_TRONGRID_API_KEY` 增加查询配额 |
| BNB Smart Chain 主网 BEP20，链 ID 56 | [Binance-Peg BSC-USD](https://bscscan.com/token/0x55d398326f99059ff775485246999027b3197955) `0x55d398326f99059ff775485246999027b3197955` | 默认 `https://bsc-rpc.publicnode.com`，可将 `TOKENHUB_BSC_RPC_URL` 指向支持 `finalized`、`eth_getLogs`、区块及交易回执查询的 HTTPS 节点 |

每条链共享一个查账循环，每个收款地址保存一个进度。首单触发查询。付款期内约每 10 秒查一次，过期后约每分钟核对至第 30 分钟。活跃地址没有待核对订单后约每 10 分钟查迟付款。停用或换址后仍覆盖旧单。测试站向正式站移交前，移除测试站收款方式并确认原地址没有待核验订单、查询进度或异常重试。系统不签名、不归集、不自动转账。

同一经营方内，每个客户同时只保留一笔有效待付款订单。USDT 报价在原价上增加不到 0.01 USDT，增加部分也兑换为 ATG。应付金额优先保留四位小数，四位用完才依次扩展到五位、六位。请一次转入订单显示的精确金额，手续费另付。识别到匹配转账后停止显示收款信息，最终确认成功才入账。

同一网络和收款地址下，完整金额和尾数均从下单起隔离一小时，付款、取消或过期都不会提前释放。比较尾数时先补零至六位，再取小数第三至第六位。节点进度落后、链上确认未完成、凭证待重试或关联异常收款未结案时继续保护受影响的订单，恢复后按原下单时间判断。用尽所有可用尾数时须重新报价。共享地址不能证明付款人身份，金额复用后再按旧单转账仍有错配风险。

TRON 对近期有订单的地址每小时补查前 24 小时，最近 5 分钟由实时查询覆盖。补查继承原区块时间，不延长付款期限。BSC 节点须提供毫秒时间或完整的区块头 mixHash，以及交易回执的完整日志。查询超出节点范围时自动分段，限流或服务故障时保留进度并退避。单笔异常记录在 `atg_usdt_retries`，核验成功并入账后移除。连续三次失败向经营方发送站内提醒。排查时查看 worker 日志、`atg_usdt_wallets` 的实时及补查进度、待重试交易和钱包原始转账，勿直接推进进度或重复发货。

## 升级和维护

- 平台原有直属零售客户迁至首个 OEM。保留客户编号、登录凭据、模型 Key、可用额度及历史关系。平台直属渠道的归属和接口身份保持不变。
- 新版按发放扣库存。首次迁移根据已发未用额度及下级持有库存一次性计算期初数量，保留 `atg_opening_stock` 明细。新 OEM 补货后再售卖，已有客户调用不依赖补货。
- 历史订单、收款、分配、渠道结果、佣金与调整按原单号及单位迁入历史事实表。原已用、撤销和过期部分不会再次发放。外部余额、普通余额、库存与佣金分开对账。客户调用时先用外部额度，新调用不再逐笔计算采购和供应商成本。
- 模型请求及尝试、账务流水及分录、预占及分配、外部流水、销售单、佣金按 UTC 自然月分区。全局幂等键保留在定位表。检查「后台任务异常」中的分区维护结果，月末前应能写入后续月份。
- 普通模型请求诊断记录压缩保留七天，上传附件只留排查信息。临时结果有独立读取期限。应用密钥、商户密钥、客户请求和真实凭证不得进入 Git。
- Compose 的备份组件默认关闭。token 主机另有 `tokstudio-pg-backup.timer`，按服务器时间每日 03:15 生成加密的生产 PostgreSQL 逻辑备份，存放在 `/data/workspace/tokstudio-data/production/backup`，保留约 30 天。通过 `journalctl -u tokstudio-pg-backup.service` 检查结果。恢复时仅在隔离库解密并使用 `pg_restore`。此备份不含对象存储，不提供异地或时间点恢复。

### 首次从旧版切换

1. 核对当前提交、部署目录、Compose 项目名、镜像、环境配置、对象桶、数据库和可用磁盘。保留原有应用密钥和绑定关系。旧迁移按校验和执行，禁止重写。先在隔离库以同一提交运行全新安装、旧库升级与恢复演练。
2. 记录各经营方的库存、已预留及可用数，客户各类资产、外部钱包、佣金、Key 状态和预算、原币单据与历史归属。核对平台池倍率及逐模型生效价，包含独立倍率、手动价、计费单位与上下文档位。首次切换时迁移事务会对比平台定价归属、模型计费配置、价格版本和官方基准，差异会触发回滚。排查旧款项、未完结流程与后台作业。不要通过改余额、删记录或重置迁移标识绕过检查。
3. 构建完成后阻止旧版本新增写入，等待已接收的请求妥善收尾，停止目标应用的 API 和 worker。保留 PostgreSQL、Redis、私有桶和配置。测试站由 [发布脚本](scripts/deploy_token.sh) 按当前库结构决定是否暂停旧容器，判定时等待数据库迁移锁。仅操作该 Compose 项目。
4. 运行同一镜像的 `migrate`。单事务迁入余额、历史、依赖和月分区，执行对账保护。对来源不明、金额不符、冲突关联、未结旧币种义务等应查清后再试。重复运行已成功的迁移不重发余额、佣金或库存。
5. 依次验证新 API、worker、前端版本、`/readyz`、登录、经营方切换、模型列表、Key 与用量、订单及报表。按步骤 2 的同一时间窗口复核金额和 ID。只在迁移提交和对账状态确定后恢复流量。

### 失败时如何恢复

| 当前情况 | 操作 |
|---|---|
| 构建失败或旧版还在提供服务 | 保持原运行容器，检查日志和磁盘，修复后重新构建。 |
| 数据库事务已回滚 | 等迁移锁释放后确认旧结构、原版本及业务数值未变。只有明确处于旧版结构时才重新启动原写入容器。 |
| 提交状态不明 | 保持写入暂停。检查迁移进程、数据库可用性和版本标识。检查本次切换边界时，旧库有 `ledger_grants` 且无 `history_orders`，新库相反。其他组合不能凭一个表推测，须核对迁移清单和校验和。 |
| 迁移已提交，新进程启动失败 | 保留新库，优先重新部署已验证的同一提交，或修复兼容版本后向前恢复。旧写入程序不能接入新库。若另有授权的一次性恢复材料，先在独立库恢复并核对，评估切换后的新增交易，未核实前不覆盖现场。 |

## 验证与发布

使用仓库 `backend/go.mod` 所列 Go 版本和 Node.js 22 或项目支持的更新版本。先装前端依赖，契约生成器也会读取 TypeScript。

```sh
(cd web && npm ci)
make test
make assert-deploy
node scripts/refactor-openapi.cjs --check
node --test backend/openapi/contract.test.cjs
node web/scripts/sync-i18n.mjs --check
(cd web && npm run build && npx playwright test)
```

数据库集成测试只连接隔离的测试实例。将 `TOKENHUB_DATABASE_URL` 和 `TOKENHUB_TEST_DATABASE_URL` 指向该实例。按 `.github/workflows/ci.yml` 的示例提供专用 Redis 和私有测试桶后运行 `make test-integration`。另备模型模拟服务时，可设置 `TOKENHUB_MODEL_MOCK_URL` 后运行 `make test-external`。模拟调用验证协议及结算，真实线路需要独立验收。

推送 `release/v0.1.0` 后，成功的 CI 自动将同一提交发布到 `test.tokpath.com`。新提交会取代尚未发布的旧提交。手动恢复入口同样校验完整提交及 CI。测试与正式部署使用不同的目录、Compose 项目、数据卷和环境文件。正式发布需另行确认。

### 共享主机的存储和测试发布

项目目录位于 `/data/workspace/tokstudio` 和 `/data/workspace/tokstudio-production`。各站将 PostgreSQL、Redis、MinIO、内部 Caddy、Prometheus 和 Grafana 分别挂载到 `/data/workspace/tokstudio-data/test` 和 `/data/workspace/tokstudio-data/production` 下。先确认 `/data` 已挂载并检查原数据目录，禁止用空目录替代缺失的业务数据。正式站沿用自己的发布配置和 `current` 链接。

公共入口由 `/etc/caddy/public/compose.yaml` 单独管理，配置为 `/etc/caddy/public/Caddyfile`，证书和运行状态位于 `/var/lib/caddy-public`。测试发布只更新内网 edge，不写入或重载公共入口。公共配置变更后，先执行 `docker exec caddy caddy validate --config /etc/caddy/Caddyfile`，通过后再执行 `docker exec caddy caddy reload --config /etc/caddy/Caddyfile`。测试 edge 通过 `gashub_gashub` 接收转发，不发布宿主端口。

测试发布在 GitHub Actions 上构建已验证提交的前后端镜像，经校验主机公钥的 SSH 传入数据盘。载入前要求 Docker 盘至少剩 4 GiB，数据盘至少剩 3 GiB；载入后两盘各需至少 3 GiB。成功后在测试数据目录的 `ci-images/` 下保留约 30 天的压缩镜像，移除上次成功发布的测试镜像标签。正式镜像、其他项目和共享构建缓存不参与清理。手工构建仍需 Docker 盘至少剩 6 GiB。
