import { expect, test } from "@playwright/test";
import type { SupplierQualityRow } from "../lib/contracts";
import { translate } from "../lib/i18n-testing";

const common:SupplierQualityRow = {
  route_id:"a",connection_id:"primary",connection_name:"Orion",upstream_model:"orion-plus",
  model_name:"chat-pro",pool_name:"Asia",operation:"chat",streaming:true,
  attempts:120,succeeded:116,retries:10,retry_succeeded:8,timeouts:2,limited:1,access_errors:0,rejections:1,
  server_errors:0,local_errors:0,cancelled:0,other_errors:0,
  estimated:2,partial:1,unmetered:0,duration_samples:116,duration_p50_ms:2500,duration_p95_ms:6700,
  first_samples:114,first_p50_ms:375,first_p95_ms:910,rate_samples:113,effective_tps:46.8,
  stream_samples:104,stream_tps:65.2,
};
const rows:SupplierQualityRow[]=[
  common,
  {...common,route_id:"b",connection_id:"secondary",connection_name:"Lyra",pool_name:"EU",upstream_model:"lyra-standard",
    attempts:8,succeeded:8,retries:8,retry_succeeded:8,timeouts:0,limited:0,rejections:0,estimated:0,partial:0,duration_samples:8,
    first_samples:6,first_p50_ms:105,first_p95_ms:480,rate_samples:8,effective_tps:32,stream_samples:6,stream_tps:49},
  {...common,route_id:"c",connection_id:"media",connection_name:"Nova · Studio Enterprise",model_name:"image-pro-2.6-sunburst",upstream_model:"vendor/image-pro-2.6-sunburst",
    operation:"image_generation",streaming:false,attempts:22,succeeded:18,retries:0,retry_succeeded:0,duration_samples:18,first_samples:0,
    first_p50_ms:null,first_p95_ms:null,rate_samples:0,effective_tps:null,stream_samples:0,stream_tps:null},
];
test("compare actual attempts across pools, see sample sizes and keep missing rates out of rankings",async({page},info)=>{
  const operator={id:"platform",name:"TokPath",kind:"platform",brand_id:"brand"};
  const brand={id:"brand",name:"TokPath",api_base_url:"https://models.example.test/v1",theme:{}};
  const periods:string[]=[];
  await page.route("**/api/v1/**",route=>{
    const url=new URL(route.request().url());
    let result:unknown={items:[]};
    if(url.pathname==="/api/v1/public/context") result={brand,operator,theme:{},availability:[],payment_methods:[]};
    if(url.pathname==="/api/v1/auth/me") result={kind:"staff",staff:{id:"owner",display_name:"Admin",email:"mock@example.test"},
      workspaces:[{operator,permissions:["providers.read"]}],csrf_token:"fake"};
    if(url.pathname==="/api/v1/operators/platform/reports/supplier-quality"){
      const period=url.searchParams.get("period")!;
      periods.push(period);
      result={from:"2026-12-12T05:00:00Z",to:"2026-12-19T05:00:00Z",rows:period==="24h"?[]:rows};
    }
    return route.fulfill({json:result});
  });
  await page.goto("/manage/platform/supplier-quality");
  const body=page.locator("tbody tr");
  await expect(body).toHaveCount(3);
  await expect(body.first()).toContainText("Orion");
  await expect(body.first()).toContainText("375 ms");
  await expect(body.first()).toContainText("96.67%");
  await expect(body.first()).toContainText("重试 10 次");
  await expect(body.last()).toContainText("仅重试");
  const fits = async()=>{
    await expect.poll(()=>page.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth)).toBeTruthy();
    await expect.poll(()=>page.locator(".th-table").evaluate(el=>el.scrollWidth-el.clientWidth)).toBeLessThanOrEqual(1);
  };
  await fits();
  await page.screenshot({path:info.outputPath("desktop.png")});
  await page.getByRole("button",{name:"首个输出",exact:true}).click();
  await expect(body.first()).toContainText("Lyra");
  await expect(body.last()).toContainText("Nova");
  await page.getByRole("button",{name:"首个输出",exact:true}).click();
  await expect(body.last()).toContainText("Nova");
  await body.first().getByRole("button",{name:"chat-pro"}).click();
  await expect(body).toHaveCount(2);
  const search=page.getByRole("searchbox",{name:"搜索供应商、模型或池"});
  await search.fill("ori");
  await expect(body).toHaveCount(1);
  await body.first().getByRole("button",{name:"详情"}).click();
  const panel=page.getByRole("dialog");
  await expect(panel).toContainText("65.2 t/s");
  await expect(panel).toContainText("104 次");
  await expect(panel).toContainText("超时");
  await expect(panel).toContainText("108 / 110");
  await expect(panel).toContainText("80% · 8 / 10");
  await expect.poll(()=>panel.evaluate(el=>el.getBoundingClientRect().right<=window.innerWidth+1)).toBeTruthy();
  await page.screenshot({path:info.outputPath("detail.png")});
  await page.keyboard.press("Escape");
  await expect(panel).not.toBeVisible();
  await expect(search).toHaveValue("ori");
  await page.getByRole("button",{name:"清除筛选"}).click();
  await page.getByRole("combobox",{name:"响应方式"}).selectOption("standard");
  await expect(body).toHaveCount(1);
  await expect(body).toContainText("Nova");
  await expect(body).not.toContainText("t/s");
  await page.getByRole("button",{name:"清除筛选"}).click();
  await search.fill("lyra");
  expect(periods).toEqual(["7d"]);
  await page.getByRole("button",{name:"近 24 小时"}).click();
  await expect(page.getByText("这段时间没有已结束的上游调用")).toBeVisible();
  await page.getByRole("button",{name:"近 30 天"}).click();
  await expect(search).toHaveValue("lyra");
  await expect(body).toHaveCount(1);
  await expect(body).toContainText("Lyra");
  await page.getByRole("button",{name:"清除筛选"}).click();
  await expect(body).toHaveCount(3);
  expect(periods).toEqual(["7d","24h","30d"]);
  await page.getByLabel("显示主题").first().selectOption("dark");
  for(const [width,locale] of [[1024,"en"],[768,"ja"],[390,"ru"],[360,"hi"],[390,"ms"],[360,"th"]] as const){
    await page.setViewportSize({width,height:950});
    await page.getByTestId("language-selector").first().selectOption(locale);
    await expect(page.getByRole("heading",{name:translate(locale,"供应商质量"),exact:true})).toBeVisible();
    await fits();
    if (width===1024) {
      await page.getByRole("button",{name:translate(locale,"样本量"),exact:true}).click();
      await expect(body.first()).toContainText("Orion");
    }
    if(width===1024||locale==="ru") await page.screenshot({path:info.outputPath(locale+".png")});
    await page.setViewportSize({width:1280,height:900});
    await fits();
  }
});
