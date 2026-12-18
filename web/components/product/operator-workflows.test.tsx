// @vitest-environment jsdom
import { render,fireEvent,screen,waitFor,cleanup } from "@testing-library/react";
import { QueryClient,QueryClientProvider } from "@tanstack/react-query";
import { afterEach,expect,it,vi } from "vitest";
import { OperatorSubjectPanel,OperatorWorkflowScreen } from "./operator-workflows";
import { ResourceCollection,ResourceScreen } from "./operator-resources";
import { DataExportsScreen } from "./data-exports";
import { TakeoversScreen } from "./takeovers";
import { SalesSettings } from "./atg-inventory";
import type { Entity,ResourcePage,Session } from "@/lib/contracts";

let currentSession: Session;
vi.mock("./context", () => ({ useProduct: () => ({ session: currentSession }) }));
afterEach(() => { cleanup(); vi.unstubAllGlobals(); window.history.replaceState({}, "", "/"); });
function staff(permissions: string[], kind: "platform" | "oem" | "channel" = "oem") { currentSession = { kind: "staff", staff: { id: "staff-1", email: "staff@example.test", display_name: "负责人" }, workspaces: [{ operator: { id: "operator-one", name: "山海服务", kind, brand_id: "brand-one" }, permissions }] }; }
function page(items: Entity[] = [], extra: Partial<ResourcePage> = {}): ResourcePage { return { search_supported: true, status_supported: true, title: "业务记录", description: "精确归属的原业务记录", items: items.map(item => ({...item,presentation:item.presentation || {title:item.id,labels:{}}})), columns: [{ key: "id", label: "编号", kind: "text" }], operations: [], row_operations: [], ...extra }; }
function show(content: React.ReactNode) { const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } }); return render(<QueryClientProvider client={cache}>{content}</QueryClientProvider>); }
function response(data: unknown) { return new Response(JSON.stringify(data), { status: 200, headers: { "content-type": "application/json" } }); }

it("saves one public receive address per USDT network while preserving bank and payout currencies",async()=>{
  staff(["payments.manage"]);
  const bank={id:"bank",name:"wire",currencies:["USD"],provider:"offline",instructions:"wire only",enabled:true};
  const settings={version:5,currencies:["USD"],withdrawal_minimum:"50",tiers:[],methods:[bank]};
  const saves:unknown[]=[];
  vi.stubGlobal("fetch",async(url:string,init?:RequestInit)=>{
    if(init?.method==="POST"&&String(url).endsWith("/settings")){
      const input=JSON.parse(String(init.body));
      saves.push(input);
      return response({...input,version:6});
    }
    return response(settings);
  });
  show(<SalesSettings operatorID="operator-one"/>);
  fireEvent.click(await screen.findByRole("button",{name:"USDT-TRC20"}));
  fireEvent.click(screen.getByRole("button",{name:"USDT-BEP20"}));
  expect(screen.queryByRole("button",{name:"USDT-TRC20"})).toBeNull();
  const tron="TDp4x8kCJ6aHz8wnqZgkaVQAm2ajH1og3L",bsc="0xfB6916095ca1df60bB79Ce92cE3Ea74c37c5d359";
  fireEvent.change(screen.getByLabelText(/^TRON .*收款地址/),{target:{value:" "+tron+" "}});
  fireEvent.change(screen.getByLabelText(/^BNB Smart Chain .*收款地址/),{target:{value:bsc}});
  fireEvent.click(screen.getByRole("button",{name:"保存销售设置"}));
  await waitFor(()=>expect(saves).toEqual([{...settings,methods:[bank,
    {id:"",name:"USDT-TRC20",currencies:["USDT"],provider:"usdt_trc20",instructions:"",address:tron,enabled:true},
    {id:"",name:"USDT-BEP20",currencies:["USDT"],provider:"usdt_bep20",instructions:"",address:bsc,enabled:true},
  ]}]));
});

