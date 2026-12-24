import {locales,translate} from "../lib/i18n-testing";
import {expect,test,type Page} from "@playwright/test";
const brand={id:"brand",name:"TokPath",api_base_url:"https://test.example/v1",theme:{}};
const operator={id:"oem",name:"零售",kind:"oem",brand_id:brand.id};
const base="/api/v1/me/atg";
const method={id:"bank",name:"银行转账",provider:"offline",enabled:true,currencies:["USD","CNY"],instructions:"向测试账户转账"};
const preview={
  provider:method.provider,method_id:method.id,method_name:method.name,
  currency:"CNY",rate:"7.2",rate_source:"Frankfurter",rate_date:"2026-12-01T00:00:00Z",
  fetched_at:"2026-12-02T13:22:05Z",quantity:"100",amount:"6.48",paid_atg:"90",
  tier_subtotal:"90",concession:"0",
  segments:[{quantity:"50",rate:"1",subtotal:"50"},{quantity:"50",rate:"0.8",subtotal:"40"}],
  token:"test-only-quote",instructions:"向测试账户转账",
};
const terms={methods:[method],currencies:["USD","CNY"],tiers:[{after_atg:"50",rate:"0.8"}],withdrawal_minimum:"0",open:true,offers:[],atg_per_usd:100};
async function customerAPI(page:Page,expired=false,methods=terms.methods) {
  const now=Date.now();
  const created=expired ? now-15*60_000-1 : now-5000;
  const order={...preview,quote:{...preview,valid_until:new Date(now+120_000).toISOString()},customer_id:"customer",status:"pending",payment_status:"unpaid",delivery_status:expired?"closed":"waiting",id:"synthetic-order",created_at:new Date(created).toISOString(),expires_at:new Date(created+15*60_000).toISOString()};
  const pending={active:false};
  const attempts:Array<{key:string;body:unknown}>=[];
  const quotes:unknown[]=[];
  await page.route("**/api/v1/**",async route=>{
    const req=route.request();
    const path=new URL(req.url()).pathname;
    let data:unknown={items:[],has_more:false};
    if(path==="/api/v1/public/context")data={brand,operator,theme:{},availability:[]};
    if(path==="/api/v1/auth/me")data={kind:"customer",customer:{id:"customer",email:"demo@test.example",display_name:"验收"},brand,operator,csrf_token:"synthetic-token"};
    if(path==="/api/v1/auth/locale")data={locale:req.postDataJSON().locale};
    if(path==="/api/v1/me/credits")data={customer_atg:{available:order.status==="completed"?"120":"20",held:"0",ordinary_remaining: order.status==="completed"?"120":"20",external_remaining:"0"},commission_atg:{settled:"0",balance:"0",available:"0",held:"0"}};
    if(path===base+"/terms")data={...terms,methods,pending_order:pending.active&&order.payment_status!=="paid" ? {id:order.id,expires_at:order.expires_at,confirming:order.payment_status==="confirming"} : undefined};
    if(path===base+"/quote"){quotes.push(req.postDataJSON());data=order.quote}
    if(path===base+"/orders"){
      if(req.method()==="POST"){
        attempts.push({key:req.headers()["idempotency-key"],body:req.postDataJSON()});
        if(attempts.length===1)return route.abort("connectionreset");
        pending.active=true;
        data=order;
      }else data={items:[order],has_more:false};
    }
    const close=base+"/orders/"+order.id+"/close";
    if(path===close){
      expect(order.payment_status).toBe("unpaid");
      pending.active=false;
      Object.assign(order,{status:"closed",delivery_status:"closed",closed_at:new Date().toISOString()});
      data=order;
    }
    if(req.method()==="POST"&&path.startsWith(base))expect([base+"/quote",base+"/orders",close]).toContain(path);
    await route.fulfill({json:data});
  });
  return {attempts,quotes,order,pending};
}

