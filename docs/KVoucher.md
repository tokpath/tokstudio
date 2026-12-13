# KVoucher 自定义订单与 GKash 收款接入手册

本文记录 TokPath 商户接入经验，供恢复通道时使用。示例均为合成数据，无须商户凭据即可运行签名自测。恢复前先在商户后台确认账号模式、可用产品、回调签名及费用规则。

## 范围与入口

- 商户 API 使用 `https://kvoucher.com/api/kv/merchant/v1`。下文的相对路径接在这个地址后。
- [Swagger](https://kvoucher.com/api/kv/merchant/v1/docs) · [签名演练](https://kvoucher.com/api/kv/merchant/v1/playground) · [PDF](https://kvoucher.com/api/kv/b2b-docs-pdf) · [Postman](https://kvoucher.com/api/kv/b2b-postman.json)
- 旧实现可用 `git show c006fbe8:backend/internal/payments/kvoucher.go` 查看。同一提交的 `kvoucher_checkout.go` 记录表单重开协议，`kvoucher_test.go`、`kvoucher_checkout_test.go` 和 `backend/internal/portal/kvoucher_recovery_test.go` 覆盖回调、重试和异常核实。前端可查 `web/components/product/gkash-pay.tsx`、`web/lib/payment-window.ts`。
- 商户 API Key、API Secret 和独立的回调 Secret 只在服务端使用。避免把凭据、支付表单、签名、完整付款参考号、PIN 或用户个人信息写进日志。用商户、内部订单号、渠道订单号、事件 ID、X-Request-Id 和失败环节排错。

## 先跑通签名

商户请求携带 `X-API-Key`、`X-Timestamp`、`X-Signature`，使用 JSON。时间戳为 Unix 秒，校准服务器时间。签名键为对 Secret 求 SHA-256 后得到的小写十六进制字符串的 ASCII 字节。对时间戳、大写方法、完整路径（含查询串）、实际发送的请求体依次拼接，做 HMAC-SHA256，输出小写十六进制。无分隔符，无协议和域名。GET 和无请求体的 POST 使用空字节串。序列化一次，签名和发送共用原始字节。

回调只签原始请求体，使用单独的 Webhook Secret 派生密钥，头为 `X-KVoucher-Signature: sha256=<hex>`。先恒定时间验签，再解析 JSON。空格、尾换行、数字精度、查询参数顺序都会影响结果。

```python
import hashlib
import hmac

def digest(secret, payload):
    key = hashlib.sha256(secret.encode()).hexdigest().encode("ascii")
    return hmac.new(key, payload, hashlib.sha256).hexdigest()

def sign(api_secret, unix_seconds, method, path_with_query, body=b""):
    prefix = str(unix_seconds) + method.upper() + path_with_query
    return digest(api_secret, prefix.encode() + body)

def verify(webhook_secret, raw_body, header):
    expected = "sha256=" + digest(webhook_secret, raw_body)
    return hmac.compare_digest(expected.encode(), header.strip().encode())

assert sign("fixture-key", 1700000000, "GET",
            "/api/kv/merchant/v1/webhooks?page=1&per_page=100") == (
    "4b8a29f4ef358129fbd0e926dc03e938a274a849c27c8c57ad57afe8386c8249")
body = b'{"event_id":"evt-raw", "event":"order.payment_verified","data":{"id":51,"metadata":{"order_ref":"local-order","quantity":1,"paid":true}}}\n'
signature = "sha256=7f9aadbe677ad3fe0463d4d618645a47d3fb055cd307bd4c1353c395870685c6"
assert verify("fixture-key", body, signature)
assert not verify("fixture-key", body.rstrip(), signature)
```

HTTP 成功后还需检查 `ok`。常见响应包裹为 `data.order`、`data.payment`、`data.webhook` 或直接为 `data`。保留失败类型及通道请求号。一般请求限额曾为每个 Key 每分钟 60 次，创建订单和提 PIN 更严格，签名时间容差曾为 5 分钟。重新接入时以商户限额及响应头为准。

## 建单与付款

1. 用 `GET /account` 核对商户和 `is_test_mode`，缺失时停下核实。用 `GET /payment-methods` 检查付款方式。
2. 该链路使用 MYR，金额精确到分。旧报价用站点根路径 `GET https://kvoucher.com/api/exchange-rates?base=MYR` 的 `rates.USD`，含义为每 MYR 对应多少 USD。将 USD 除以该正数得到 MYR。在下单时冻结原币、面值和汇率，使用十进制定点运算。
3. `POST /orders` 创建一笔单项自定义订单。内部订单号固定，重试使用同一幂等键。

```json
{"custom_items":[{"denomination":41.50,"quantity":1,"description":"Order local"}],"currency":"MYR","metadata":{"order_ref":"local"},"idempotency_key":"tokpath:local"}
```

4. 收到渠道数字 `id`（如 67）和公开 `order_no`（如 B2B-1），**先持久化二者和经营方、商户、内部订单的对应关系**。进程中断后可继续查原单。创建请求结果不确定时先对账，避免另起一笔。
5. `POST /orders/67/gkash-pay` 无请求体。响应可能是 `action`、`method: "POST"` 和 `fields`。校验受信的 HTTPS 付款地址、签名、`v_cartid`、`v_currency` 和 `v_amount`，持久化含费总额。浏览器用一次性隐藏表单 POST 到 action，逐字段原样提交。保留 `8.30` 这类数字的文本表示，不能重算签名、改字段或用 GET 打开 action。
6. 浏览器返回仅用于触发查单。原付款窗口仍开着时聚焦旧窗口。已关闭或无法判断时，先 `GET /orders/67` 核对原单、币种、面值、时限及本地未收款状态。只有 `pending_payment` 才允许对同一渠道订单再次调用 gkash-pay。阻止并发重开，使用动作 ID、递增代次和短期占用。签发前后都要复核本地状态。
7. 一张表单只发给一次有效动作。重新签发的金额、币种必须不变。对去空白并转大写的 Cart ID 取哈希，与原表单及所有已发放的 Cart ID 去重。出现 `Duplicate Cart ID` 时禁止重放旧表单或在本地自行替换 Cart ID。普通查单结果不返回可重用的表单。

## 回调与交叉核实

每个经营方有独立的公网 HTTPS 回调地址。历史路由为 `/v1/payments/webhooks/kvoucher/{operatorId}`。接入前确认公网反代、API 路由及商户后台配置一致。先 `GET /webhooks` 分页匹配目标 URL，已有记录用 `PUT /webhooks/{id}` 更新并设置 `is_active`，否则 `POST /webhooks`。保存 webhook ID 和独立随机 Secret。订阅 `order.payment_verified`、`order.pins_loaded`、`order.completed`、`order.rejected`、`order.refunded`，另处理查单发现的过期。

回调可能只有公开订单号及含费总额，未必带内部 ID。示例：

```json
{"event_id":"evt-1","event":"order.payment_verified","data":{"order_no":"B2B-1","amount":43.41,"currency":"MYR","payment_ref":"fixture"}}
```

- 在该经营方的商户范围内验签，旧连接仍可能收到在途回调。按商户和 `data.order_no` 定位，校验所有同时提供的 ID。缺少公开单号时必须核对渠道数字 ID 与 `metadata.order_ref`。不可按同金额、最近一单或 payment_ref 猜测归属。
- 商户和事件 ID 去重，持久化验签结果后再响应。查单和回调共用按商户与渠道订单号互斥的核实流程。另建唯一收款事实，多个事件、回调和手工查单不得重复发放。已核实但交付中断时重放交付，不再提交付款。
- **正式商户自定义 GKash 订单没有可提取的 PIN**。要同时有已验签的 `order.payment_verified` 和独立查单。单独的 completed 回调、浏览器跳转、付款截图、订单创建事件均不够。

以下为 `GET /orders/67` 解包后的核对样例。

```json
{"id":67,"order_no":"B2B-1","currency":"MYR","payment_ref":"fixture","status":"payment_verified","metadata":{"order_ref":"local"},"items":[{"custom":true,"denomination":41.50,"qty":1}],"subtotal":41.50,"total_fees":1.91,"total_amount":43.41}
```

| 核实项 | 本例通过条件 |
|---|---|
| 身份 | 商户、数字 ID、公开单号、内部 order_ref 及 MYR 全部匹配 |
| 状态 | 查单为 payment_verified 或 completed，且 payment_ref 非空，回调若有参考号则交叉比较其摘要 |
| 面值 | 仅一项 custom，qty 为 1，denomination = subtotal = 冻结面值 41.50 |
| 费用 | total_fees ≥ 0，subtotal + total_fees = total_amount = 表单 v_amount = 43.41 |
| 回调金额 | 如有 amount 必须为正，币种 MYR，金额与含费总额 43.41 一致 |
| 入账 | 按 41.50 面值认领，保留 1.91 付款方费用及 43.41 总额。商户实收净额需另有证据 |

`status_timeline` 中最早的合法 payment_verified 时间可证明最晚在该时刻已核实收款。不得将它直接当作付款人的实际付款时间。待确认、金额矛盾或回调缺失时不自动交付。

## 沙箱、普通券及异常处理

沙箱曾在 pending_payment 时返回测试码，不能据此推断正式支付成功。普通券路径先查 `GET /stock/redeemed` 的 reference，再视需要调用 `POST /stock/retrieve`，传 denomination、quantity 和唯一 reference。该 POST 会动用库存，查询失败或只检查第一页无法证明从未提取。并发互斥、核实数量及面值、保留交付证据，不保存或输出明文 PIN。严禁用此接口探测正式自定义订单。

- 无待付款时不轮询。临近限额时退避。pending_payment 可以继续查原单，payment_submitted 不重签。expired、rejected、refunded 终止常规查单，检查是否曾经收款，已收款不能当作未支付释放后丢弃证据。
- 当时允许付款 20 分钟，未确认付款的库存最多保留至建单后 1 小时。重新接入时应采用现行 ATG 订单的 15 分钟付款和库存预留期限。过期后的迟到款、已关闭订单、重复款及渠道退款单独核实，避免自动二次交付。旧驱动没有主动退款 API。
- 上线复测至少覆盖签名原始字节、沙箱与正式模式、缺 metadata 的回调、同额多笔订单、含费与面值、拒绝旧 Cart ID、查单和回调并发、支付期间中断、超时释放及迟到款。