it("exports through one content/date form and retries uncertain submission without changing the request", async () => {
  staff(["reports.export"]);
  const attempts: {body:unknown; key:string|null}[]=[];
  const fetch=vi.fn(async (_input,init)=>{
    if(String(_input).endsWith("/exports/preview"))return response({...JSON.parse(String(init.body)),record_count:12,row_count:12,limit:100000,can_export:true,over_limit:false});
    if(init?.method==="POST") {
      attempts.push({body:JSON.parse(String(init.body)),key:new Headers(init.headers).get("Idempotency-Key")});
      if(attempts.length===1) throw new TypeError("connection reset");
      return response({id:"export-one",status:"queued"});
    }
    return response(page([{id:"expired-export",status:"expired",values:{kind:"orders",from_at:"2026-10-01T00:00:00Z",to_at:"2026-10-02T00:00:00Z",created_at:"2026-10-02T00:00:00Z",expires_at:"2026-10-03T00:00:00Z",row_count:0}}]));
  });
  vi.stubGlobal("fetch",fetch);
  show(<DataExportsScreen operatorID="operator-one"/>);
  await screen.findAllByText("已过期");
  await screen.findByText("12");
  expect(screen.queryByRole("option",{name:"经营报表"})).toBeNull();
  expect(screen.queryByText(/限定主体/)).toBeNull();
  fireEvent.click(screen.getByRole("button",{name:"生成 CSV",exact:true}));
  await screen.findByText("提交结果待确认，请重试原操作，避免重复生成。");
  expect((screen.getByLabelText("导出内容") as HTMLSelectElement).disabled).toBe(true);
  fireEvent.click(screen.getByRole("button",{name:"重试读取"}));
  await screen.findByText("导出已提交，生成后可在下方下载。");
  expect(attempts).toHaveLength(2);expect(attempts[1]).toEqual(attempts[0]);
  expect(Object.keys(attempts[0].body as object).sort()).toEqual(["from","kind","to"]);
  expect(screen.queryByRole("link",{name:"下载 CSV"})).toBeNull();
});