test("ATG and currency inputs share one authoritative marginal quote. A failed response replays the signed checkout",async({page},info)=>{
  const {attempts,quotes}=await customerAPI(page);
  await page.setViewportSize({width:390,height:844});
  await page.goto("/workspace/buy");
  await page.getByLabel("付款币种").selectOption("CNY");
  await page.getByLabel(/^购买数量/).fill("100");
  const confirm=page.getByRole("button",{name:"确认下单"});
  await expect(confirm).toBeVisible();
  await expect(page.getByText("下单后请在 15 分钟内完成付款。ATG 到账后永久有效，不支持退款。")).toBeVisible();
  await expect(page.getByText(/1 USD = 7.2 CNY/)).toBeVisible();
  await expect(page.getByText("参考汇率",{exact:true})).toBeVisible();
  await expect(page.getByText("Frankfurter 2026-12-01",{exact:true})).toBeVisible();
  await expect(page.getByLabel("6.48 CNY",{exact:true})).toBeVisible();
  await page.getByRole("button",{name:"按付款金额"}).click();
  await expect(confirm).toHaveCount(0);
  await page.getByLabel(/^付款金额/).fill("6.48");
  await expect(confirm).toBeVisible();
  expect(quotes).toEqual([{method_id:method.id,quantity:"100",currency:"CNY",campaign_id:""},{method_id:method.id,amount:"6.48",currency:"CNY",campaign_id:""}]);
  expect(await page.evaluate(()=>document.documentElement.scrollWidth-window.innerWidth)).toBeLessThanOrEqual(1);
  await page.screenshot({path:info.outputPath("mobile-checkout.png"),fullPage:true});
  await confirm.click();
  await expect(page.getByLabel(/^付款金额/)).toBeDisabled();
  await expect(page.getByLabel("付款币种")).toBeDisabled();
  await page.getByRole("button",{name:"重试本次操作",exact:true}).click();
  await expect(page.getByRole("dialog")).toContainText(preview.instructions);
  await expect(page.getByRole("dialog")).toContainText("请在下单后 15 分钟内完成付款。");
  await expect(page).toHaveURL(/buy\?record=synthetic-order/);
  await page.reload();
  await expect(page.getByRole("dialog")).toContainText(preview.instructions);
  expect(attempts).toHaveLength(2);
  expect(attempts[0]).toEqual(attempts[1]);
  expect(attempts[0].key).toHaveLength(36);
  expect(attempts[0].body).toEqual({token:preview.token});
});

