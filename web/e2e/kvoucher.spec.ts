import {expect,test,type Page} from "@playwright/test";
import {notices,tokPath} from "../lib/tokpath-site";
import {translate} from "../lib/i18n-testing";
import {locales} from "../lib/i18n";

const brand={id:"brand",name:"TokPath",api_base_url:"https://www.tokpath.com/v1",theme:{}};
const operator={id:"tokpath",name:"TokPath",kind:"oem",brand_id:brand.id,legal_name:tokPath.operations};
const method={id:"kv",name:"KVoucher · GKash",currencies:["MYR"],provider:"kvoucher",enabled:true,instructions:""};
const settings={methods:[] as typeof method[],currencies:["USD"],tiers:[],withdrawal_minimum:"0",version:1};
const base="/api/v1/me/atg";
async function mock(page:Page,staff=false){
  const now=Date.now();
  const quote={method_id:"kv",method_name:method.name,provider:"kvoucher",quantity:"100",paid_atg:"100",amount:"4",
    currency:"MYR",rate:"4",rate_source:"KVoucher",rate_date:new Date(now).toISOString(),tier_subtotal:"100",concession:"0",
    segments:[{quantity:"100",rate:"1",subtotal:"100"}],valid_until:new Date(now+120000).toISOString(),token:"quote",instructions:""};
  const order={id:"order-one",customer_id:"buyer",created_at:new Date(now).toISOString(),expires_at:new Date(now+900000).toISOString(),
    quote,status:"pending",quantity:"100",paid_atg:"100",amount:"4",currency:"MYR",payment_status:"unpaid",delivery_status:"waiting"};
  let cfg={...settings};
  const state={generation:0,connected:false,paid:false};
  await page.route("**/api/v1/**",async route=>{
    const req=route.request(),path=new URL(req.url()).pathname;
    let data:unknown={items:[],has_more:false};
    if(path==="/api/v1/public/context")data={brand,operator,theme:{},availability:[]};
    if(path==="/api/v1/auth/me")data=staff?{kind:"staff",staff:{id:"owner",email:"owner@example.test",display_name:"Owner"},
      workspaces:[{operator,permissions:["*"]}],active_operator_id:operator.id,csrf_token:"fixture"}:
      {kind:"customer",customer:{id:"buyer",email:"buyer@example.test",display_name:"Test"},brand,operator,csrf_token:"fixture"};
    if(path==="/api/v1/me/credits")data={customer_atg:{available:"10",held:"0",ordinary_remaining:"10",external_remaining:"0"},commission_atg:{settled:"0",balance:"0",available:"0",held:"0"}};
    if(path.endsWith("/atg/settings"))data=cfg;
    if(path.endsWith("/atg/kvoucher")){
      expect(req.postDataJSON()).toEqual({api_key:"synthetic",api_secret:"fixture",version:1});
      cfg={...cfg,methods:[method],version:2};
      data=cfg;state.connected=true;
    }
    if(path===base+"/terms")data={...settings,methods:[method],open:true,offers:[],atg_per_usd:100};
    if(path===base+"/quote")data=quote;
    if(path===base+"/orders"){
      const row={...order,...(state.generation?{kvoucher:{generation:state.generation,gross:"4.25",order_no:"KV-05",state:state.paid?"verified":"pending"},payer_fee:"0.25"}:{}),
        ...(state.paid?{status:"completed",delivery_status:"delivered",payment_status:"paid",completed_at:new Date().toISOString()}: {})};
      data=req.method()==="POST"?row:{items:[row],has_more:false};
    }
    if(path===base+"/orders/order-one/gkash"){
      expect(req.method()).toBe("POST");
      expect(req.postDataJSON()).toEqual({generation:state.generation});
      data={order_id:order.id,generation:++state.generation,gross:"4.25",expires_at:order.expires_at,
        action:"https://api.gkash.my/api/paymentform.aspx",fields:{v_currency:"MYR",v_amount:"4.25",v_cartid:"cart-"+state.generation,signature:"fixture"}};
    }
    await route.fulfill({json:data});
  });
  return state;
}