it("keeps a platform request export on the operator selected during preview", async () => {
  staff(["reports.export", "platform.manage"], "platform");
  const requests: Record<string, unknown>[] = [];
  vi.stubGlobal("fetch", vi.fn(async (input, init) => {
    if (String(input).endsWith("/exports/preview")) {
      const payload = JSON.parse(String(init.body));
      return response({ ...payload, locale: "en", request_scope: payload.filter ? "subject" : "platform",
        record_count: payload.filter ? 27 : 83, row_count: payload.filter ? 27 : 83, limit: 100000, can_export: true, over_limit: false });
    }
    if (init?.method === "POST") {
      requests.push(JSON.parse(String(init.body)));
      return response({ id: "export-file", status: "queued" });
    }
    return response(page([], {request_subjects:[{operator_id:"oem-test",name:"测试 OEM"}]}));
  }));
  show(<DataExportsScreen operatorID="operator-one"/>);
  fireEvent.change(screen.getByLabelText("导出内容"), { target: { value: "requests" } });
  await screen.findByText("83");
  expect(screen.getByRole("option",{name:"全部经营空间"})).toBeTruthy();
  await screen.findByRole("option",{name:"测试 OEM"});
  fireEvent.change(screen.getByLabelText("调用所属经营方"), { target: { value: "oem-test" } });
  await screen.findByText("27");
  expect(screen.getByText(/English/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button",{name:"生成 CSV",exact:true}));
  await screen.findByText("导出已提交，生成后可在下方下载。");
  expect(requests).toEqual([expect.objectContaining({kind:"requests", filter:{subject_id:"oem-test"}})]);
});

it("does not fetch a business resource outside the current explicit scope", () => {
  staff(["customers.read"]);
  const fetch = vi.fn(); vi.stubGlobal("fetch", fetch);
  show(<OperatorWorkflowScreen operatorID="operator-one" resource="payments" />);
  expect(screen.getByText("没有查看权限")).toBeTruthy();
  expect(fetch).not.toHaveBeenCalled();
});

it("preserves row allowed_actions and operation permissions in the new business collection", () => {
  staff(["orders.read"]);
  show(<ResourceCollection operatorID="operator-one" resource="orders" embedded page={page([{ id: "order-one", status: "pending", values: {}, allowed_actions: [] }], { operations: [{ name: "new", label: "越权新增", method: "POST", path: "/api/v1/operators/operator-one/orders", fields: [], permission: "sales.manage" }], row_operations: [{ name: "fulfill", label: "重试交付", method: "POST", path: "/api/v1/operators/operator-one/orders/{id}/fulfill", fields: [] }] })} />);
  expect(screen.queryByRole("button", { name: "越权新增" })).toBeNull();
  expect(screen.queryByRole("button", { name: "重试交付" })).toBeNull();
  expect(screen.getByRole("button", { name: /查看并办理/ })).toBeTruthy();
});

it("opens exact customer context and pages one section while retaining its business tabs", async () => {
  staff(["customers.read", "orders.read", "ledger.read"]);
  const customer: Entity = { id: "customer-a", status: "active", values: { name: "林同学", email: "lin@example.test" } };
  const first = { subject: customer, sections: [{ resource: "orders", title: "订单", page: page([{ id: "order-one", values: {} }], { next_cursor: "next-order" }) }, { resource: "assets", title: "四类资产", page: page([{ id: "wallet-a", values: {} }]) }] };
  const fetch = vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input);
    expect(url).toContain("/customer-context/customer-a");
    return response(url.includes("cursor=") ? { subject: customer, sections: [{ resource: "orders", title: "订单", page: page([{ id: "order-two", values: {} }]) }] } : first);
  });
  vi.stubGlobal("fetch", fetch);
  show(<OperatorSubjectPanel operatorID="operator-one" resource="customers" row={customer} close={() => {}} />);
  await screen.findByText("order-one");
  expect(fetch).toHaveBeenCalledTimes(1);
  fireEvent.click(screen.getByRole("tab", { name: "四类资产" }));
  expect(screen.getByText("wallet-a")).toBeTruthy();
  expect(fetch).toHaveBeenCalledTimes(1);
  fireEvent.click(screen.getByRole("tab", { name: "订单" }));
  fireEvent.click(screen.getByRole("button", { name: "下一页关联记录" }));
  await screen.findByText("order-two");
  expect(screen.getByRole("tab", { name: "四类资产" })).toBeTruthy();
  expect(String(fetch.mock.calls[1]?.[0])).toContain("section=orders&cursor=next-order");
  fireEvent.click(screen.getByRole("button", { name: "上一页关联记录" }));
  expect(screen.getByText("order-one")).toBeTruthy();
});

it("forwards an exact record deep link to the authoritative resource query", async () => {
  staff(["staff.read"]);
  const fetch = vi.fn(async (input: RequestInfo | URL) => { expect(String(input)).toBe("/api/v1/operators/operator-one/staff?record=case-a"); return response(page([{ id: "case-a", values: {} }, { id: "leg-a", values: { case_id: "case-a" } }])); });
  vi.stubGlobal("fetch", fetch);
  show(<ResourceScreen operatorID="operator-one" resource="staff" record="case-a" />);
  await screen.findByText("leg-a");
  expect(screen.getByText("正在办理关联事项", { exact: false })).toBeTruthy();
  expect(screen.getByRole("link", { name: "返回全部记录" }).getAttribute("href")).toBe("/manage/operator-one/staff");
});