test("USDT checkout preserves the exact network and amount, hides payment at expiry and follows late delivery", async({page},info)=>{
  await page.setViewportSize({width:360,height:800});
  await page.addInitScript(()=>Object.defineProperty(navigator,"clipboard",{value:{
    writeText:(value:string)=>{sessionStorage.setItem("copied",value);return Promise.resolve();},
  }}));
  const address="0xfB6916095ca1df60bB79Ce92cE3Ea74c37c5d359";
  const chain={id:"bsc",name:"USDT-BEP20",currencies:["USDT"],instructions:"",enabled:true,provider:"usdt_bep20"};
  const {order,attempts,quotes}=await customerAPI(page,false,[method,chain]);
  const price={amount:"1.002317",currency:"USDT",quantity:"100.2317",paid_atg:"100.2317",tier_subtotal:"100.2317",segments:[{quantity:"100.2317",rate:"1",subtotal:"100.2317"}]};
  Object.assign(order,{...price,address,verification_until:new Date(Date.now()+30*60000).toISOString(),
    quote:{...order.quote,...price,method_id:chain.id,method_name:chain.name,provider:chain.provider,
      instructions:"",rate_source:"USDT",rate:"1",match_increment:"0.002317"}});
  await page.goto("/workspace/buy");
  await page.getByLabel("付款方式").selectOption(chain.id);
  await expect(page.getByLabel("付款币种")).toHaveValue("USDT");
  await page.getByLabel(/^购买数量/).fill("100");
  await expect(page.getByText("用于识别订单的金额")).toBeVisible();
  await expect(page.getByText(/钱包支持报价中的全部小数位/)).toBeVisible();
  await expect(page.getByText(address)).toHaveCount(0);
  await page.getByRole("button",{name:"确认下单"}).click();
  await page.getByRole("button",{name:"重试本次操作",exact:true}).click();
  expect(quotes).toEqual([{method_id:chain.id,quantity:"100",currency:"USDT",campaign_id:""}]);
  expect(attempts[0]).toEqual(attempts[1]);
  const panel=page.getByRole("dialog");
  await expect(panel.getByRole("heading",{name:"BNB Smart Chain (BEP20)"})).toBeVisible();
  await expect(panel.locator('strong[dir="ltr"]').filter({hasText:"1.002317 USDT"})).toBeVisible();
  await expect(panel.getByText(/保留全部 6 位小数/)).toBeVisible();
  await expect(panel.getByText(/单笔足额转账，手续费另付/)).toBeVisible();
  await expect(panel.locator("svg title").filter({hasText:"收款地址二维码"})).toHaveCount(1);
  await expect(panel.getByText(address)).toBeVisible();
  expect(await panel.evaluate(e=>e.scrollWidth-e.clientWidth)).toBeLessThanOrEqual(1);
  await expect.poll(()=>panel.evaluate(e=>e.getBoundingClientRect().right-window.innerWidth)).toBeLessThanOrEqual(1);
  await page.screenshot({path:info.outputPath("mobile-usdt.png"),animations:"disabled"});
  await panel.getByRole("button",{name:"复制金额"}).click();
  expect(await page.evaluate(()=>sessionStorage.getItem("copied"))).toBe("1.002317");
  await panel.getByRole("button",{name:"复制地址"}).click();
  expect(await page.evaluate(()=>sessionStorage.getItem("copied"))).toBe(address);
  Object.assign(order,{expires_at:new Date(Date.now()-1).toISOString(),status:"expired",delivery_status:"closed"});
  await panel.getByRole("button",{name:"刷新状态"}).click();
  await expect(panel).toContainText("核对到账中");
  await expect(panel).not.toContainText(address);
  await expect(panel.getByText("收款地址二维码")).toHaveCount(0);
  await expect(panel.getByRole("button",{name:/复制金额|复制地址/})).toHaveCount(0);
  Object.assign(order,{delivery_status:"supplemented",payment_status:"paid",completed_at:new Date().toISOString()});
  await panel.getByRole("button",{name:"刷新状态"}).click();
  await expect(panel).toContainText("已补交付");
  await expect(panel).not.toContainText("核对到账中");
});