test("GKash only submits fresh forms and reuses a still-open tab",async({page,context},info)=>{
  const state=await mock(page);
  const sent:string[]=[];
  await context.route("https://api.gkash.my/**",async r=>{
    expect(r.request().method()).toBe("POST");
    const body=new URLSearchParams(r.request().postData()||"");
    expect(body.get("v_amount")).toBe("4.25");
    sent.push(body.get("v_cartid")!);
    await r.fulfill({contentType:"text/html",body:"<p>Mock payment</p>"});
  });
  await page.setViewportSize({width:390,height:844});
  await page.goto("/workspace/buy");
  await page.getByLabel(/^购买数量/).fill("100");
  await expect(page.getByText(/最低 1 MYR/)).toBeVisible();
  await expect(page.locator("main")).toContainText(tokPath.collectionAgent);
  await expect(page.locator("main a[href='/legal/refunds']")).toBeVisible();
  await page.getByRole("button",{name:"确认下单"}).click();
  const dialog=page.getByRole("dialog");
  await expect(dialog.getByText("前往 GKash 付款")).toBeVisible();
  await expect(dialog).toContainText(tokPath.collectionAgent);
  await expect(dialog).toContainText(tokPath.company);
  const tab=context.waitForEvent("page");
  await dialog.getByText("前往 GKash 付款").click();
  const first=await tab;
  await expect(first.getByText("Mock payment")).toBeVisible();
  expect(await first.evaluate(()=>window.opener===null)).toBe(true);
  await page.bringToFront();
  const open=dialog.getByText("重新打开 GKash 付款");
  await expect(open).toBeEnabled();
  await expect(dialog).toContainText("KV-05");
  await expect(dialog.getByText("付款方手续费")).toBeVisible();
  await expect(dialog.getByText("含费支付总额")).toBeVisible();
  await expect(dialog.getByText(tokPath.telegram, {exact:true})).toBeVisible();
  await expect(dialog.locator('a[href*="t.me/"]')).toHaveCount(0);
  await page.screenshot({path:info.outputPath("checkout.png")});
  await open.click();
  expect(state.generation).toBe(1);
  await first.close();
  await open.click();
  await expect.poll(()=>sent).toEqual(["cart-1","cart-2"]);
  state.paid=true;
  await page.bringToFront();
  await dialog.getByText("刷新状态").click();
  await expect(open).toHaveCount(0);
  await expect(dialog.getByText("到账时间")).toBeVisible();
});

test("write-only merchant setup leaves payout currencies unchanged",async({page},info)=>{
  const state=await mock(page,true);
  await page.goto("/manage/tokpath/sales");
  await page.getByText("接入 KVoucher 在线收款").click();
  await page.getByLabel("KVoucher API Key").fill("synthetic");
  await page.getByLabel("KVoucher API Secret").fill("fixture");
  await page.getByRole("button",{name:"核验并启用收款"}).click();
  await expect(page.getByText("更新 KVoucher 商户密钥")).toBeVisible();
  expect(state.connected).toBe(true);
  await expect(page.locator("input[name=api_secret]")).toHaveValue("");
  await expect(page.locator("input[name=currencies]")).toHaveValue("USD");
  await expect(page.getByText("KVoucher · GKash · MYR")).toBeVisible();
  await page.screenshot({path:info.outputPath("settings.png"),fullPage:true});
});

test("all notices have public translated HTML and consistent company and contact details",async({page,request},info)=>{
  test.setTimeout(120000);
  for(const locale of locales){
    for(const [slug,name] of Object.entries(notices)){
      const res=await request.get("/legal/"+slug,{headers:{"accept-language":locale}});
      expect(res.status()).toBe(200);
      const html=(await res.text()).split("</article>")[0];
      expect(html).toContain("<article");
      expect(html).toContain(translate(locale,name));
      for (const value of [tokPath.company,tokPath.operations,tokPath.uen,tokPath.address,tokPath.telegram])expect(html).toContain(value);
      expect(html).not.toContain("mailto:");
    }
  }
  await mock(page);
  await page.setViewportSize({width:390,height:844});
  await page.emulateMedia({colorScheme:"dark"});
  await page.goto("/legal/privacy");
  await expect(page.getByRole("heading",{name:"隐私政策",exact:true})).toBeVisible();
  await expect(page.locator("article")).toContainText("7 天");
  await expect(page.getByRole("contentinfo").locator("a[href^='/legal/']")).toHaveCount(6);
  expect(await page.evaluate(()=>document.documentElement.scrollWidth-window.innerWidth)).toBeLessThanOrEqual(1);
  await page.screenshot({path:info.outputPath("privacy.png")});
  await page.setViewportSize({width:1365,height:960});
  await page.emulateMedia({colorScheme:"light"});
  await page.goto("/legal/contact");
  await expect(page.locator("article")).toContainText(tokPath.telegram);
  await expect(page.locator('a[href*="t.me/"]')).toHaveCount(0);
  await page.screenshot({path:info.outputPath("contact.png"),fullPage:true});
});

test("sidebar customer service shows and copies the Telegram account without leaving the current task", async ({page,context})=>{
  await mock(page);
  await context.grantPermissions(["clipboard-read","clipboard-write"]);
  await page.goto("/workspace/buy");
  const quantity=page.getByLabel(/^购买数量/);
  await quantity.fill("150");
  const before=page.url();
  const service=page.getByRole("button",{name:"Telegram 客服",exact:true});
  const panel=page.getByRole("dialog",{name:"Telegram 客服",exact:true});
  await expect(panel).toHaveCount(0);
  await expect(service).toHaveAttribute("aria-expanded","false");
  await service.click();
  await expect(panel).toContainText(tokPath.telegram);
  await panel.getByRole("button",{name:"复制",exact:true}).click();
  await expect.poll(()=>page.evaluate(()=>navigator.clipboard.readText())).toBe(tokPath.telegram);
  await page.keyboard.press("Escape");
  await expect(panel).toHaveCount(0);
  await expect(service).toBeFocused();
  await service.click();
  await panel.getByRole("button",{name:"关闭",exact:true}).click();
  await expect(panel).toHaveCount(0);
  await service.click();
  await quantity.click();
  await expect(panel).toHaveCount(0);
  await expect(quantity).toHaveValue("150");
  expect(page.url()).toBe(before);
  expect(context.pages()).toHaveLength(1);
  await expect(page.locator('a[href*="t.me/"]')).toHaveCount(0);
});