it("edits the existing theme in place with its saved fields and version", async () => {
  staff(["branding.read", "branding.manage"]);
  let submitted: unknown;
  vi.stubGlobal("fetch", vi.fn(async (input, init) => { expect(String(input)).toBe("/api/v1/operators/operator-one/branding"); submitted = JSON.parse(String(init?.body)); return response({ id: "operator-one", status: "updated" }); }));
  show(<ResourceCollection embedded operatorID="operator-one" resource="branding" page={page([{ id: "operator-one", version: 11, values: { target_operator_id: "operator-one", primary_color: "#123456" } }], { row_operations: [{ name: "theme", label: "编辑网站外观", method: "POST", path: "/api/v1/operators/operator-one/branding", permission: "branding.manage", fields: [{ name: "values.primary_color", label: "主色", kind: "text" }, { name: "expected_version", label: "当前版本", kind: "hidden", default_value: 0 }] }] })} />);
  fireEvent.click(screen.getByRole("button", { name: "编辑网站外观" }));
  expect((screen.getByLabelText("主色", { exact: true }) as HTMLInputElement).value).toBe("#123456");
  fireEvent.input(screen.getByLabelText("主色", { exact: true }), { target: { value: "#654321" } });
  expect(screen.queryByLabelText("客户支持网址（可选）")).toBeNull();
  expect((screen.getByLabelText("主色", { exact: true }) as HTMLInputElement).value).toBe("#654321");
  fireEvent.click(screen.getByRole("button", { name: "保存外观", exact: true }));
  await waitFor(() => expect(submitted).toEqual({ values: { primary_color: "#654321",background_color:null,text_color:null,logo_url:null }, expected_version: 11 }));
});

const takeover = {
 id:"takeover-one",channel_id:"channel-one",channel_name:"示例渠道",brand_operator_id:"operator-one",state:"completed",evidence:"双方已核实",requested_by:"staff-1",snapshot:null,snapshot_fingerprint:"snapshot-one",created_at:"2026-10-16T00:00:00Z",
};

it("shows takeover facts without offering ungranted financial or preparation actions", async () => {
  staff(["takeovers.read"]);
  vi.stubGlobal("fetch", vi.fn(async () => response({ items: [takeover], channels: [] })));
  show(<TakeoversScreen operatorID="operator-one" />);
  await screen.findByRole("heading", { name: "示例渠道" });
  expect(screen.queryByRole("button", { name: "登记实际收付款" })).toBeNull();
  expect(screen.queryByRole("button", { name: "接管渠道" })).toBeNull();
});

it("retries uncertain takeover preparation with the same channel and key",async()=>{
 staff(["takeovers.read","cooperation.manage"]);
 const submissions:{body:unknown;key:string|null}[]=[];
 vi.stubGlobal("fetch",vi.fn(async(_input,init)=>{
  if(init?.method==="POST"){submissions.push({body:JSON.parse(String(init.body)),key:new Headers(init.headers).get("Idempotency-Key")});if(submissions.length===1)throw new TypeError("connection reset");return response({...takeover,state:"cancelled"})}
  return response({items:[],channels:[{id:"channel-one",name:"示例渠道",legal_name:"渠道",lifecycle:"active"}]})
 }));
 show(<TakeoversScreen operatorID="operator-one"/>);
 fireEvent.click(await screen.findByRole("button",{name:"接管渠道"}));
 fireEvent.change(screen.getByLabelText("直属渠道"),{target:{value:"channel-one"}});
 fireEvent.change(screen.getByLabelText("补充说明（可选）"),{target:{value:"商定接管客户"}});
 fireEvent.click(screen.getByRole("checkbox"));fireEvent.click(screen.getByRole("button",{name:"开始准备"}));
 await screen.findByRole("button",{name:"重试原操作"});
 expect((screen.getByRole("button",{name:"关闭办理面板"}) as HTMLButtonElement).disabled).toBe(false);
 fireEvent.click(screen.getByRole("button",{name:"重试原操作"}));
 await waitFor(()=>expect(screen.queryByRole("dialog")).toBeNull());
 expect(submissions).toHaveLength(2);expect(submissions[0]).toEqual(submissions[1]);
 expect(submissions[0].body).toEqual({channel_id:"channel-one",evidence:"商定接管客户"});
});