test("USDT resumes one unpaid order, counts down, then replaces QR and cancel with confirmation and updated credit",async({page},info)=>{
  const {order,attempts,pending}=await customerAPI(page);
  const address="TDp4x8kCJ6aHz8wnqZgkaVQAm2ajH1og3L";
  const transaction_id="abcd".repeat(16);
  const terms={amount:"1.0001",currency:"USDT",quantity:"100.01",paid_atg:"100.01",tier_subtotal:"100.01",segments:[{quantity:"100.01",rate:"1",subtotal:"100.01"}]};
  Object.assign(order,{...terms,address,verification_until:new Date(Date.now()+30*60000).toISOString(),
    quote:{...order.quote,...terms,method_id:"trc",method_name:"USDT-TRC20",provider:"usdt_trc20",
      instructions:"",rate_source:"USDT",rate:"1",requested_quantity:"100",base_amount:"1",match_increment:"0.0001"}});
  pending.active=true;
  await page.goto("/workspace/buy");
  await expect(page).toHaveURL(/record=synthetic-order/);
  const panel=page.getByRole("dialog");
  const timer=panel.getByRole("timer");
  await expect(timer).toHaveText(/^14:\d\d$/);
  const remaining=await timer.innerText();
  await expect.poll(()=>timer.innerText(),{timeout:3500}).not.toBe(remaining);
  await page.reload();
  await expect(timer).toHaveText(/^14:\d\d$/);
  expect(await timer.innerText()<remaining).toBe(true);
  await expect(panel.getByText(/保留全部 4 位小数/)).toBeVisible();
  await expect(panel.getByText("1.0001 USDT",{exact:true}).first()).toBeVisible();
  await expect(panel.getByText(address)).toBeVisible();
  await expect(panel.getByText("所选 ATG 数量")).toBeVisible();
  await expect(panel.getByRole("button",{name:"关闭未付款订单"})).toBeVisible();
  await page.screenshot({path:info.outputPath("trc-payment.png"),animations:"disabled"});
  await page.keyboard.press("Escape");
  await expect(page.getByRole("button",{name:"继续付款"})).toBeVisible();
  await expect(page.getByRole("button",{name:"确认下单"})).toHaveCount(0);
  await page.getByRole("button",{name:"继续付款"}).click();
  await expect(panel.getByText(address)).toBeVisible();
  await panel.getByRole("button",{name:"关闭未付款订单"}).click();
  await expect(panel.getByRole("button",{name:"确认未付款，关闭订单"})).toBeVisible();
  Object.assign(order,{payment_status:"confirming",transaction_id});
  await panel.getByRole("button",{name:"刷新状态"}).click();
  await expect(panel.getByRole("heading",{name:"链上确认中"})).toBeVisible();
  await expect(panel).toContainText(transaction_id);
  await expect(panel).not.toContainText(address);
  await expect(panel.getByRole("timer")).toHaveCount(0);
  await expect(panel.getByRole("button",{name:/复制金额|复制地址|关闭订单|关闭未付款/})).toHaveCount(0);
  await expect(panel.locator("svg title").filter({hasText:"收款地址二维码"})).toHaveCount(0);
  await page.reload();
  await expect(panel.getByRole("heading",{name:"链上确认中"})).toBeVisible();
  await page.screenshot({path:info.outputPath("trc-confirming.png"),animations:"disabled"});
  Object.assign(order,{status:"completed",delivery_status:"delivered",payment_status:"paid",paid_at:new Date().toISOString(),completed_at:new Date().toISOString()});
  await panel.getByRole("button",{name:"刷新状态"}).click();
  await expect(panel.getByRole("heading",{name:"支付完成"})).toBeVisible();
  await expect(panel).toContainText("实际到账额度");
  await expect(panel.getByLabel("120 ATG",{exact:true})).toBeVisible();
  await expect(panel).not.toContainText("链上确认中");
  await expect(panel).not.toContainText(address);
  await page.screenshot({path:info.outputPath("trc-completed.png"),animations:"disabled"});
  expect(attempts).toHaveLength(0);
});

test("payment warnings use the actual five digits and fit in each language",async({page},info)=>{
  test.setTimeout(60000);
  const {order}=await customerAPI(page);
  const address="0xfB6916095ca1df60bB79Ce92cE3Ea74c37c5d359";
  const price={amount:"0.01001",currency:"USDT",quantity:"1.001",paid_atg:"1.001",tier_subtotal:"1.001",segments:[{quantity:"1.001",rate:"1",subtotal:"1.001"}]};
  Object.assign(order,{...price,address,verification_until:new Date(Date.now()+30*60000).toISOString(),quote:{
    ...order.quote,...price,method_id:"bsc",method_name:"USDT",provider:"usdt_bep20",instructions:"",rate_source:"USDT",rate:"1",match_increment:"0.00001",
  }});
  await page.setViewportSize({width:375,height:812});
  await page.emulateMedia({colorScheme:"dark"});
  await page.goto("/workspace/orders?record=synthetic-order");
  const panel=page.getByRole("dialog");
  for (const locale of locales) {
    await panel.getByTestId("language-selector").selectOption(locale);
    await expect(panel).toContainText(translate(locale,"请准确转入上方金额，保留全部 {digits} 位小数。金额不符将无法自动到账。",{digits:"5"}));
    await expect(panel).toContainText(translate(locale,"请单笔足额转账，手续费另付。请勿四舍五入或拆分付款。"));
    await expect(panel.getByRole("timer",{name:translate(locale,"剩余付款时间")})).toBeVisible();
    await expect(panel).toContainText("0.01001 USDT");
    expect(await panel.evaluate(e=>e.scrollWidth-e.clientWidth)).toBeLessThanOrEqual(1);
    if(locale==="en")await page.screenshot({path:info.outputPath("bsc-dark-en.png"),animations:"disabled"});
  }
});

