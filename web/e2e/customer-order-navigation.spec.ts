import {expect,test,type Page} from "@playwright/test";
const brand={id:"brand",name:"TokPath",api_base_url:"https://test.example/v1",theme:{}};
const operator={id:"oem",name:"零售",kind:"oem",brand_id:brand.id};
const base="/api/v1/me/atg";
const preview={
  currency:"CNY",rate:"7.2",rate_date:"2026-12-01",quantity:"100",amount:"6.48",paid_atg:"90",
  tier_subtotal:"90",concession:"0",
  segments:[{quantity:"50",rate:"1",subtotal:"50"},{quantity:"50",rate:"0.8",subtotal:"40"}],
  token:"test-only-quote",instructions:"向测试账户转账",
};
const terms={currencies:["USD","CNY"],tiers:[{after_atg:"50",rate:"0.8"}],withdrawal_minimum:"0",open:true,offers:[],atg_per_usd:100};
async function customerAPI(page:Page,expired=false) {
  const now=Date.now();
  const created=expired ? now-15*60_000-1 : now-5000;
  const order={...preview,quote:{...preview,valid_until:new Date(now+120_000).toISOString()},customer_id:"customer",status:"pending",id:"synthetic-order",created_at:new Date(created).toISOString(),expires_at:new Date(created+15*60_000).toISOString()};
  const attempts:Array<{key:string;body:unknown}>=[];
  const quotes:unknown[]=[];
  await page.route("**/api/v1/**",async route=>{
    const req=route.request();
    const path=new URL(req.url()).pathname;
    let data:unknown={items:[],has_more:false};
    if(path==="/api/v1/public/context")data={brand,operator,theme:{},availability:[]};
    if(path==="/api/v1/auth/me")data={kind:"customer",customer:{id:"customer",email:"demo@test.example",display_name:"验收"},brand,operator,csrf_token:"synthetic-token"};
    if(path==="/api/v1/me/credits")data={customer_atg:{available:"20",held:"0",purchased_remaining:"20",gift_remaining:"0",converted_remaining:"0",external_remaining:"0"},commission_atg:{balance:"0",available:"0",held:"0"}};
    if(path===base+"/terms")data=terms;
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
  await page.getByRole("button",{name:"查看报价"}).click();
  const confirm=page.getByRole("button",{name:"确认下单"});
  await expect(confirm).toBeVisible();
  await expect(page.getByText("下单后请在 15 分钟内完成付款。ATG 到账后永久有效，不支持退款。")).toBeVisible();
  await expect(page.getByText(/1 USD = 7.2 CNY/)).toBeVisible();
  await expect(page.getByLabel("6.48 CNY",{exact:true})).toBeVisible();
  await page.getByRole("button",{name:"按付款金额"}).click();
  await expect(confirm).toHaveCount(0);
  await page.getByLabel(/^付款金额/).fill("6.48");
  await page.getByRole("button",{name:"查看报价"}).click();
  await expect(confirm).toBeVisible();
  expect(quotes).toEqual([{quantity:"100",currency:"CNY",campaign_id:""},{amount:"6.48",currency:"CNY",campaign_id:""}]);
  expect(await page.evaluate(()=>document.documentElement.scrollWidth-window.innerWidth)).toBeLessThanOrEqual(1);
  await page.screenshot({path:info.outputPath("mobile-checkout.png"),fullPage:true});
  await confirm.click();
  await expect(page.getByLabel(/^付款金额/)).toBeDisabled();
  await expect(page.getByLabel("付款币种")).toBeDisabled();
  await page.getByRole("button",{name:"重试本次操作",exact:true}).click();
  await expect(page.getByRole("dialog")).toContainText(preview.instructions);
  await expect(page.getByRole("dialog")).toContainText("请在下单后 15 分钟内完成付款。");
  expect(attempts).toHaveLength(2);
  expect(attempts[0]).toEqual(attempts[1]);
  expect(attempts[0].key).toHaveLength(36);
  expect(attempts[0].body).toEqual({token:preview.token});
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