it("shows a direct completed takeover and its late exit notice as one channel matter",async()=>{
 staff(["*"],"channel");
 const item={id:"takeover",channel_id:"operator-one",channel_name:"原渠道",brand_operator_id:"brand-owner",state:"completed",requested_by:"owner",evidence:"",snapshot:null,snapshot_fingerprint:"snapshot",cash_money:"0",created_at:"2026-11-08T00:00:00Z",completed_at:"2026-11-08T01:00:00Z"};
 vi.stubGlobal("fetch",vi.fn(async()=>response({items:[item],channels:[],can_notify:false,notices:[{id:"notice",operator_id:"operator-one",operator_name:"原渠道",kind:"channel",note:"旧页面留下的通知",created_at:"2026-11-08T02:00:00Z"}]})));
 show(<TakeoversScreen operatorID="operator-one"/>);
 await screen.findByRole("heading",{name:"停业与接管"});
 expect(screen.getAllByRole("heading",{name:"原渠道"})).toHaveLength(1);
 expect(screen.getByText("旧页面留下的通知")).toBeTruthy();
 expect(screen.queryByRole("button",{name:"通知品牌办理退出"})).toBeNull();
 expect(screen.queryByRole("button",{name:"接管渠道"})).toBeNull();
});

it("hides stale business actions in a taken-over workspace while retaining historical invoice actions",()=>{
 staff(["*"],"channel");
 if(currentSession.kind!=="staff")throw new Error("staff fixture");
 currentSession.workspaces[0].transition={state:"completed",brand_name:"品牌",takeover_id:"takeover"};
 const create={name:"create",label:"销售设置",method:"POST" as const,path:"/api/v1/operators/operator-one/atg/settings",fields:[]};
 const invoice={name:"register",label:"登记实际开票结果",method:"POST" as const,path:"/api/v1/operators/operator-one/invoices/{id}/register",fields:[]};
 show(<><ResourceCollection operatorID="operator-one" resource="sales" page={page([],{operations:[create]})}/><ResourceCollection operatorID="operator-one" resource="invoices" page={page([{id:"invoice",values:{}}],{row_operations:[invoice]})}/></>);
 expect(screen.queryByRole("button",{name:"销售设置"})).toBeNull();
 expect(screen.getByRole("button",{name:"登记实际开票结果"})).toBeTruthy();
});


it("opens OEM SMTP with safe form defaults instead of inherited redacted row values", async () => {
 staff(["branding.manage", "mail.read"]);
 show(<ResourceCollection operatorID="operator-one" resource="mail" embedded page={page([{id:"operator-one",values:{mode:"platform",enabled:false,port:0,security:""}}],{operations:[{name:"configure",label:"保存邮件服务配置",method:"POST",path:"/api/v1/operators/operator-one/mail",permission:"branding.manage",fields:[
 {name:"mode",label:"邮件发送方式",kind:"select",default_value:"platform",options:[{value:"platform",label:"使用平台默认服务"},{value:"custom",label:"使用本品牌的 SMTP"}]},
 {name:"port",label:"端口",kind:"integer",default_value:587,visible_when:{field:"mode",values:["custom"]}},
 {name:"security",label:"传输方式",kind:"select",default_value:"starttls",options:[{value:"starttls",label:"STARTTLS"},{value:"tls",label:"TLS"}],visible_when:{field:"mode",values:["custom"]}},
 {name:"from",label:"已授权发信地址",kind:"email",visible_when:{field:"mode",values:["custom"]}}
 ]}]})}/>);
 fireEvent.click(screen.getByRole("button",{name:"保存邮件服务配置",exact:true}));
 fireEvent.change(screen.getByLabelText("邮件发送方式",{exact:true}),{target:{value:"custom"}});
 expect((screen.getByLabelText("端口",{exact:true}) as HTMLInputElement).value).toBe("587");
 expect((screen.getByLabelText("传输方式",{exact:true}) as HTMLSelectElement).value).toBe("starttls");
 expect(screen.getByLabelText("已授权发信地址",{exact:true})).toBeTruthy();
 expect(screen.queryByRole("heading",{name:"时间与有效期",exact:true})).toBeNull();
});
