# TokenHub

TokenHub 用 ATG 结算模型服务。平台管理模型、定价、供货和经营报表，OEM 和渠道从库存向客户发放 ATG。客户可通过网页或模型 Key 使用服务。

- [业务规则和验收路径](docs/product-spec/TokenHub产品说明书.md)
- [API 说明](backend/openapi/README.md) · [OpenAPI 3.1](backend/openapi/tokenhub.json)
- [界面规范](DESIGN.md)
- [KVoucher 与 GKash 接入经验及签名自测](docs/KVoucher.md)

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

`migrate` 先核对迁移校验和，再安装平台、首个 TokPath OEM 和同一位负责人。未预置客户、库存、上架模型或供应商。首次登录后按[验收路径](docs/product-spec/TokenHub产品说明书.md#从零验收)完成经营配置。邮箱注册和找回密码需要可用的 SMTP，Google 登录可选。

| 入口 | 用途 |
| --- | --- |
| [本机主页](http://localhost:9080) | 零售站和经营工作台 |
| `/api/v1/` | 浏览器同源业务接口 |
| `/api/partner/v1` | 平台直属渠道的管理接口 |
| `/v1/`、`/v1beta/models/` | 模型调用与客户查询 |
| `/healthz`、`/readyz` | 进程存活和依赖就绪 |

## 域名和经营空间

本机和[测试站](https://test.tokpath.com)可以使用一个域名。`TOKENHUB_INTERNAL_HOST` 留空时，首页归首个 OEM，员工登录后可选择已获授权的空间。其他 OEM 使用各自核准的域名。

正式环境分开设置入口。先在外层 Caddy 准备 `inner.tokpath.com` 的 HTTPS 站点、证书和回源，再将 `TOKENHUB_INTERNAL_HOST` 设为该主机名。`TOKENHUB_OFFICIAL_HOST` 保持 `www.tokpath.com`，`TOKENHUB_PUBLIC_BASE_URL` 和 `TOKENHUB_WEB_ORIGIN` 使用其 HTTPS 地址。域名按原 Host 进入同一正式栈，参考 [Caddy 配置](deploy/caddy-inner.tokpath.com.caddy)。先核验两个主机的证书、登录、空间和模型 Key 边界。测试发布脚本不会装载正式站配置。

直属渠道迁移期间使用 `TOKENHUB_LEGACY_PARTNER_HOST=true`。原 www 地址能识别直属渠道的管理 Key 和模型 Key，凭据留在同一服务内校验。渠道切换到内部域名后改为 `false`。OEM 客户继续使用本品牌域名。

## 升级和维护

- 平台原有直属零售客户迁至首个 OEM。保留客户编号、登录凭据、模型 Key、可用额度及历史关系。平台直属渠道的归属和接口身份保持不变。
- 新版按发放扣库存。首次迁移根据已发未用额度及下级持有库存一次性计算期初数量，保留 `atg_opening_stock` 明细。新 OEM 补货后再售卖，已有客户调用不依赖补货。
- 迁移前先停止旧版本写入，等待在途请求结束，核查未结订单、预留、货币余额及佣金。存在无法安全转换的款项会中止迁移。数据库结构、首个 OEM、客户归属和库存变更一次提交，重复执行不重复发放。已提交后使用兼容版本修复，不能把旧写入服务接回新版库。
- 测试部署在构建后仅为首次切换暂停本测试栈 API 和 worker。确认事务回滚才重启原容器。无需清库或重建对象桶。
- 普通模型请求诊断记录压缩保留七天，上传附件只留排查信息。临时结果有独立读取期限。应用密钥、商户密钥、客户请求和真实凭证不得进入 Git。
- 备份组件为可选配置。测试与正式环境均不默认启用定时备份。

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