test("payment instructions disappear at the deadline even between server status checks",async({page})=>{
  const {order}=await customerAPI(page);
  const end=Date.parse(order.expires_at);
  await page.clock.install({time:new Date(end-120000)});
  await page.goto("/workspace/orders?record=synthetic-order");
  const panel=page.getByRole("dialog");
  const timer=panel.getByRole("timer");
  await expect(timer.locator("..")).toHaveClass(/text-hold/);
  await page.clock.fastForward(65000);
  await expect(timer.locator("..")).toHaveClass(/text-danger/);
  await page.clock.fastForward(60000);
  await expect(panel).toContainText("已过期");
  await expect(timer).toHaveCount(0);
  await expect(panel.getByRole("button",{name:"关闭未付款订单"})).toHaveCount(0);
  await expect(panel).not.toContainText(preview.instructions);
});

test("an unpaid order can only be closed explicitly before changing amount or method",async({page})=>{
  const {order,pending}=await customerAPI(page);
  pending.active=true;
  await page.goto("/workspace/buy");
  const panel=page.getByRole("dialog");
  await panel.getByRole("button",{name:"关闭未付款订单"}).click();
  expect(order.status).toBe("pending");
  await panel.getByRole("button",{name:"确认未付款，关闭订单"}).click();
  await expect(panel).toContainText("已关闭");
  await panel.getByRole("link",{name:"重新购买"}).click();
  await expect(page.getByLabel(/^购买数量/)).toBeVisible();
  expect(order.status).toBe("closed");
});

test("expired orders retain price and terms across reload but no payment details or refund action",async({page})=>{
  const {attempts,order}=await customerAPI(page,true);
  await page.goto("/workspace/orders");
  const row=page.getByRole("button",{name:/synthetic-order/});
  await expect(row).toContainText("已过期");
  await row.click();
  await expect(page).toHaveURL(/record=synthetic-order/);
  await page.reload();
  const panel=page.getByRole("dialog");
  await expect(panel).toContainText(order.id);
  await expect(panel).toContainText("已过期");
  await expect(panel).toContainText("6.48");
  await expect(panel.getByText(preview.instructions)).toHaveCount(0);
  await expect(panel.getByRole("button",{name:/退款|付款/})).toHaveCount(0);
  await panel.getByRole("link",{name:/重新/}).click();
  await expect(page).toHaveURL(/workspace\/buy$/);
  expect(attempts).toHaveLength(0);
});

test("a payment confirmation hides pay actions and delivery refreshes the balance and list",async({page})=>{
  const {order,attempts}=await customerAPI(page);
  order.payment_status="paid";
  order.delivery_status="processing";
  await page.goto("/workspace/orders?record=synthetic-order");
  const panel=page.getByRole("dialog");
  await expect(panel).toContainText("已确认收款");
  await expect(panel.getByText(preview.instructions)).toHaveCount(0);
  await expect(panel.getByRole("button",{name:/关闭未付款|重新付款/})).toHaveCount(0);
  Object.assign(order,{status:"completed",delivery_status:"delivered",completed_at:new Date().toISOString()});
  await panel.getByRole("button",{name:"刷新状态"}).click();
  await expect(panel).toContainText("已到账");
  await page.keyboard.press("Escape");
  await expect(page.getByRole("link",{name:"120 ATG",exact:true})).toBeVisible();
  await expect(page.getByRole("button",{name:/synthetic-order/})).toContainText("已到账");
  expect(attempts).toHaveLength(0);
});
