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
  const attempts:Array<{key:string;body:unknown}>=[];
  const quotes:unknown[]=[];
  await page.route("**/api/v1/**",async route=>{
    const req=route.request();
    const path=new URL(req.url()).pathname;
    let data:unknown={items:[],has_more:false};
    if(path==="/api/v1/public/context")data={brand,operator,theme:{},availability:[]};
    if(path==="/api/v1/auth/me")data={kind:"customer",customer:{id:"customer",email:"demo@test.example",display_name:"验收"},brand,operator,csrf_token:"synthetic-token"};
    if(path==="/api/v1/me/credits")data={customer_atg:{available:order.status==="completed"?"120":"20",held:"0",ordinary_remaining: order.status==="completed"?"120":"20",external_remaining:"0"},commission_atg:{settled:"0",balance:"0",available:"0",held:"0"}};
    if(path===base+"/terms")data={...terms,methods};
    if(path===base+"/quote"){quotes.push(req.postDataJSON());data=order.quote}
    if(path===base+"/orders"){
      if(req.method()==="POST"){
        attempts.push({key:req.headers()["idempotency-key"],body:req.postDataJSON()});
        if(attempts.length===1)return route.abort("connectionreset");
        data=order;
      }else data={items:[order],has_more:false};
    }
    if(req.method()==="POST"&&path.startsWith(base))expect([base+"/quote",base+"/orders"]).toContain(path);
    await route.fulfill({json:data});
  });
  return {attempts,quotes,order};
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
  await expect(page.getByText("已计入的识别尾数")).toBeVisible();
  await expect(page.getByText(/钱包支持转账到小数点后 6 位/)).toBeVisible();
  await expect(page.getByText(address)).toHaveCount(0);
  await page.getByRole("button",{name:"确认下单"}).click();
  await page.getByRole("button",{name:"重试本次操作",exact:true}).click();
  expect(quotes).toEqual([{method_id:chain.id,quantity:"100",currency:"USDT",campaign_id:""}]);
  expect(attempts[0]).toEqual(attempts[1]);
  const panel=page.getByRole("dialog");
  await expect(panel.getByRole("heading",{name:"BNB Smart Chain (BEP20)"})).toBeVisible();
  await expect(panel.locator('strong[dir="ltr"]').filter({hasText:"1.002317 USDT"})).toBeVisible();
  await expect(panel.getByText(/保留全部 6 位小数，单笔足额到账，手续费另付/)).toBeVisible();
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
