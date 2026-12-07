// @vitest-environment jsdom
import {act,render,fireEvent,screen,waitFor,cleanup,within} from "@testing-library/react";
import {QueryClient,QueryClientProvider} from "@tanstack/react-query";
import {afterEach,expect,it,vi} from "vitest";
import {OperationForm} from "./operation-form";
import { MonetaryProvider } from "./monetary";
import type {Operation,Entity,JSONValue,Monetary} from "@/lib/contracts";
afterEach(()=>{cleanup();sessionStorage.clear();vi.unstubAllGlobals();vi.restoreAllMocks();vi.useRealTimers()});
function show(operation:Operation,row?:Entity){const cache=new QueryClient({defaultOptions:{queries:{retry:false}}});return render(<QueryClientProvider client={cache}><MonetaryProvider value={{currency:"USD",atg_per_unit:"1",status:"locked",version:1}}><OperationForm operatorID={operation.path.startsWith("/api/v1/me/")?undefined:"operator-one"} operation={operation} row={row}/></MonetaryProvider></QueryClientProvider>)}

const topupOperation: Operation = {name:"topup",label:"创建充值订单",method:"POST",path:"/api/v1/me/topups",fields:[{name:"amount_money",label:"充值金额",kind:"decimal",required:true,default_value:"2"},{name:"external_method_id",label:"收款方式",kind:"select",required:true,default_value:"kvoucher",options:[{value:"kvoucher",label:"KVoucher"}]}]};
it.each(["created", "outcome_unknown"])("reserves a payment tab on submit and preserves the %s order", async payment_state => {
  const open = vi.spyOn(window, "open").mockReturnValue(null);
  const notice = "支付通道返回的币种或金额与本单报价不一致，付款已暂停。请保留原订单并联系经营方核实。";
  const order = { id: "topup-window-test", kind: "topup", status: "pending", payment_state, operator_name: "Test", amount_money: "2", paid_money: "0", created_at: new Date().toISOString(), ...(payment_state === "created" ? {payment_action:{kind:"form",gkash_opened:false,currency:"MYR",amount:"8.26"}} : {payment_notice:notice}) };
  const fetch = vi.fn(async () => Response.json({id:order.id,status:order.status,order,...(payment_state === "outcome_unknown" ? {message:notice} : {})}));
  vi.stubGlobal("fetch", fetch);
  show(topupOperation);
  fireEvent.click(screen.getByRole("button",{name:"创建充值订单",exact:true}));
  expect(await screen.findByText(order.id)).toBeTruthy();
  expect(open).toHaveBeenCalledTimes(1);
  if (payment_state === "created") {
    expect(await screen.findByText("付款窗口未能打开。请允许弹出窗口后从原订单继续。")).toBeTruthy();
    expect(screen.getByRole("button",{name:"前往 GKash 付款",exact:true})).toBeTruthy();
  }
  else {
    expect(screen.getAllByText(notice).length).toBeGreaterThan(0);
    expect(screen.queryByRole("button",{name:"前往 GKash 付款",exact:true})).toBeNull();
  }
  expect(fetch).toHaveBeenCalledTimes(1);
});

const receiptOperation: Operation = {name:"receipt",label:"登记人工核实收款",method:"POST",path:"/api/v1/operators/operator-one/payments",fields:[
  {name:"gross_money",label:"收款总额（扣手续费前） 结算币种",kind:"decimal",required:true},
  {name:"fee_status",label:"收款手续费核实状态",kind:"select",required:true,default_value:"pending",options:[{value:"pending",label:"稍后核实"},{value:"confirmed",label:"金额已核实"}]},
  {name:"fee_money",label:"己方承担的收款手续费 结算币种",kind:"decimal",required:true,visible_when:{field:"fee_status",values:["confirmed"]}},
]};
it("shows exact net receipt after merchant fees without submitting the derived amount",async()=>{
  const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"receipt-one",status:"confirmed"}),{status:200}));vi.stubGlobal("fetch",fetch);
  show(receiptOperation);
  fireEvent.change(screen.getByLabelText("收款总额（扣手续费前） USD",{exact:true}),{target:{value:"1000.000000000000000001"}});
  expect(screen.getByText("手续费待核实，净到账金额暂不确定。")).toBeTruthy();
  fireEvent.change(screen.getByLabelText("收款手续费核实状态",{exact:true}),{target:{value:"confirmed"}});
  fireEvent.change(screen.getByLabelText("己方承担的收款手续费 USD",{exact:true}),{target:{value:"10"}});
  expect(within(screen.getByRole("region",{name:"收款金额核对"})).getByLabelText("990.000000000000000001 USD")).toBeTruthy();
  fireEvent.click(screen.getByRole("button",{name:"登记人工核实收款",exact:true}));await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({gross_money:"1000.000000000000000001",fee_status:"confirmed",fee_money:"10"});
});
it("does not treat an unverified fee as zero or submit a stale hidden fee",async()=>{
  const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"receipt-two",status:"confirmed"}),{status:200}));vi.stubGlobal("fetch",fetch);
  show(receiptOperation);
  fireEvent.change(screen.getByLabelText("收款总额（扣手续费前） USD",{exact:true}),{target:{value:"1000"}});
  fireEvent.change(screen.getByLabelText("收款手续费核实状态",{exact:true}),{target:{value:"confirmed"}});
  fireEvent.change(screen.getByLabelText("己方承担的收款手续费 USD",{exact:true}),{target:{value:"0"}});
  expect(within(screen.getByRole("region",{name:"收款金额核对"})).getAllByLabelText("1000 USD")).toHaveLength(2);
  fireEvent.change(screen.getByLabelText("收款手续费核实状态",{exact:true}),{target:{value:"pending"}});
  expect(screen.getByText("手续费待核实，净到账金额暂不确定。")).toBeTruthy();
  fireEvent.click(screen.getByRole("button",{name:"登记人工核实收款",exact:true}));await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({gross_money:"1000",fee_status:"pending"});
});
it("uses the original gross receipt for later fee verification and blocks a negative net",async()=>{
  const fetch=vi.fn();vi.stubGlobal("fetch",fetch);
  show({name:"accounting",label:"核实手续费与结算",method:"POST",path:"/api/v1/operators/operator-one/payments/{id}/accounting",fields:[{name:"fee_money",label:"己方承担的收款手续费 结算币种",kind:"decimal",required:true}]},{id:"receipt-one",values:{gross_money:"100"}});
  fireEvent.change(screen.getByLabelText("己方承担的收款手续费 USD",{exact:true}),{target:{value:"1"}});
  expect(screen.getByLabelText("99 USD")).toBeTruthy();
  fireEvent.change(screen.getByLabelText("己方承担的收款手续费 USD",{exact:true}),{target:{value:"101"}});
  fireEvent.click(screen.getByRole("button",{name:"核实手续费与结算",exact:true}));
  expect(screen.getByRole("alert").textContent).toContain("己方收款手续费不能超过收款总额。");expect(fetch).not.toHaveBeenCalled();
});
it("selects named staff permissions and preserves existing extension grants",async()=>{
  const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"membership",status:"saved"}),{status:200}));vi.stubGlobal("fetch",fetch);
  show({name:"membership",label:"保存成员权限",method:"POST",path:"/api/v1/operators/operator-one/staff/{id}/membership",fields:[{name:"grants",label:"自定义权限",kind:"text",options:[{value:"catalog.manage",label:"维护平台模型与路由"},{value:"payments.manage",label:"管理收款"}]}]},{id:"membership",values:{grants:"catalog.manage,extension.inspect"}});
  expect((screen.getByRole("checkbox",{name:"维护平台模型与路由"})as HTMLInputElement).checked).toBe(true);
  expect((screen.getByRole("checkbox",{name:"现有扩展权限 · extension.inspect"})as HTMLInputElement).checked).toBe(true);
  fireEvent.click(screen.getByRole("checkbox",{name:"管理收款"}));fireEvent.click(screen.getByRole("checkbox",{name:"维护平台模型与路由"}));fireEvent.click(screen.getByRole("button",{name:"保存成员权限",exact:true}));
  await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({grants:"extension.inspect,payments.manage"});
});
it("retains hidden concurrency version and edits actual arrays without showing internal CAS fields",async()=>{const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"membership",status:"saved"}),{status:200}));vi.stubGlobal("fetch",fetch);show({name:"membership",label:"保存成员",method:"POST",path:"/api/v1/operators/operator-one/staff/{id}/membership",include_version:true,fields:[{name:"version",label:"内部版本",kind:"hidden",required:true},{name:"grants",label:"明确权限",kind:"csv",required:true}]},{id:"staff-one",version:7,values:{grants:["reports.view","catalog.manage"]}});expect(screen.queryByText("内部版本")).toBeNull();expect((screen.getByLabelText("明确权限",{exact:false}) as HTMLInputElement).value).toBe("reports.view,catalog.manage");fireEvent.click(screen.getByRole("button",{name:"保存成员",exact:true}));await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({version:7,grants:["reports.view","catalog.manage"]});await waitFor(()=>expect((screen.getByRole("button",{name:"本次操作已完成，关闭后查看最新记录"}) as HTMLButtonElement).disabled).toBe(true));});
it("only sends materials belonging to the selected payment driver",async()=>{const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"merchant-one",status:"pending_configuration"}),{status:200}));vi.stubGlobal("fetch",fetch);show({name:"configure",label:"保存材料",method:"POST",path:"/api/v1/operators/operator-one/payment-methods",fields:[{name:"driver",label:"通道",kind:"select",required:true,default_value:"stripe",options:[{value:"stripe",label:"Stripe"},{value:"wechat",label:"微信"}]},{name:"credentials.secret_key",label:"Stripe密钥",kind:"password",visible_when:{field:"driver",values:["stripe"]}},{name:"credentials.api_v3_key",label:"微信加密密钥",kind:"password",visible_when:{field:"driver",values:["wechat"]}}]});fireEvent.change(screen.getByLabelText("Stripe密钥"),{target:{value:"synthetic-stripe-secret"}});fireEvent.change(screen.getByLabelText("通道",{exact:false}),{target:{value:"wechat"}});expect(screen.queryByLabelText("Stripe密钥")).toBeNull();fireEvent.change(screen.getByLabelText("微信加密密钥"),{target:{value:"synthetic-wechat-key"}});fireEvent.click(screen.getByRole("button",{name:"保存材料",exact:true}));await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({driver:"wechat",credentials:{api_v3_key:"synthetic-wechat-key"}});});

it("serializes a hidden destination consent as a boolean",async()=>{const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"proposal",status:"awaiting_finance_verification"}),{status:200}));vi.stubGlobal("fetch",fetch);show({name:"destination",label:"确认剩余款目的地",method:"POST",path:"/api/v1/me/refunds/legs/leg/responsible-destination",fields:[{name:"responsible_execution",label:"本人同意",kind:"hidden",default_value:true}]});fireEvent.click(screen.getByRole("button",{name:"确认剩余款目的地",exact:true}));await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({responsible_execution:true});});

it("submits an OEM domain request for the current operator without a brand picker", async () => {
  const fetch = vi.fn(async () => new Response(JSON.stringify({ id: "domain-one", status: "pending" }), { status: 200 }));
  vi.stubGlobal("fetch", fetch);
  show({ name: "request", label: "申请域名验证", method: "POST", path: "/api/v1/operators/operator-one/domains", fields: [
    { name: "target_operator_id", label: "目标品牌经营方", kind: "hidden", required: true, default_value: "operator-one" },
    { name: "hostname", label: "品牌域名", kind: "text", required: true },
  ] });
  expect(screen.queryByRole("combobox", { name: /目标品牌经营方/ })).toBeNull();
  expect(screen.queryByText("目标品牌经营方")).toBeNull();
  fireEvent.change(screen.getByLabelText("品牌域名", { exact: true }), { target: { value: "brand.example.test" } });
  fireEvent.click(screen.getByRole("button", { name: "申请域名验证", exact: true }));
  await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({ target_operator_id: "operator-one", hostname: "brand.example.test" });
});

it("adds a supplier key with a name and keeps internal ids off the form", async () => {
  const fetch = vi.fn(async () => new Response(JSON.stringify({ id: "credential-new", status: "saved" }), { status: 200 }));
  vi.stubGlobal("fetch", fetch);
  show({ name: "credential", label: "添加供应商密钥", method: "POST", path: "/api/v1/operators/operator-one/providers", description: "填写名称和密钥。名称用来在列表里辨认这把密钥。", fields: [
    { name: "name", label: "凭据名称", kind: "text", required: true, help: "例如「OpenAI 生产」。以后可以只改名称，不必重新填写密钥。" },
    { name: "secret", label: "供应商密钥", kind: "password", required: true },
    { name: "enabled", label: "启用", kind: "boolean", required: true, default_value: true },
    { name: "expected_version", label: "当前版本（首次0）", kind: "hidden", required: true, default_value: 0 },
  ] });
  expect(screen.queryByText(/引用/)).toBeNull();
  expect(screen.queryByText("当前版本（首次0）")).toBeNull();
  expect(screen.queryByText("填写本次要保存的内容。")).toBeNull();
  expect(screen.getByRole("radiogroup", { name: "启用" })).toBeTruthy();
  expect((screen.getByRole("radio", { name: "是" }) as HTMLInputElement).checked).toBe(true);
  expect((screen.getByRole("radio", { name: "否" }) as HTMLInputElement).checked).toBe(false);
  fireEvent.click(screen.getByRole("button", { name: "添加供应商密钥", exact: true }));
  expect((await screen.findByRole("alert")).textContent).toContain("请填写凭据名称");
  expect(fetch).not.toHaveBeenCalled();
  fireEvent.change(screen.getByLabelText("凭据名称", { exact: true }), { target: { value: "OpenAI 生产" } });
  fireEvent.change(screen.getByLabelText("供应商密钥", { exact: true }), { target: { value: "sk-test" } });
  fireEvent.click(screen.getByRole("button", { name: "添加供应商密钥", exact: true }));
  await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({ name: "OpenAI 生产", secret: "sk-test", enabled: true, expected_version: 0 });
});

it("renames a supplier key without showing its ids or requiring a new secret", async () => {
  const fetch = vi.fn(async () => new Response(JSON.stringify({ id: "credential-one", status: "saved" }), { status: 200 }));
  vi.stubGlobal("fetch", fetch);
  const row: Entity = { id: "credential-one", version: 4, values: { id: "credential-one", name: "OpenAI 生产", provider_id: "provider-one", enabled: true, fingerprint: "abcdef123456" } };
  show({ name: "credential", label: "修改密钥", method: "POST", path: "/api/v1/operators/operator-one/providers", fields: [
    { name: "name", label: "凭据名称", kind: "text", required: true },
    { name: "secret", label: "新的供应商密钥", kind: "password" },
    { name: "enabled", label: "启用", kind: "boolean", required: true, default_value: true },
    { name: "id", label: "凭据", kind: "hidden" },
    { name: "provider_id", label: "供应商", kind: "hidden" },
    { name: "expected_version", label: "当前版本（首次0）", kind: "hidden", required: true, default_value: 0 },
  ] }, row);
  expect(screen.queryByText("凭据")).toBeNull();
  expect(screen.queryByDisplayValue("provider-one")).toBeNull();
  expect(screen.queryByText("选择实际业务记录，并填写本次要办理的事项。")).toBeNull();
  fireEvent.change(screen.getByLabelText("凭据名称", { exact: true }), { target: { value: "OpenAI 备用" } });
  fireEvent.click(screen.getByRole("button", { name: "修改密钥", exact: true }));
  await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({ name: "OpenAI 备用", enabled: true, id: "credential-one", provider_id: "provider-one", expected_version: 4 });
});

it.each([["gemini", "Gemini", "gemini-2.5-flash"], ["elevenlabs", "ElevenLabs", "eleven_multilingual_v2"]])("saves, displays, and clears the API Base URL for %s", async (provider, providerLabel, model) => {
  const choices = [{ value: "key-one", label: "测试供应商密钥", defaults: { provider_id: "provider-one" } }];
  const posts: Array<{ configuration: { supplier_model: Record<string, JSONValue> } }> = [];
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") {
      const body = JSON.parse(String(init.body));
      posts.push(body);
      return Response.json({ id: body.configuration.supplier_model.id, status: "saved" });
    }
    return Response.json({ items: String(input).includes("/references/credentials") ? choices : [] });
  }));
  const operation: Operation = { name: "model", label: "添加供应商模型", method: "POST", path: "/api/v1/operators/operator-one/providers", fields: [
    { name: "configuration", label: "供应商模型", kind: "json", required: true },
  ] };
  const first = show(operation);
  const connection = screen.getByRole<HTMLInputElement>("combobox", { name: /^供应商连接/ });
  await waitFor(() => expect(connection.disabled).toBe(false));
  fireEvent.focus(connection);
  fireEvent.click(await screen.findByRole("option", { name: choices[0].label }));
  await waitFor(() => expect(connection.value).toBe(choices[0].label));
  fireEvent.change(screen.getByRole("combobox", { name: /^接口协议/ }), { target: { value: provider } });
  expect((screen.getByRole("option", { name: providerLabel }) as HTMLOptionElement).selected).toBe(true);
  const baseURL = "https://upstream.example/proxy";
  fireEvent.change(screen.getByRole("textbox", { name: /^API Base URL/ }), { target: { value: baseURL } });
  fireEvent.change(screen.getByRole("textbox", { name: /^供应商模型名称/ }), { target: { value: model } });
  fireEvent.click(screen.getByRole("checkbox", { name: provider === "gemini" ? "对话" : "语音生成", exact: true }));
  fireEvent.click(screen.getByRole("button", { name: "添加供应商模型", exact: true }));
  await waitFor(() => expect(posts).toHaveLength(1));
  const saved = posts[0].configuration.supplier_model;
  expect(saved).toMatchObject({ provider, model, base_url: baseURL });
  first.unmount();

  show({ ...operation, label: "编辑供应商模型" }, { id: String(saved.id), version: 1, values: saved });
  const input = screen.getByRole<HTMLInputElement>("textbox", { name: /^API Base URL/ });
  expect(input.value).toBe(baseURL);
  await waitFor(() => expect(input.disabled).toBe(false));
  fireEvent.change(input, { target: { value: "" } });
  fireEvent.click(screen.getByRole("button", { name: "编辑供应商模型", exact: true }));
  await waitFor(() => expect(posts).toHaveLength(2));
  expect(posts[1].configuration.supplier_model).not.toHaveProperty("base_url");
});

it("refuses a commission withdrawal minimum below one settlement unit before saving the rule", async () => {
  const fetch = vi.fn();
  vi.stubGlobal("fetch", fetch);
  show({ name: "policy", label: "设置邀请与分佣规则", method: "POST", path: "/api/v1/operators/operator-one/commissions", fields: [
    { name: "minimum_money", label: "佣金最低提现 结算币种", kind: "decimal", required: true },
  ] });
  fireEvent.change(screen.getByLabelText("佣金最低提现 USD", { exact: true }), { target: { value: "0.999" } });
  fireEvent.click(screen.getByRole("button", { name: "设置邀请与分佣规则", exact: true }));
  expect((await screen.findByRole("alert")).textContent).toContain("佣金最低提现不能小于 1 USD。");
  expect(fetch).not.toHaveBeenCalled();
});

it("groups registration validity with gifts and confirmation with commissions", () => {
  show({ name: "policy", label: "发布资格与奖励政策", method: "POST", path: "/api/v1/operators/operator-one/commissions", fields: [
    { name: "threshold_money", label: "终身资格累计净消费门槛 结算币种", kind: "decimal", required: true },
    { name: "confirmation_days", label: "消费确认等待天数", kind: "integer", required: true, default_value: 30 },
    { name: "invitee_atg", label: "受邀人注册赠送 ATG", kind: "decimal", required: true },
    { name: "reward_validity_days", label: "注册奖励有效天数", kind: "integer", required: true, default_value: 30 },
  ] });
  const gifts = screen.getByRole("heading", { name: "注册赠送" }).closest("section");
  const commissions = screen.getByRole("heading", { name: "两级佣金" }).closest("section");
  const qualification = screen.getByRole("heading", { name: "成为 KOL" }).closest("section");
  expect(gifts?.textContent).toContain("注册奖励有效天数");
  expect(gifts?.textContent).toContain("受邀人注册赠送 ATG");
  expect(commissions?.textContent).toContain("消费确认等待天数");
  expect(qualification?.textContent).not.toContain("消费确认等待天数");
});

function mount(operation: Operation, props: Partial<React.ComponentProps<typeof OperationForm>> = {}, monetary: Monetary = { currency: "USD", atg_per_unit: "1", status: "locked", version: 1 }) {
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={cache}><MonetaryProvider value={monetary}><OperationForm operatorID={operation.path.startsWith("/api/v1/me/") ? undefined : "operator-one"} operation={operation} {...props} /></MonetaryProvider></QueryClientProvider>);
}
function priceOperation(configuration:JSONValue):Operation{return {name:"price",label:"发布价格版本",method:"POST",path:"/api/v1/operators/operator-one/pricing",fields:[{name:"configuration",label:"配置 JSON",kind:"json",required:true,default_value:configuration}]};}
function priceConfig():JSONValue{return {action:"price",evidence:"verified-notice",price:{id:"price-new",model_id:"model-one",scope:{kind:"retail",seller_id:"operator-one"},layer:"regular",effective_at:"2026-12-01T00:00:00Z",rule:{mode:"manual",components:[{key:"input_tokens",unit:"token",per:"1000000",rate:"1.000000000000000001"}]},published:true},provider_extension:{exact:"0.000000000000000000000001"}};}
function referenceFetch(){return vi.fn(async(input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify(String(input).includes("/references/")?{items:[{value:"model-one",label:"业务模型一"}]}:{id:"saved",status:"published"}),{status:200}));}

it("edits a component price as an exact string and drops unknown fields",async()=>{
  const fetch=referenceFetch();vi.stubGlobal("fetch",fetch);mount(priceOperation(priceConfig()));
  expect(screen.queryByRole("button",{name:"添加阶梯",exact:true})).toBeNull();
  const rate=screen.getByLabelText(/^ATG 单价/);
  fireEvent.change(rate,{target:{value:"0.000000000000000000000001"}});
  fireEvent.click(screen.getByRole("button",{name:"发布价格版本",exact:true}));
  await waitFor(()=>expect(fetch.mock.calls.some(call=>call[1]?.method==="POST")).toBe(true));
  const call=fetch.mock.calls.find(call=>call[1]?.method==="POST")!;
  const payload=JSON.parse(String(call[1]?.body));
  expect(payload.configuration.price.rule.components[0]).toEqual({key:"input_tokens",unit:"token",per:"1000000",rate:"0.000000000000000000000001"});
  expect(payload.configuration.provider_extension).toBeUndefined();
  expect(payload.configuration.price.rule.components[0].tiers).toBeUndefined();
  expect(screen.queryByRole("button", { name: "添加分辨率" })).toBeNull();
});

it("prices an image resolution from the component card and leaves audio unchanged", async () => {
  const fetch = referenceFetch();
  vi.stubGlobal("fetch", fetch);
  mount(priceOperation({ action: "price", evidence: "verified-notice", price: { id: "price-new", model_id: "model-one", scope: { kind: "retail", seller_id: "operator-one" }, layer: "regular", effective_at: "2026-12-01T00:00:00Z", rule: { mode: "manual", components: [
    { key: "output_image_images", label: "图片生成 · 输出图片", unit: "image", per: "1", rate: "3" },
    { key: "input_audio_seconds", label: "语音转写 · 输入音频", unit: "second", per: "1", rate: "1" },
  ] }, published: true } }));
  expect(screen.getAllByRole("button", { name: "添加分辨率" })).toHaveLength(1);
  fireEvent.click(screen.getByRole("button", { name: "添加分辨率" }));
  fireEvent.change(screen.getByLabelText("分辨率 1"), { target: { value: "1024x1024" } });
  fireEvent.change(screen.getByLabelText("该分辨率的 ATG 单价 1"), { target: { value: "8" } });
  fireEvent.click(screen.getByRole("button", { name: "发布价格版本", exact: true }));
  await waitFor(() => expect(fetch.mock.calls.some(call => call[1]?.method === "POST")).toBe(true));
  const call = fetch.mock.calls.find(call => call[1]?.method === "POST")!;
  const payload = JSON.parse(String(call[1]?.body));
  expect(payload.configuration.price.rule.components).toEqual([
    { key: "output_image_images", label: "图片生成 · 输出图片", unit: "image", per: "1", rate: "3" },
    { key: "output_image_images:1024x1024", label: "图片生成 · 输出图片 · 1024x1024", unit: "image", per: "1", rate: "8" },
    { key: "input_audio_seconds", label: "语音转写 · 输入音频", unit: "second", per: "1", rate: "1" },
  ]);
});

it("requires an effective time for a price revision and scrolls its error into view", async () => {
  const previous = HTMLElement.prototype.scrollIntoView;
  const scroll = vi.fn();
  HTMLElement.prototype.scrollIntoView = scroll;
  try {
    const fetch = referenceFetch();
    vi.stubGlobal("fetch", fetch);
    mount(priceOperation(priceConfig()), { row: { id: "model-one", values: { priced_scopes: { "retail:operator-one:": true } } } });
    const time = screen.getByLabelText("生效时间");
    fireEvent.change(time, { target: { value: "" } });
    fireEvent.click(screen.getByRole("button", { name: "发布价格版本", exact: true }));
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain("生效时间");
    await waitFor(() => expect(scroll.mock.instances).toContain(alert.parentElement));
    expect(fetch.mock.calls.filter(call => call[1]?.method === "POST")).toHaveLength(0);
  } finally {
    HTMLElement.prototype.scrollIntoView = previous;
  }
});

const billingOperation: Operation = {
  name: "template", label: "设置计费模板", method: "POST", path: "/api/v1/operators/operator-one/pricing",
  fields: [{ name: "configuration", label: "配置 JSON", kind: "json", required: true }],
};
const chatBilling = { input: [{ modality: "all", template: "tokens" }], output: [] };

function billingRow(effectiveAtRequired: boolean): Entity {
  return { id: "model-one", version: 4, values: {
    billing: { chat: chatBilling }, billing_effective_at_required: effectiveAtRequired,
    configuration: { action: "billing", model_id: "model-one", operation: "chat", billing: chatBilling, expected_version: 4 },
  } };
}

it("requires an explicit effective time on the card for an enabled or listed model", async () => {
  const fetch = referenceFetch();
  vi.stubGlobal("fetch", fetch);
  mount(billingOperation, { row: billingRow(true) });
  const time = screen.getByLabelText("生效时间") as HTMLInputElement;
  const submit = screen.getByRole("button", { name: "设置计费模板", exact: true });
  expect(time.required).toBe(true);
  expect(time.value).toBe("");
  expect(time.closest("[data-config-path]")?.textContent).toContain("建议预留五分钟");
  fireEvent.click(submit);
  expect(within(time.closest("[data-config-path]") as HTMLElement).getByRole("alert").textContent).toContain("生效时间");
  expect(time.getAttribute("aria-invalid")).toBe("true");
  expect(document.activeElement).toBe(time);
  expect(fetch.mock.calls.some(call => call[1]?.method === "POST")).toBe(false);

  const soon = new Date(Date.now() + 120_000);
  const local = new Date(soon.getTime() - soon.getTimezoneOffset() * 60_000).toISOString().slice(0, 16);
  fireEvent.change(time, { target: { value: local } });
  fireEvent.click(submit);
  await waitFor(() => expect(fetch.mock.calls.some(call => call[1]?.method === "POST")).toBe(true));
  const payload = JSON.parse(String(fetch.mock.calls.find(call => call[1]?.method === "POST")?.[1]?.body));
  expect(payload.configuration).toEqual({ action: "billing", model_id: "model-one", operation: "chat", billing: chatBilling, expected_version: 4, effective_at: new Date(local).toISOString() });
});

it("updates the time requirement when the billing template model is selected, cleared or replaced", async () => {
  const choices = [
    { value: "active-model", label: "开放模型", defaults: { billing: { chat: chatBilling }, expected_version: 8, billing_effective_at_required: true } },
    { value: "draft-model", label: "草稿模型", defaults: { billing: { chat: chatBilling }, expected_version: 3, billing_effective_at_required: false } },
  ];
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") return Response.json({ id: "draft-model", status: "saved" });
    const url = new URL(String(input), "http://test.local");
    return Response.json({ items: url.searchParams.get("purpose") === "billing" ? choices : [] });
  });
  vi.stubGlobal("fetch", fetch);
  mount(billingOperation);
  const time = screen.getByLabelText("生效时间") as HTMLInputElement;
  const model = screen.getByRole("combobox", { name: "公开模型" });
  const submit = screen.getByRole("button", { name: "设置计费模板", exact: true });
  expect(time.required).toBe(false);
  await waitFor(() => expect((model as HTMLInputElement).disabled).toBe(false));
  fireEvent.focus(model);
  fireEvent.click(await screen.findByRole("option", { name: "开放模型", exact: true }));
  expect(time.required).toBe(true);
  expect(time.value).toBe("");
  fireEvent.click(submit);
  expect(screen.getByRole("alert").textContent).toContain("生效时间");
  fireEvent.focus(model);
  fireEvent.click(screen.getByRole("option", { name: "请选择实际业务记录", exact: true }));
  expect(time.required).toBe(false);
  expect(screen.queryByRole("alert")).toBeNull();
  fireEvent.focus(model);
  fireEvent.click(screen.getByRole("option", { name: "草稿模型", exact: true }));
  expect(time.required).toBe(false);
  expect(time.closest("[data-config-path]")?.textContent).toContain("保存后立即生效");
  fireEvent.click(submit);
  await waitFor(() => expect(fetch.mock.calls.filter(call => call[1]?.method === "POST")).toHaveLength(1));
  const payload = JSON.parse(String(fetch.mock.calls.find(call => call[1]?.method === "POST")?.[1]?.body));
  expect(payload.configuration).toEqual({ action: "billing", model_id: "draft-model", operation: "chat", billing: chatBilling, expected_version: 3 });
});

it("keeps the billing draft and focuses the time field when the server reports a newly required time", async () => {
  let writes = 0;
  const fetch = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method !== "POST") return Response.json({ items: [] });
    if (++writes === 1) return Response.json({ error: { code: "effective_time_required", message: "请填写生效时间。", request_id: "request-1", retryable: false } }, { status: 400 });
    return Response.json({ id: "model-one", status: "announced" });
  });
  vi.stubGlobal("fetch", fetch);
  mount(billingOperation, { row: billingRow(false) });
  const time = screen.getByLabelText("生效时间") as HTMLInputElement;
  const submit = screen.getByRole("button", { name: "设置计费模板", exact: true });
  expect(time.required).toBe(false);
  fireEvent.click(submit);
  expect((await within(time.closest("[data-config-path]") as HTMLElement).findByRole("alert")).textContent).toContain("生效时间");
  expect(time.required).toBe(true);
  expect(document.activeElement).toBe(time);
  fireEvent.click(submit);
  expect(writes).toBe(1);

  const local = "2099-01-01T09:00";
  fireEvent.change(time, { target: { value: local } });
  fireEvent.click(submit);
  await waitFor(() => expect(writes).toBe(2));
  const [first, second] = fetch.mock.calls.filter(call => call[1]?.method === "POST").map(call => JSON.parse(String(call[1]?.body)).configuration);
  expect(second).toEqual({ ...first, effective_at: new Date(local).toISOString() });
});

it("locates an invalid unit price without submitting or rounding its amount",async()=>{
  const fetch=referenceFetch();vi.stubGlobal("fetch",fetch);mount(priceOperation(priceConfig()));
  const rate=screen.getByLabelText(/^ATG 单价/);
  fireEvent.change(rate,{target:{value:"0.1234567890123456789012345"}});
  fireEvent.click(screen.getByRole("button",{name:"发布价格版本",exact:true}));
  expect(screen.getByRole("alert").textContent).toContain("最多 24 位小数");
  expect(document.activeElement).toBe(rate);
  expect(fetch.mock.calls.filter(call=>call[1]?.method==="POST")).toHaveLength(0);
});

it("locks a contextual order and retains the precise amount through submission",async()=>{
  const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"allocation",status:"allocated"}),{status:200}));vi.stubGlobal("fetch",fetch);
  mount({name:"allocate",label:"关联款项",method:"POST",path:"/api/v1/operators/operator-one/payments/receipt/allocate",fields:[{name:"order_id",label:"业务订单",kind:"text",required:true},{name:"amount_money",label:"分配金额 结算币种",kind:"decimal",required:true}]},{initialValues:{order_id:"exact-order",amount_money:"1.000000000000000001"},lockedFields:["order_id"]});
  expect((screen.getByLabelText("业务订单",{exact:false})as HTMLInputElement).disabled).toBe(true);
  fireEvent.click(screen.getByRole("button",{name:"关联款项",exact:true}));
  await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({order_id:"exact-order",amount_money:"1.000000000000000001"});
});

it("prevents dismissal of an unknown result and retries the exact original command",async()=>{
  const close=vi.fn(),blocked=vi.fn();
  const fetch=vi.fn().mockRejectedValueOnce(new TypeError("connection lost")).mockImplementation(async()=>new Response(JSON.stringify({id:"withdrawal",status:"requested"}),{status:200}));vi.stubGlobal("fetch",fetch);
  mount({name:"withdraw",label:"申请提现",method:"POST",path:"/api/v1/operators/operator-one/withdrawals",fields:[{name:"amount_money",label:"申请金额 结算币种",kind:"decimal",required:true}]},{onClose:close,onBlockedChange:blocked});
  const amount=screen.getByLabelText("申请金额 USD",{exact:false});
  fireEvent.change(amount,{target:{value:"0.000000000000000001"}});
  fireEvent.click(screen.getByRole("button",{name:"申请提现",exact:true}));
  await screen.findByText("本次办理结果待核实");
  expect((amount as HTMLInputElement).disabled).toBe(true);
  expect((screen.getByRole("button",{name:"关闭",exact:true})as HTMLButtonElement).disabled).toBe(true);
  expect(blocked).toHaveBeenLastCalledWith(true);
  fireEvent.click(screen.getByRole("button",{name:"关闭",exact:true}));expect(close).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button",{name:"重试本次操作",exact:true}));
  await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(2));
  expect(fetch.mock.calls[1][1].body).toBe(fetch.mock.calls[0][1].body);
  expect(fetch.mock.calls[1][1].headers.get("Idempotency-Key")).toBe(fetch.mock.calls[0][1].headers.get("Idempotency-Key"));
  await screen.findByRole("button",{name:"返回记录",exact:true});expect(blocked).toHaveBeenLastCalledWith(false);
});

const procurementCheckout: Operation = { name: "checkout", label: "发起真实付款", method: "POST", path: "/api/v1/operators/operator-one/procurement/{id}/checkout", fields: [{ name: "merchant_id", label: "付款方式", kind: "select", default_value: "kvoucher-one", options: [{ value: "kvoucher-one", label: "kvoucher · MYR" }] }] };
function purchasePage(status: string) {
  return { title: "采购与供货", description: "原订单", columns: [], operations: [], row_operations: [], items: [{ id: "purchase-one", status, values: {} }] };
}
function paymentUnknown() {
  return new Response(JSON.stringify({ error: { code: "payment_outcome_unknown", message: "原支付结果尚待核实，请查询原交易，重试将沿用原业务编号", request_id: "request-one", retryable: true } }), { status: 409 });
}

it.each([
  { kind: "topup", operation: topupOperation, path: "/api/v1/me/topups", openPath: "/api/v1/me/orders/auto-topup/payment/open" },
  { kind: "procurement", operation: procurementCheckout, path: "/api/v1/operators/operator-one/procurement/auto-procurement/checkout", openPath: "/api/v1/operators/operator-one/procurement/auto-procurement/open_payment" },
])("opens a fresh Gkash form automatically for $kind", async ({ kind, operation, path, openPath }) => {
  const id = `auto-${kind}`;
  const order = { id, kind, status: "pending", payment_state: "created", operator_name: "Test", amount_money: "2", paid_money: "0", created_at: "2026-11-12T00:00:00Z", payment_action: { kind: "form", gkash_opened: false } };
  const popup = { closed: false, focus: vi.fn() };
  const open = vi.spyOn(window, "open").mockReturnValue(popup as unknown as Window);
  const submitted: FormData[] = [];
  vi.spyOn(HTMLFormElement.prototype, "submit").mockImplementation(function (this: HTMLFormElement) { submitted.push(new FormData(this)); });
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "GET") return Response.json({
      ...purchasePage("awaiting_payment"),
      items: [{ id, status: "awaiting_payment", values: { payment_order: order }, allowed_actions: ["checkout", "query_payment"] }],
    });
    if (String(input) === openPath) return Response.json({
      id, status: "payment_ready", gkash_generation: 1, payment_action: { kind: "form", url: "https://payments.example.test/checkout", fields: { v_cartid: `${kind}-cart` } },
    });
    return Response.json({ id, status: order.status, order });
  });
  vi.stubGlobal("fetch", fetch);
  show(operation, kind === "procurement" ? { id, values: {} } : undefined);
  fireEvent.click(screen.getByRole("button", { name: operation.label, exact: true }));
  fireEvent.click(await screen.findByRole("button", { name: "重新打开 GKash 付款", exact: true }));
  expect(fetch.mock.calls.filter(([, init]) => init?.method === "POST").map(([input]) => input)).toEqual([path, openPath]);
  expect(open).toHaveBeenCalledTimes(1);
  expect(popup.focus).toHaveBeenCalledTimes(1);
  expect(submitted.map(form => form.get("v_cartid"))).toEqual([`${kind}-cart`]);
  popup.closed = true;
});

it("returns an unpaid procurement to its existing method selector without creating another order", async () => {
  vi.spyOn(window, "open").mockReturnValue(null);
  const fetch = vi.fn(async (_path: RequestInfo | URL, init?: RequestInit) => new Response(JSON.stringify(init?.method === "POST"
    ? { id: "purchase-one", status: "pending", order: { id: "purchase-one", kind: "procurement", status: "pending", operator_name: "Supplier", created_at: "2026-11-12T00:00:00Z", method_change_allowed: true, amount_money: "2", paid_money: "0", payment_action: { kind: "form", url: "https://payment.example.test", fields: { token: "synthetic" } } } }
    : { ...purchasePage("awaiting_payment"), items: [{ id: "purchase-one", status: "awaiting_payment", values: {}, allowed_actions: ["checkout", "query_payment"] }] })));
  vi.stubGlobal("fetch", fetch);
  mount(procurementCheckout, { row: { id: "purchase-one", values: {} } });
  fireEvent.click(screen.getByRole("button", { name: "发起真实付款", exact: true }));
  fireEvent.click(await screen.findByRole("button", { name: "改用其它付款方式", exact: true }));
  expect(screen.getByRole("combobox", { name: "付款方式" })).toBeTruthy();
  expect(fetch.mock.calls.filter(call => call[1]?.method === "POST")).toHaveLength(1);
});

it("offers another method while hiding an already closed procurement checkout", async () => {
  vi.spyOn(window, "open").mockReturnValue(null);
  const fetch = vi.fn(async (_path: RequestInfo | URL, init?: RequestInit) => new Response(JSON.stringify(init?.method === "POST"
    ? { id: "purchase-one", status: "pending", order: { id: "purchase-one", kind: "procurement", status: "pending", operator_name: "Supplier", created_at: "2026-11-12T00:00:00Z", method_change_allowed: true, amount_money: "2", paid_money: "0", payment_action: { kind: "form", url: "https://payment.example.test", fields: { token: "synthetic" } } } }
    : { ...purchasePage("awaiting_payment"), items: [{ id: "purchase-one", status: "awaiting_payment", values: { payment_state: "closed" }, allowed_actions: ["checkout", "query_payment", "cancel"] }] })));
  vi.stubGlobal("fetch", fetch);
  mount(procurementCheckout, { row: { id: "purchase-one", values: {} } });
  fireEvent.click(screen.getByRole("button", { name: "发起真实付款", exact: true }));
  await screen.findByText("原通道已关闭本次付款，未收到款项。");
  expect(screen.queryByText("完成本订单付款")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "改用其它付款方式" }));
  expect(screen.getByRole("combobox", { name: "付款方式" })).toBeTruthy();
});

it("recovers a completed procurement after an ambiguous checkout without posting another payment", async () => {
  const close = vi.fn(), blocked = vi.fn(), popupClose = vi.fn();
  vi.spyOn(window, "open").mockReturnValue({ closed: false, close: popupClose } as unknown as Window);
  const fetch = vi.fn(async (_path: RequestInfo | URL, init?: RequestInit) => init?.method === "POST" ? paymentUnknown() : new Response(JSON.stringify(purchasePage("completed"))));
  vi.stubGlobal("fetch", fetch);
  mount(procurementCheckout, { row: { id: "purchase-one", values: {} }, onClose: close, onBlockedChange: blocked });
  fireEvent.click(screen.getByRole("button", { name: "发起真实付款", exact: true }));
  await screen.findByText("采购付款与库存交付已完成，无须再次付款。");
  expect(popupClose).toHaveBeenCalledTimes(1);
  expect(fetch.mock.calls.filter(call => call[1]?.method === "POST")).toHaveLength(1);
  expect(fetch.mock.calls.some(call => String(call[0]) === "/api/v1/operators/operator-one/procurement?view=buyer&section=orders&record=purchase-one")).toBe(true);
  expect(screen.queryByRole("button", { name: "重试本次操作" })).toBeNull();
  expect(screen.queryByRole("alert")).toBeNull();
  expect(blocked).toHaveBeenLastCalledWith(false);
  const unload = new Event("beforeunload", { cancelable: true });
  window.dispatchEvent(unload);
  expect(unload.defaultPrevented).toBe(false);
  fireEvent.click(screen.getByRole("button", { name: "返回采购订单", exact: true }));
  expect(close).toHaveBeenCalledTimes(1);
});

it("queries only the original procurement payment and allows leaving while it is still unknown", async () => {
  const close = vi.fn(), blocked = vi.fn();
  vi.spyOn(window, "open").mockReturnValue(null);
  const fetch = vi.fn(async (path: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") return String(path).endsWith("/checkout") ? paymentUnknown() : new Response(JSON.stringify({ id: "purchase-one", status: "verified_pending_delivery" }));
    return new Response(JSON.stringify(purchasePage("awaiting_payment")));
  });
  vi.stubGlobal("fetch", fetch);
  mount(procurementCheckout, { row: { id: "purchase-one", values: {} }, onAbandon: close, onBlockedChange: blocked, embedded: true });
  fireEvent.click(screen.getByRole("button", { name: "发起真实付款", exact: true }));
  const query = await screen.findByRole("button", { name: "查询原付款与交付", exact: true });
  await waitFor(() => expect(blocked).toHaveBeenLastCalledWith(false));
  const unload = new Event("beforeunload", { cancelable: true });
  window.dispatchEvent(unload);
  expect(unload.defaultPrevented).toBe(false);
  fireEvent.click(query);
  await waitFor(() => expect(fetch.mock.calls.filter(call => call[1]?.method === "POST")).toHaveLength(2));
  const posts = fetch.mock.calls.filter(call => call[1]?.method === "POST");
  expect(String(posts[1][0])).toBe("/api/v1/operators/operator-one/procurement/purchase-one/query_payment");
  expect(posts[1][1]?.body).toBe("{}");
  fireEvent.click(screen.getByRole("button", { name: "返回采购订单", exact: true }));
  expect(close).toHaveBeenCalledTimes(1);
});

it("automatically updates a successful procurement checkout when background delivery completes", async () => {
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  vi.spyOn(window, "open").mockReturnValue(null);
  let status = "awaiting_payment";
  const fetch = vi.fn(async (_path: RequestInfo | URL, init?: RequestInit) => new Response(JSON.stringify(init?.method === "POST" ? { id: "purchase-one", status: "pending" } : purchasePage(status))));
  vi.stubGlobal("fetch", fetch);
  mount(procurementCheckout, { row: { id: "purchase-one", values: {} } });
  fireEvent.click(screen.getByRole("button", { name: "发起真实付款", exact: true }));
  await screen.findByText("待付款");
  status = "completed";
  await act(async () => { vi.advanceTimersByTime(5000); });
  await screen.findByText("采购付款与库存交付已完成，无须再次付款。");
  expect(fetch.mock.calls.filter(call => call[1]?.method === "POST")).toHaveLength(1);
  const reads = fetch.mock.calls.length;
  await act(async () => { vi.advanceTimersByTime(15000); });
  expect(fetch.mock.calls).toHaveLength(reads);
});

it("keeps the route strategy version when another supplier model is selected",async()=>{
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input);
    if (init?.method === "POST") return Response.json({ id: "model-one", status: "saved" });
    if (path.includes("/references/supplier-models")) return Response.json({ items: [{ value: "new-supplier", label: "供应商模型乙" }] });
    return Response.json({ items: [{ value: "model-one", label: "业务模型一", defaults: { routing_version: 7, route_strategy: "priority", route_bindings: [{ id: "binding-one", supplier_model_id: "old-supplier", enabled: true }] } }] });
  });
  vi.stubGlobal("fetch", fetch);
  const operation:Operation={name:"save",label:"保存路由",method:"POST",path:"/api/v1/operators/operator-one/routes",fields:[{name:"configuration",label:"配置 JSON",kind:"json",required:true}]};
  mount(operation,{row:{id:"model-one",version:7,values:{public_model_id:"model-one",strategy:"priority",bindings:[{id:"binding-one",supplier_model_id:"old-supplier",priority:2,enabled:true}]}}});
  const supplier=await screen.findByRole("combobox",{name:/供应商模型/});
  await waitFor(()=>expect((supplier as HTMLSelectElement).disabled).toBe(false));
  fireEvent.change(supplier,{target:{value:"new-supplier"}});
  fireEvent.click(await screen.findByRole("option", { name: "供应商模型乙", exact: true }));
  fireEvent.click(screen.getByRole("button",{name:"保存路由",exact:true}));
  await waitFor(()=>expect(fetch.mock.calls.some(call=>call[1]?.method==="POST")).toBe(true));
  const payload=JSON.parse(String(fetch.mock.calls.find(call=>call[1]?.method==="POST")?.[1]?.body));
  expect(payload.configuration.expected_version).toBe(7);
  expect(payload.configuration.route).toMatchObject({public_model_id:"model-one",strategy:"priority",bindings:[{id:"binding-one",supplier_model_id:"new-supplier",enabled:true}]});
});

it("keeps reference defaults, the hidden revision and exact amounts together",async()=>{
  const fetch=vi.fn(async(input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify(String(input).includes("/references/")?{items:[{value:"plan-one",label:"专业套餐",defaults:{expected_version:12,price_money:"1.123456789012345678"}}]}:{id:"plan-one",status:"published"}),{status:200}));vi.stubGlobal("fetch",fetch);
  mount({name:"publish",label:"保存套餐",method:"POST",path:"/api/v1/operators/operator-one/plans",fields:[{name:"package_id",label:"选择套餐",kind:"text",lookup_url:"/api/v1/operators/operator-one/references/plans"},{name:"price_money",label:"售价 结算币种",kind:"decimal",required:true},{name:"expected_version",label:"版本",kind:"hidden",default_value:0}]});
  const select=screen.getByRole("combobox",{name:"选择套餐"});await waitFor(()=>expect((select as HTMLSelectElement).disabled).toBe(false));
  fireEvent.change(select,{target:{value:"plan-one"}});
  expect((screen.getByLabelText("售价 USD",{exact:false}) as HTMLInputElement).value).toBe("1.123456789012345678");
  expect(screen.queryByLabelText("版本")).toBeNull();
  fireEvent.click(screen.getByRole("button",{name:"保存套餐",exact:true}));
  await waitFor(()=>expect(fetch.mock.calls.some(call=>call[1]?.method==="POST")).toBe(true));
  expect(JSON.parse(String(fetch.mock.calls.find(call=>call[1]?.method==="POST")?.[1]?.body))).toEqual({package_id:"plan-one",price_money:"1.123456789012345678",expected_version:12});
});

it("uploads only the file visible for the selected business path",async()=>{
  const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"evidence",status:"saved"}),{status:200}));vi.stubGlobal("fetch",fetch);
  mount({name:"proof",label:"保存凭证",method:"POST",path:"/api/v1/operators/operator-one/evidence",fields:[{name:"kind",label:"凭证种类",kind:"select",default_value:"bank",options:[{value:"bank",label:"银行"},{value:"chain",label:"链上"}]},{name:"bank_file",label:"银行凭证文件",kind:"file",visible_when:{field:"kind",values:["bank"]}},{name:"chain_file",label:"链上凭证文件",kind:"file",visible_when:{field:"kind",values:["chain"]}}]});
  fireEvent.change(screen.getByLabelText("银行凭证文件"),{target:{files:[new File(["bank"],"bank.txt")]}});
  fireEvent.change(screen.getByLabelText("凭证种类"),{target:{value:"chain"}});
  fireEvent.change(screen.getByLabelText("链上凭证文件"),{target:{files:[new File(["chain"],"chain.txt")]}});
  fireEvent.click(screen.getByRole("button",{name:"保存凭证",exact:true}));await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));
  const body=fetch.mock.calls[0]?.[1]?.body as FormData;
  expect(body.get("bank_file")).toBeNull();expect((body.get("chain_file") as File).name).toBe("chain.txt");expect(body.get("kind")).toBe("chain");
});

it("loads the selected public model routing version and its own supplier bindings",async()=>{
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://test.local");
    if (init?.method === "POST") return Response.json({ id: "model-two", status: "saved" });
    if (!url.pathname.endsWith("/references/models")) return Response.json({ items: [] });
    if (url.searchParams.get("model_id") === "model-one") {
      return Response.json({ items: [{ value: "model-one", label: "业务模型一", defaults: { routing_version: 7, route_strategy: "lowest_cost", route_bindings: [{ id: "binding-one", supplier_model_id: "supplier-one", enabled: true }] } }] });
    }
    return Response.json({ items: [{ value: "model-two", label: "业务模型二", defaults: { public_model_id: "model-two", identity: "revision-two", expected_version: 99, routing_version: 11, route_strategy: "priority", route_bindings: [{ id: "binding-two", supplier_model_id: "supplier-two", enabled: true }] } }] });
  });
  vi.stubGlobal("fetch", fetch);
  mount({name:"save",label:"保存路由",method:"POST",path:"/api/v1/operators/operator-one/routes",fields:[{name:"configuration",label:"配置 JSON",kind:"json",required:true}]},{row:{id:"model-one",version:7,values:{public_model_id:"model-one",strategy:"lowest_cost",bindings:[{id:"binding-one",supplier_model_id:"supplier-one",priority:-2,enabled:true}]}}});
  const model = await screen.findByRole("combobox", { name: /^公开模型/ });
  fireEvent.focus(model);
  fireEvent.click(await screen.findByRole("option", { name: "业务模型二" }));
  await waitFor(()=>expect((screen.getByRole("button",{name:"保存路由",exact:true}) as HTMLButtonElement).disabled).toBe(false));
  fireEvent.click(screen.getByRole("button",{name:"保存路由",exact:true}));
  await waitFor(()=>expect(fetch.mock.calls.some(call=>call[1]?.method==="POST")).toBe(true));
  const payload=JSON.parse(String(fetch.mock.calls.find(call=>call[1]?.method==="POST")?.[1]?.body));
  expect(payload.configuration.expected_version).toBe(11);
  expect(payload.configuration.route).toMatchObject({public_model_id:"model-two",strategy:"priority",bindings:[{id:"binding-two",supplier_model_id:"supplier-two",enabled:true}]});
  expect(payload.configuration.route.identity).toBeUndefined();
});

it("waits for fresh routing data rather than submitting cached empty bindings", async () => {
  let release!: () => void;
  const gate = new Promise<void>(resolve => { release = resolve; });
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input);
    if (path.includes("/references/models")) {
      const exact = new URL(path, "http://test.local").searchParams.get("model_id") === "existing-model";
      if (exact) await gate;
      return new Response(JSON.stringify({items:[{value:"existing-model",label:"Existing model",defaults:{routing_version:exact?6:0,route_strategy:"priority",route_bindings:exact?[{id:"binding-existing",supplier_model_id:"supplier-one",enabled:true}]:[]}}]}));
    }
    return new Response(JSON.stringify(init?.method === "POST" ? {id:"existing-model",status:"saved"} : {items:[]}));
  });
  vi.stubGlobal("fetch", fetch);
  show({name:"save",label:"保存路由",method:"POST",path:"/api/v1/operators/operator-one/routes",fields:[{name:"configuration",label:"配置 JSON",kind:"json",required:true}]});
  const model = screen.getByRole("combobox", {name:/^公开模型/});
  await waitFor(() => expect((model as HTMLSelectElement).disabled).toBe(false));
  fireEvent.change(model, {target:{value:"existing-model"}});
  const submit = screen.getByRole("button", {name:"保存路由",exact:true});
  expect((submit as HTMLButtonElement).disabled).toBe(true);
  fireEvent.click(submit);
  expect(fetch.mock.calls.some(call => call[1]?.method === "POST")).toBe(false);
  release();
  await waitFor(() => expect((submit as HTMLButtonElement).disabled).toBe(false));
  fireEvent.click(submit);
  await waitFor(() => expect(fetch.mock.calls.some(call => call[1]?.method === "POST")).toBe(true));
  const sent = JSON.parse(String(fetch.mock.calls.find(call => call[1]?.method === "POST")?.[1]?.body));
  expect(sent.configuration.expected_version).toBe(6);
  expect(sent.configuration.route.bindings[0].id).toBe("binding-existing");
});

it("holds a stale route row until its exact configuration can be read", async () => {
  const modelID = "existing model + revision";
  const currentBinding = { id: "new-binding", supplier_model_id: "supplier-one", enabled: true };
  let exactReads = 0;
  let release!: () => void;
  const gate = new Promise<void>(resolve => { release = resolve; });
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://test.local");
    if (init?.method === "POST") return Response.json({ id: modelID, status: "saved" });
    if (url.pathname.endsWith("/references/models") && url.searchParams.get("purpose") === "routing" && url.searchParams.get("model_id") === modelID) {
      if (++exactReads === 1) {
        await gate;
        return Response.json({ items: [{ value: modelID, label: modelID, defaults: { routing_version: 1 } }] });
      }
      return Response.json({ items: [{ value: modelID, label: modelID, defaults: { routing_version: 1, route_strategy: "lowest_cost", route_bindings: [currentBinding] } }] });
    }
    return Response.json({ items: [] });
  });
  vi.stubGlobal("fetch", fetch);
  show({ name: "save", label: "编辑路由", method: "POST", path: "/api/v1/operators/operator-one/routes", fields: [{ name: "configuration", label: "配置 JSON", kind: "json", required: true }] }, {
    id: modelID, version: 0, values: { public_model_id: modelID, strategy: "priority", bindings: [] },
  });
  expect(screen.getByRole("status").textContent).toContain("正在加载当前记录…");
  expect(screen.queryByRole("button", { name: "编辑路由", exact: true })).toBeNull();
  release();
  const retry = await screen.findByRole("button", { name: "重试读取" });
  expect(screen.queryByRole("button", { name: "编辑路由", exact: true })).toBeNull();
  expect(fetch.mock.calls.some(call => call[1]?.method === "POST")).toBe(false);
  fireEvent.click(retry);
  fireEvent.click(await screen.findByRole("button", { name: "编辑路由", exact: true }));
  await waitFor(() => expect(fetch.mock.calls.some(call => call[1]?.method === "POST")).toBe(true));
  expect(exactReads).toBe(2);
  expect(fetch.mock.calls.filter(call => String(call[0]).includes("/references/models"))).toHaveLength(2);
  const submitted = JSON.parse(String(fetch.mock.calls.find(call => call[1]?.method === "POST")?.[1]?.body));
  expect(submitted.configuration).toEqual({ expected_version: 1, route: { public_model_id: modelID, strategy: "lowest_cost", bindings: [currentBinding] } });
});

function listingOperation(configuration?: JSONValue): Operation {
  return { name: "listing", label: "授权与上架", method: "POST", path: "/api/v1/operators/operator-one/pricing", fields: [{ name: "configuration", label: "配置 JSON", kind: "json", required: true, default_value: configuration }] };
}

it("offers model references for listing without copying route defaults",async()=>{
  const fetch=vi.fn(async(input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify(String(input).includes("/references/models")?{items:[{value:"model-two",label:"业务模型二",defaults:{public_model_id:"model-two",identity:"revision-two",model_enabled:true,can_enable:true,listing_enabled:false,listing_version:0}}]}:{id:"model-two",status:"configured"}),{status:200}));vi.stubGlobal("fetch",fetch);
  mount(listingOperation());
  const model=screen.getByRole("combobox",{name:"公开模型"});await waitFor(()=>expect((model as HTMLSelectElement).disabled).toBe(false));
  fireEvent.change(model,{target:{value:"model-two"}});
  fireEvent.click(screen.getByRole("button",{name:"授权与上架",exact:true}));
  await waitFor(()=>expect(fetch.mock.calls.some(call=>call[1]?.method==="POST")).toBe(true));
  expect(JSON.parse(String(fetch.mock.calls.find(call=>call[1]?.method==="POST")?.[1]?.body)).configuration).toEqual({action:"listing",model_id:"model-two",enabled:true,expected_version:0});
  expect(fetch.mock.calls.some(call=>String(call[0]).includes("purpose=listing"))).toBe(true);
});

it("reads authorization revisions for the selected buyer and clears stale model revisions when the buyer changes",async()=>{
  const fetch=vi.fn(async(input:RequestInfo|URL,_init?:RequestInit)=>{
    const url=String(input);let result:unknown={id:"scheduled",status:"pending"};
    if(url.includes("/references/buyers"))result={items:[{value:"buyer-one",label:"直属下级一"},{value:"buyer-two",label:"直属下级二"}]};
    else if(url.includes("/references/models"))result={items:[{value:"model-one",label:"业务模型一",defaults:{public_model_id:"model-one",identity:"verified-revision",model_enabled:true,can_enable:true,listing_enabled:true,authorization_enabled:true,listing_version:4,authorization_version:url.includes("buyer-two")?9:3}}]};
    return new Response(JSON.stringify(result),{status:200});
  });vi.stubGlobal("fetch",fetch);
  mount(listingOperation({action:"authorization",effective_at:"2026-12-01T00:00:00Z",evidence:"verified-notice"}));
  const model=screen.getByRole("combobox",{name:"公开模型"});expect((model as HTMLSelectElement).disabled).toBe(true);
  expect(fetch.mock.calls.some(call=>String(call[0]).includes("/references/models"))).toBe(false);
  const buyer=screen.getByRole("combobox",{name:"被授权的直属下级"});await waitFor(()=>expect((buyer as HTMLSelectElement).disabled).toBe(false));
  fireEvent.change(buyer,{target:{value:"buyer-one"}});await waitFor(()=>expect((model as HTMLSelectElement).disabled).toBe(false));
  fireEvent.change(model,{target:{value:"model-one"}});
  expect(screen.queryByLabelText(/^当前上架 \/ 授权版本/)).toBeNull();
  fireEvent.change(buyer,{target:{value:"buyer-two"}});expect((model as HTMLSelectElement).value).toBe("");
  await waitFor(()=>expect((model as HTMLSelectElement).disabled).toBe(false));fireEvent.change(model,{target:{value:"model-one"}});
  fireEvent.click(screen.getByRole("button",{name:"授权与上架",exact:true}));await waitFor(()=>expect(fetch.mock.calls.some(call=>call[1]?.method==="POST")).toBe(true));
  expect(JSON.parse(String(fetch.mock.calls.find(call=>call[1]?.method==="POST")?.[1]?.body)).configuration).toMatchObject({action:"authorization",buyer_id:"buyer-two",model_id:"model-one",expected_version:9});
  expect(fetch.mock.calls.some(call=>String(call[0]).includes("buyer_id=buyer-one"))).toBe(true);expect(fetch.mock.calls.some(call=>String(call[0]).includes("buyer_id=buyer-two"))).toBe(true);
});

it("blocks listing when its reference response does not supply a verified revision",async()=>{
  const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>Response.json({items:[{value:"model-one",label:"业务模型一",defaults:{model_enabled:true,can_enable:true,listing_enabled:false}}]}));vi.stubGlobal("fetch",fetch);
  mount(listingOperation());
  const model=screen.getByRole("combobox",{name:"公开模型"});await waitFor(()=>expect((model as HTMLSelectElement).disabled).toBe(false));fireEvent.change(model,{target:{value:"model-one"}});
  fireEvent.click(screen.getByRole("button",{name:"授权与上架",exact:true}));expect(fetch.mock.calls.filter(call=>call[1]?.method==="POST")).toHaveLength(0);
  expect(screen.getByRole("alert").textContent).toContain("自动带入");
});

it.each([
  { action: "listing", oldModel: "listed-model", oldLabel: "已有上架 · 已上架 · 平台已停用", scheduledLabel: "计划模型 · 尚未上架 · 上架待生效 · 平台已停用", revision: 3 },
  { action: "authorization", oldModel: "authorized-model", oldLabel: "已有授权 · 已授权 · 未获上级授权", scheduledLabel: "计划模型 · 尚未授权 · 授权待生效 · 平台已停用", revision: 5 },
])("offers eligible models for $action and retains active records and planned changes for removal", async ({ action, oldModel, oldLabel, scheduledLabel, revision }) => {
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") return Response.json({ id: oldModel, status: "announced" });
    if (String(input).includes("/references/buyers")) return Response.json({ items: [{ value: "buyer-one", label: "直属下级一" }] });
    return Response.json({ items: [
      { value: "ready-model", label: "可用模型", defaults: { model_enabled: true, can_enable: true, listing_enabled: false, listing_version: 0, authorization_enabled: false, authorization_version: 0 } },
      { value: "listed-model", label: "已有上架", defaults: { model_enabled: false, can_enable: false, listing_enabled: true, listing_version: 3, authorization_enabled: false, authorization_version: 0 } },
      { value: "authorized-model", label: "已有授权", defaults: { model_enabled: true, can_enable: false, listing_enabled: false, listing_version: 0, authorization_enabled: true, authorization_version: 5 } },
      { value: "scheduled-model", label: "计划模型", defaults: { model_enabled: false, can_enable: false, listing_enabled: false, listing_version: 0, authorization_enabled: false, authorization_version: 0, pending_enabled: true } },
    ] });
  });
  vi.stubGlobal("fetch", fetch);
  mount(listingOperation({ action, effective_at: "2026-12-01T00:00:00Z" }));
  if (action === "authorization") {
    const buyer = screen.getByRole<HTMLInputElement>("combobox", { name: "被授权的直属下级" });
    await waitFor(() => expect(buyer.disabled).toBe(false));
    fireEvent.change(buyer, { target: { value: "buyer-one" } });
  }
  const model = screen.getByRole<HTMLInputElement>("combobox", { name: "公开模型" });
  await waitFor(() => expect(model.disabled).toBe(false));
  fireEvent.focus(model);
  expect(screen.queryByRole("option", { name: /已有上架|已有授权|计划模型/ })).toBeNull();
  fireEvent.click(screen.getByRole("option", { name: /可用模型/ }));
  fireEvent.click(within(screen.getByRole("radiogroup", { name: "允许使用此模型" })).getByRole("radio", { name: "否" }));
  expect(model.value).toBe("");
  fireEvent.focus(model);
  expect(screen.queryByRole("option", { name: /可用模型/ })).toBeNull();
  expect(screen.getByRole("option", { name: scheduledLabel })).toBeTruthy();
  fireEvent.click(screen.getByRole("option", { name: oldLabel }));
  fireEvent.click(screen.getByRole("button", { name: "授权与上架", exact: true }));
  await screen.findByText("授权与上架已受理");
  const post = fetch.mock.calls.find(([, init]) => init?.method === "POST");
  expect(JSON.parse(String(post?.[1]?.body)).configuration).toMatchObject({ action, model_id: oldModel, enabled: false, expected_version: revision });
});

it.each([
  { code: "public_model_disabled", retryable: false },
  { code: "advance_notice_required", retryable: true },
])("releases a rejected listing with $code for correction", async ({ code, retryable }) => {
  const close = vi.fn();
  const attempts: RequestInit[] = [];
  vi.stubGlobal("fetch", vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method !== "POST") return Response.json({ items: ["model-one", "model-two"].map(value => ({ value, label: value, defaults: { model_enabled: true, can_enable: true, listing_enabled: false, listing_version: 0 } })) });
    attempts.push(init);
    return attempts.length === 1
      ? Response.json({ error: { code, message: "当前无法安排模型变更", request_id: "listing-rejected", retryable } }, { status: 409 })
      : Response.json({ id: "model-two", status: "configured" });
  }));
  mount(listingOperation(), { onClose: close });
  const model = screen.getByRole<HTMLInputElement>("combobox", { name: "公开模型" });
  await waitFor(() => expect(model.disabled).toBe(false));
  fireEvent.change(model, { target: { value: "model-one" } });
  fireEvent.click(screen.getByRole("button", { name: "授权与上架", exact: true }));
  await screen.findByText("当前无法安排模型变更");
  expect(screen.queryByText("本次办理结果待核实")).toBeNull();
  expect(model.disabled).toBe(false);
  expect(model.value).toContain("model-one");
  expect(screen.getByRole<HTMLButtonElement>("button", { name: "关闭", exact: true }).disabled).toBe(false);
  fireEvent.change(model, { target: { value: "model-two" } });
  fireEvent.click(screen.getByRole("button", { name: "授权与上架", exact: true }));
  await screen.findByText("授权与上架已受理");
  expect(attempts).toHaveLength(2);
  expect(new Headers(attempts[1].headers).get("Idempotency-Key")).not.toBe(new Headers(attempts[0].headers).get("Idempotency-Key"));
  expect(JSON.parse(String(attempts[1].body)).configuration.model_id).toBe("model-two");
});

it("keeps the default follow wildcard available beside model references",async()=>{
  const fetch=referenceFetch();vi.stubGlobal("fetch",fetch);mount(priceOperation(priceConfig()));
  fireEvent.change(screen.getByRole("combobox",{name:/计价方式（/}),{target:{value:"follow"}});
  const model=screen.getByRole("combobox",{name:/公开模型/});await waitFor(()=>expect((model as HTMLInputElement).disabled).toBe(false));
  fireEvent.focus(model);
  expect(screen.getByRole("option",{name:"全部已授权模型（跟随上级）"})).toBeTruthy();
  fireEvent.change(model,{target:{value:"*"}});
  expect((model as HTMLInputElement).value).toBe("全部已授权模型（跟随上级）");
});

it("never prefills secrets from records and omits untouched optional secrets instead of clearing them",async()=>{
  const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"merchant",status:"saved"}),{status:200}));vi.stubGlobal("fetch",fetch);
  mount({name:"configure",label:"保存商户",method:"POST",path:"/api/v1/operators/operator-one/payment-methods",fields:[{name:"credentials.currency",label:"币种",kind:"text"},{name:"credentials.secret_key",label:"新的密钥",kind:"password"},{name:"credentials.app_private_key",label:"新的私钥",kind:"textarea"}]},{row:{id:"merchant",values:{credentials:{currency:"USD",secret_key:"must-not-echo",app_private_key:"must-not-echo-private"}}}});
  expect((screen.getByLabelText("新的密钥")as HTMLInputElement).value).toBe("");
  expect((screen.getByLabelText("新的私钥")as HTMLTextAreaElement).value).toBe("");
  expect(screen.queryByText("must-not-echo")).toBeNull();
  fireEvent.click(screen.getByRole("button",{name:"保存商户",exact:true}));await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({credentials:{currency:"USD"}});
});

it("requires a new review after changed input and permits correction after a known rejection",async()=>{
  const fetch=vi.fn().mockImplementationOnce(async()=>new Response(JSON.stringify({error:{code:"invalid_amount",message:"核实金额后重试",request_id:"known-rejection",retryable:false}}),{status:400})).mockImplementation(async()=>new Response(JSON.stringify({id:"withdrawal",status:"requested"}),{status:200}));vi.stubGlobal("fetch",fetch);
  mount({name:"withdraw",label:"申请提现",method:"POST",path:"/api/v1/operators/operator-one/withdrawals",confirmation:"确认已核实金额和收款资料",fields:[{name:"amount_money",label:"申请金额 结算币种",kind:"decimal",required:true}]},{onClose:vi.fn()});
  const amount=screen.getByLabelText("申请金额 USD",{exact:false}),confirmation=screen.getByRole("checkbox",{name:"确认已核实金额和收款资料"});
  fireEvent.change(amount,{target:{value:"1"}});fireEvent.click(confirmation);fireEvent.click(screen.getByRole("button",{name:"申请提现",exact:true}));
  await screen.findByText("核实金额后重试");
  expect((amount as HTMLInputElement).disabled).toBe(false);expect((screen.getByRole("button",{name:"关闭",exact:true})as HTMLButtonElement).disabled).toBe(false);
  fireEvent.change(amount,{target:{value:"1.000000000000000001"}});expect((confirmation as HTMLInputElement).checked).toBe(false);
  fireEvent.click(screen.getByRole("button",{name:"申请提现",exact:true}));expect(fetch).toHaveBeenCalledTimes(1);
  fireEvent.click(confirmation);fireEvent.click(screen.getByRole("button",{name:"申请提现",exact:true}));await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(2));
  expect(JSON.parse(fetch.mock.calls[1][1].body)).toEqual({amount_money:"1.000000000000000001"});
  expect(fetch.mock.calls[1][1].headers.get("Idempotency-Key")).not.toBe(fetch.mock.calls[0][1].headers.get("Idempotency-Key"));
});

it.each(["{malformed",JSON.stringify({unexpected:"response"})])("locks an unverified response and preserves the original operation",async response=>{
  const fetch=vi.fn(async()=>new Response(response,{status:200}));vi.stubGlobal("fetch",fetch);
  mount({name:"allocate",label:"关联款项",method:"POST",path:"/api/v1/operators/operator-one/payments/receipt/allocate",fields:[{name:"amount_money",label:"分配金额 结算币种",kind:"decimal",default_value:"0.000000000000000001"}]},{onClose:vi.fn()});
  fireEvent.click(screen.getByRole("button",{name:"关联款项",exact:true}));await screen.findByText("本次办理结果待核实");
  expect((screen.getByRole("button",{name:"关闭",exact:true})as HTMLButtonElement).disabled).toBe(true);
  expect((screen.getByLabelText("分配金额 USD")as HTMLInputElement).disabled).toBe(true);
  expect(screen.queryByText("关联款项已受理")).toBeNull();
});

it("validates percentage fractions without converting or rounding their decimal strings",async()=>{
  const fetch=vi.fn(async()=>new Response(JSON.stringify({id:"policy",status:"saved"}),{status:200}));vi.stubGlobal("fetch",fetch);
  mount({name:"policy",label:"保存比例",method:"POST",path:"/api/v1/operators/operator-one/commissions",fields:[{name:"direct_rate",label:"直接比例（0到1）",kind:"decimal",required:true}]});
  const rate=screen.getByRole("textbox",{name:/^直接比例（0到1）/});fireEvent.change(rate,{target:{value:"5"}});fireEvent.click(screen.getByRole("button",{name:"保存比例",exact:true}));expect(fetch).not.toHaveBeenCalled();
  expect(screen.getByRole("alert").textContent).toContain("5% 填写 0.05");
  fireEvent.change(rate,{target:{value:"0.050000000000000001"}});fireEvent.click(screen.getByRole("button",{name:"保存比例",exact:true}));await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({direct_rate:"0.050000000000000001"});
});

it("types nested concurrency versions while preserving opaque execution keys",async()=>{
  const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"policy",status:"saved"}),{status:200}));vi.stubGlobal("fetch",fetch);
  mount({name:"policy",label:"保存嵌套政策",method:"POST",path:"/api/v1/operators/operator-one/refunds",fields:[{name:"configuration.expected_version",label:"真实政策版本",kind:"hidden",default_value:12},{name:"configuration.expected_execution_key",label:"原执行键",kind:"hidden",default_value:"000123-opaque"},{name:"configuration.fee_rate",label:"手续费比例",kind:"decimal",required:true,default_value:"2"}]});
  fireEvent.click(screen.getByRole("button",{name:"保存嵌套政策",exact:true}));expect(fetch).not.toHaveBeenCalled();expect(screen.getByRole("alert").textContent).toContain("0 到 1");
  fireEvent.change(screen.getByLabelText("手续费比例",{exact:false}),{target:{value:"0.000000000000000001"}});fireEvent.click(screen.getByRole("button",{name:"保存嵌套政策",exact:true}));await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({configuration:{expected_version:12,expected_execution_key:"000123-opaque",fee_rate:"0.000000000000000001"}});
});

it("accepts the ledger's exact eighteenth decimal place and rejects a nineteenth before submitting",async()=>{
  const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"receipt",status:"saved"}),{status:200}));vi.stubGlobal("fetch",fetch);
  mount({name:"receipt",label:"登记精确金额",method:"POST",path:"/api/v1/operators/operator-one/payments",fields:[{name:"amount_money",label:"金额 结算币种",kind:"decimal",required:true}]});
  const amount=screen.getByLabelText("金额 USD",{exact:false});fireEvent.change(amount,{target:{value:"0.0000000000000000001"}});fireEvent.click(screen.getByRole("button",{name:"登记精确金额",exact:true}));
  expect(screen.getByRole("alert").textContent).toContain("最多 18 位小数");expect(fetch).not.toHaveBeenCalled();
  fireEvent.change(amount,{target:{value:"0.000000000000000001"}});fireEvent.click(screen.getByRole("button",{name:"登记精确金额",exact:true}));await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({amount_money:"0.000000000000000001"});
});

const planOperation: Operation = { name: "publish", label: "创建套餐", method: "POST", path: "/api/v1/operators/operator-one/plans", fields: [
  { name: "package_id", label: "套餐", kind: "hidden" },
  { name: "name", label: "套餐名称", kind: "text", required: true },
  { name: "price_money", label: "售价 结算币种", kind: "decimal", required: true },
  { name: "paid_atg", label: "购买额度 ATG", kind: "read_only", derived_from: "price_money", help: "按售价乘以全系统 ATG 基础比例自动计算。" },
  { name: "gift_atg", label: "赠送额度 ATG", kind: "decimal", default_value: "0" },
  { name: "expected_version", label: "当前版本", kind: "hidden", default_value: 0 },
] };
const packageMoney: Monetary = { currency: "CNY", atg_per_unit: "2.5", status: "locked", version: 3 };

it("creates a package with a precise read-only purchase amount and submits the price and editable gift", async () => {
  const fetch = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) => Response.json({ id: "plan-one", status: "published" }));
  vi.stubGlobal("fetch", fetch);
  mount(planOperation, { initialValues: { name: "新套餐", paid_atg: "999" } }, packageMoney);
  const purchase = screen.getByRole<HTMLInputElement>("textbox", { name: "购买额度 ATG" });
  expect(purchase.readOnly).toBe(true);
  expect(purchase.name).toBe("");
  expect(purchase.value).toBe("");
  fireEvent.change(screen.getByLabelText("售价 CNY", { exact: true }), { target: { value: "3.000000000000000001" } });
  expect(purchase.value).toBe("7.500000000000000002");
  expect(screen.getByText("按售价自动计算，每 1 CNY 购买 2.5 ATG。")).toBeTruthy();
  fireEvent.change(screen.getByLabelText("赠送额度 ATG", { exact: true }), { target: { value: "0.000000000000000001" } });
  expect(purchase.value).toBe("7.500000000000000002");
  fireEvent.click(screen.getByRole("button", { name: "创建套餐", exact: true }));
  await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({ name: "新套餐", price_money: "3.000000000000000001", gift_atg: "0.000000000000000001", expected_version: 0 });
});

it("recalculates the purchase amount when editing a package with a saved legacy quantity", async () => {
  const fetch = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) => Response.json({ id: "plan-one", status: "published" }));
  vi.stubGlobal("fetch", fetch);
  const fields = planOperation.fields.map(field => field.name === "paid_atg" ? { name: field.name, label: field.label, kind: "decimal" as const, required: true } : field);
  const row = { id: "plan-one", version: 7, values: { package_id: "plan-one", name: "旧套餐", price_money: "4", paid_atg: "600", gift_atg: "1" } };
  mount({ ...planOperation, label: "编辑套餐", fields }, { row }, packageMoney);
  const purchase = screen.getByRole<HTMLInputElement>("textbox", { name: "购买额度 ATG" });
  expect(purchase.readOnly).toBe(true);
  expect(purchase.value).toBe("10");
  fireEvent.change(screen.getByLabelText("售价 CNY", { exact: true }), { target: { value: "12.34" } });
  expect(purchase.value).toBe("30.85");
  fireEvent.click(screen.getByRole("button", { name: "编辑套餐", exact: true }));
  await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({ package_id: "plan-one", name: "旧套餐", price_money: "12.34", gift_atg: "1", expected_version: 7 });
});

it.each(["scheduled", "unconfigured"] as const)("requires a locked monetary rate to calculate or publish a package when status is %s", status => {
  const fetch = vi.fn();
  vi.stubGlobal("fetch", fetch);
  mount(planOperation, { initialValues: { name: "新套餐", price_money: "4" } }, { ...packageMoney, status, effective_at: "2000-01-01T00:00:00Z" });
  expect(screen.getByRole<HTMLInputElement>("textbox", { name: "购买额度 ATG" }).value).toBe("");
  fireEvent.click(screen.getByRole("button", { name: "创建套餐", exact: true }));
  expect(screen.getByRole("alert").textContent).toContain("ATG 基础比例尚未正式生效");
  expect(fetch).not.toHaveBeenCalled();
});

it("clears the read-only amount for invalid prices and checks the total ledger limit", () => {
  const fetch = vi.fn();
  vi.stubGlobal("fetch", fetch);
  mount(planOperation, { initialValues: { name: "新套餐", price_money: "20" } }, { ...packageMoney, atg_per_unit: "0.25" });
  const price = screen.getByLabelText("售价 CNY", { exact: true });
  const purchase = screen.getByRole<HTMLInputElement>("textbox", { name: "购买额度 ATG" });
  const publish = screen.getByRole("button", { name: "创建套餐", exact: true });
  expect(purchase.value).toBe("5");
  for (const value of ["0", "invalid", "0.000000000000000001", "0.0000000000000000001", "100000000000000000000"]) {
    fireEvent.change(price, { target: { value } });
    expect(purchase.value).toBe("");
    fireEvent.click(publish);
    expect(screen.getByRole("alert")).toBeTruthy();
  }
  fireEvent.change(price, { target: { value: "4" } });
  fireEvent.change(screen.getByLabelText("赠送额度 ATG", { exact: true }), { target: { value: "99999999999999999999" } });
  expect(purchase.value).toBe("1");
  fireEvent.click(publish);
  expect(screen.getByRole("alert").textContent).toContain("金额超出支持范围。");
  expect(fetch).not.toHaveBeenCalled();
});

it("permits signed ledger thresholds for actual risk metrics",async()=>{
  const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"rule",status:"saved"}),{status:200}));vi.stubGlobal("fetch",fetch);
  mount({name:"risk_rule",label:"保存风险阈值",method:"POST",path:"/api/v1/operators/operator-one/alerts",fields:[{name:"warning",label:"预警阈值",kind:"decimal",required:true,default_value:"-1.000000000000000001"},{name:"critical",label:"严重阈值",kind:"decimal",required:true,default_value:"-2.000000000000000001"}]});
  fireEvent.click(screen.getByRole("button",{name:"保存风险阈值",exact:true}));await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({warning:"-1.000000000000000001",critical:"-2.000000000000000001"});
});

it("preserves a procurement authorization identity and CAS while linked quotes, buyers and merchants change",async()=>{
  const fetch=vi.fn(async(input:RequestInfo|URL,_init?:RequestInit)=>{
    const path=String(input);const items=path.includes("purchase-quotes")?[{value:"quote-new",label:"当前可用报价",defaults:{quote_id:"quote-new",supplier_id:"supplier-new",gift_tiers:[{from_money:"0",gift_percent:"3"}],id:"quote-record",expected_version:90,version:91,enabled:true}}]:path.includes("merchants")?[{value:"merchant-new",label:"已保存商户",defaults:{id:"merchant-record",expected_version:99,enabled:true}}]:[{value:"buyer-new",label:"直属下级"}];
    return new Response(JSON.stringify(path.includes("/references/")?{items}:{id:"authorization-original",status:"saved"}),{status:200});
  });vi.stubGlobal("fetch",fetch);
  mount({name:"authorization",label:"保存采购授权",method:"POST",path:"/api/v1/operators/operator-one/procurement",fields:[{name:"id",label:"授权编号",kind:"hidden",required:true},{name:"quote_id",label:"采购报价",kind:"text",required:true,lookup_url:"/api/v1/operators/operator-one/references/purchase-quotes"},{name:"supplier_id",label:"直接上级",kind:"text",required:true},{name:"merchant_id",label:"付款商户",kind:"text",lookup_url:"/api/v1/operators/operator-one/references/merchants"},{name:"buyer_id",label:"直属下级",kind:"text",lookup_url:"/api/v1/operators/operator-one/references/buyers"},{name:"amount_money",label:"每次采购结算币种",kind:"decimal",required:true},{name:"trigger_available_atg",label:"触发库存 ATG",kind:"decimal",required:true},{name:"enabled",label:"启用授权",kind:"boolean"},{name:"expected_version",label:"授权版本",kind:"hidden",default_value:0}]},{row:{id:"authorization-original",version:7,values:{id:"authorization-original",quote_id:"quote-old",supplier_id:"supplier-old",merchant_id:"merchant-old",amount_money:"10",trigger_available_atg:"2",gift_tiers:[{from_money:"0",gift_percent:"0"}],enabled:false}}});
  expect(screen.getByText("购买 10 ATG + 赠送 0 ATG = 合计 10 ATG")).toBeTruthy();
  for(const [label,value]of [["采购报价","quote-new"],["付款商户","merchant-new"],["直属下级","buyer-new"]]){const select=screen.getByRole("combobox",{name:label});await waitFor(()=>expect((select as HTMLSelectElement).disabled).toBe(false));fireEvent.change(select,{target:{value}});}
  expect((screen.getByLabelText("直接上级",{exact:false})as HTMLInputElement).value).toBe("supplier-new");
  expect(screen.getByText("购买 10 ATG + 赠送 0.3 ATG = 合计 10.3 ATG")).toBeTruthy();
  fireEvent.change(screen.getByLabelText("触发库存 ATG", { exact: true }), { target: { value: "3" } });
  fireEvent.click(screen.getByRole("button",{name:"保存采购授权",exact:true}));await waitFor(()=>expect(fetch.mock.calls.some(call=>call[1]?.method==="POST")).toBe(true));
  expect(JSON.parse(String(fetch.mock.calls.find(call=>call[1]?.method==="POST")?.[1]?.body))).toEqual({id:"authorization-original",quote_id:"quote-new",supplier_id:"supplier-new",merchant_id:"merchant-new",buyer_id:"buyer-new",amount_money:"10",trigger_available_atg:"3",enabled:false,expected_version:7});
});

it.each(["/api/v1/operators/operator-one/marketing", "/api/v1/me/activities"])("uses campaign CAS only for the campaign selector and keeps linked plan gifts out of %s",async path=>{
  const fetch=vi.fn(async(input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify(String(input).includes("/references/campaigns")?{items:[{value:"campaign-selected",label:"本经营活动",defaults:{campaign_id:"campaign-selected",gift_atg:"3.000000000000000001",expected_version:11}}]}:String(input).includes("/references/plans")?{items:[{value:"plan-new",label:"适用套餐",defaults:{package_id:"plan-new",gift_atg:"500",expected_version:99}}]}:{id:"campaign-selected",status:"published"}),{status:200}));vi.stubGlobal("fetch",fetch);
  mount({name:"publish",label:"保存活动授权",method:"POST",path,fields:[{name:"campaign_id",label:"经营活动",kind:"text",lookup_url:"/api/v1/operators/operator-one/references/campaigns"},{name:"package_id",label:"适用套餐",kind:"text",required:true,lookup_url:"/api/v1/operators/operator-one/references/plans"},{name:"gift_atg",label:"活动赠送",kind:"decimal",required:true},{name:"expected_version",label:"活动版本",kind:"hidden",default_value:0}]},{row:{id:"campaign-old",version:7,values:{campaign_id:"campaign-old",package_id:"plan-old",gift_atg:"2"}}});
  for(const [label,value]of [["经营活动","campaign-selected"],["适用套餐","plan-new"]]){const select=screen.getByRole("combobox",{name:label});await waitFor(()=>expect((select as HTMLSelectElement).disabled).toBe(false));fireEvent.change(select,{target:{value}});}
  fireEvent.click(screen.getByRole("button",{name:"保存活动授权",exact:true}));await waitFor(()=>expect(fetch.mock.calls.some(call=>call[1]?.method==="POST")).toBe(true));
  expect(JSON.parse(String(fetch.mock.calls.find(call=>call[1]?.method==="POST")?.[1]?.body))).toEqual({campaign_id:"campaign-selected",package_id:"plan-new",gift_atg:"3.000000000000000001",expected_version:11});
});

it("copies only explicit order and receipt dependencies without unrelated defaults",async()=>{
  const fetch=vi.fn(async(input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify(String(input).includes("/references/orders")?{items:[{value:"order-one",label:"真实订单",defaults:{order_id:"order-one",customer_id:"customer-one",gift_atg:"900",expected_version:99}}]}:String(input).includes("/references/receipts")?{items:[{value:"receipt-one",label:"已核实收款",defaults:{receipt_id:"receipt-one",amount_money:"4.123456789012345678",currency:"USD",issuer_id:"issuer-one",gift_atg:"800",expected_version:88}}]}:{id:"refund-one",status:"saved"}),{status:200}));vi.stubGlobal("fetch",fetch);
  mount({name:"allocate",label:"关联收款",method:"POST",path:"/api/v1/operators/operator-one/refunds",fields:[{name:"order_id",label:"原订单",kind:"text",required:true,lookup_url:"/api/v1/operators/operator-one/references/orders"},{name:"customer_id",label:"原客户",kind:"text",required:true},{name:"receipt_id",label:"原收款",kind:"text",required:true,lookup_url:"/api/v1/operators/operator-one/references/receipts"},{name:"amount_money",label:"可分配结算币种",kind:"decimal",required:true},{name:"currency",label:"原币种",kind:"text",required:true},{name:"issuer_id",label:"原开票方",kind:"text",required:true},{name:"gift_atg",label:"本次赠送",kind:"decimal",required:true,default_value:"2"},{name:"expected_version",label:"退款版本",kind:"hidden",default_value:7}]});
  for(const [label,value]of [["原订单","order-one"],["原收款","receipt-one"]]){const select=screen.getByRole("combobox",{name:label});await waitFor(()=>expect((select as HTMLSelectElement).disabled).toBe(false));fireEvent.change(select,{target:{value}});}
  fireEvent.click(screen.getByRole("button",{name:"关联收款",exact:true}));await waitFor(()=>expect(fetch.mock.calls.some(call=>call[1]?.method==="POST")).toBe(true));
  expect(JSON.parse(String(fetch.mock.calls.find(call=>call[1]?.method==="POST")?.[1]?.body))).toEqual({order_id:"order-one",customer_id:"customer-one",receipt_id:"receipt-one",amount_money:"4.123456789012345678",currency:"USD",issuer_id:"issuer-one",gift_atg:"2",expected_version:7});
});

it("shows real FX fields for unknown and stablecoin currencies and omits them for native USD",async()=>{
  const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"refund",status:"verified"}),{status:200}));vi.stubGlobal("fetch",fetch);
  mount({name:"verify",label:"核实退款",method:"POST",path:"/api/v1/operators/operator-one/exits/leg/verify_manual",fields:[{name:"proof.money.currency",label:"实际退款币种",kind:"text",required:true},{name:"proof.external_reference",label:"实际银行流水",kind:"text",required:true},{name:"settlement_amount",label:"核实结算金额",kind:"decimal",required:true,visible_when:{field:"proof.money.currency",values:["USD"],not:true,fallback_fields:["asset","currency"]}},{name:"settlement_evidence",label:"结算核实凭据",kind:"text",required:true,visible_when:{field:"proof.money.currency",values:["USD"],not:true,fallback_fields:["asset","currency"]}}]});
  expect(screen.getByLabelText(/核实结算金额/,{selector:"input"})).toBeTruthy();
  fireEvent.change(screen.getByLabelText(/实际退款币种/,{selector:"input"}),{target:{value:"USDC"}});
  expect(screen.getByLabelText(/结算核实凭据/,{selector:"input"})).toBeTruthy();
  fireEvent.change(screen.getByLabelText(/实际银行流水/,{selector:"input"}),{target:{value:"actual-bank-reference"}});
  fireEvent.change(screen.getByLabelText(/实际退款币种/,{selector:"input"}),{target:{value:"USD"}});
  expect(screen.queryByLabelText(/核实结算金额/,{selector:"input"})).toBeNull();
  expect(screen.queryByLabelText(/结算核实凭据/,{selector:"input"})).toBeNull();
  fireEvent.click(screen.getByRole("button",{name:"核实退款",exact:true}));
  await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({proof:{money:{currency:"USD"},external_reference:"actual-bank-reference"}});
});

it("reads the locked EVM asset for FX visibility even when no money currency field exists",()=>{
  const operation:Operation={name:"verify",label:"查验链上退款",method:"POST",path:"/api/v1/operators/operator-one/refunds/leg/verify_evm",fields:[{name:"valuation.source",label:"实际估值来源",kind:"text",required:true,visible_when:{field:"asset",values:["USD"],not:true,fallback_fields:["currency"]}}]};
  show(operation,{id:"leg",values:{asset:"USDC"}});
  expect(screen.getByLabelText(/实际估值来源/,{selector:"input"})).toBeTruthy();
});

it("asks only for a public model's name and capabilities", async () => {
  show({ name: "save", label: "添加公开模型", method: "POST", path: "/api/v1/operators/operator-one/catalog", fields: [{ name: "configuration", label: "配置 JSON", kind: "json", required: true }] });
  expect(screen.queryByLabelText("计划生效时间（修订已开放模型时填写）", { exact: false })).toBeNull();
  expect(screen.getByLabelText("生效时间", { exact: true })).toBeTruthy();
  expect(screen.queryByRole("radiogroup", { name: "开放模型" })).toBeNull();
  expect(screen.queryByLabelText("客户看到的模型名称", { exact: true })).toBeNull();
  expect(screen.queryByRole("heading", {name:"提交前核对"})).toBeNull();
  expect(screen.queryByRole("heading", { name: "怎么计费" })).toBeNull();
  expect(screen.queryByRole("heading", { name: "保存前确认" })).toBeNull();
  expect(screen.queryByLabelText("完整技术配置 JSON")).toBeNull();
  fireEvent.change(screen.getByLabelText("公开模型标识", { exact: true }), { target: { value: "gpt" } });
  fireEvent.click(screen.getByRole("checkbox", { name: "对话", exact: true }));
  const fetch = vi.fn(async () => new Response(JSON.stringify({ id: "gpt", status: "saved" }), { status: 200 }));
  vi.stubGlobal("fetch", fetch);
  fireEvent.click(screen.getByRole("button", { name: "添加公开模型", exact: true }));
  await waitFor(() => expect(fetch).toHaveBeenCalled());
  const saved = JSON.parse(String(fetch.mock.calls[0]?.[1]?.body)).configuration;
  expect(saved.model.capabilities).toEqual([{ operation: "chat" }]);
  expect(saved.model.enabled).toBeUndefined();
});

it("lets a model form be closed when the submit result is unknown", async () => {
  const close = vi.fn(), blocked = vi.fn();
  vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new TypeError("connection lost")));
  mount({ name: "save", label: "添加公开模型", method: "POST", path: "/api/v1/operators/operator-one/catalog", fields: [{ name: "configuration", label: "配置 JSON", kind: "json", required: true }] }, { onClose: close, onAbandon: close, onBlockedChange: blocked });
  fireEvent.change(screen.getByLabelText("公开模型标识", { exact: true }), { target: { value: "gpt-sol" } });
  fireEvent.click(screen.getByRole("checkbox", { name: "对话", exact: true }));
  fireEvent.click(screen.getByRole("button", { name: "添加公开模型", exact: true }));
  await screen.findByRole("button", { name: "放弃并关闭", exact: true });
  await waitFor(() => expect(blocked).toHaveBeenLastCalledWith(false));
  expect((screen.getByRole("button", { name: "关闭", exact: true }) as HTMLButtonElement).disabled).toBe(false);
  fireEvent.click(screen.getByRole("button", { name: "放弃并关闭", exact: true }));
  expect(close).toHaveBeenCalled();
});

it("publishes procurement tiers through named controls and previews exact ATG",async()=>{
  const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"quote",status:"published"}),{status:200}));vi.stubGlobal("fetch",fetch);
  show({name:"quote",label:"发布阶梯报价",method:"POST",path:"/api/v1/operators/operator-one/procurement",fields:[{name:"action",label:"办理类型",kind:"hidden",default_value:"quote"},{name:"gift_tiers",label:"阶梯赠送",kind:"json",required:true,default_value:[{from_money:"0",gift_percent:"0"},{from_money:"1000",gift_percent:"1"},{from_money:"2000",gift_percent:"2"}]}]});
  expect(screen.getByText("购买 2000 ATG + 赠送 10 ATG = 合计 2010 ATG")).toBeTruthy();
  expect(screen.queryByRole("textbox",{name:/JSON/})).toBeNull();
  expect((screen.getAllByLabelText("区间起点（USD）")[0] as HTMLInputElement).disabled).toBe(true);
  fireEvent.click(screen.getByRole("button",{name:"发布阶梯报价",exact:true}));
  await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body)).gift_tiers).toEqual([{from_money:"0",gift_percent:"0"},{from_money:"1000",gift_percent:"1"},{from_money:"2000",gift_percent:"2"}]);
});
it("buys any procurement amount using the quote preview and sends only that amount",async()=>{
  const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"order",status:"awaiting_payment"}),{status:200}));vi.stubGlobal("fetch",fetch);
  show({name:"purchase",label:"按金额采购",method:"POST",path:"/api/v1/operators/operator-one/procurement/{id}/purchase",fields:[{name:"amount_money",label:"本次采购结算币种",kind:"decimal",required:true}]},{id:"quote",values:{gift_tiers:[{from_money:"0",gift_percent:"0"},{from_money:"1000",gift_percent:"1"},{from_money:"2000",gift_percent:"2"}]}});
  fireEvent.change(screen.getByLabelText("本次采购USD",{exact:false}),{target:{value:"2500"}});
  expect(screen.getByText("购买 2500 ATG + 赠送 20 ATG = 合计 2520 ATG")).toBeTruthy();
  fireEvent.click(screen.getByRole("button",{name:"按金额采购",exact:true}));
  await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({amount_money:"2500"});
});
it("previews offline procurement from the principal and sends only principal and receipt data", async () => {
  const fetch = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) => Response.json({ id: "purchase-one", status: "completed" }));
  vi.stubGlobal("fetch", fetch);
  const row = { id: "quote-one", values: { gift_tiers: [{ from_money: "0", gift_percent: "10" }] } };
  mount({ name: "offline_purchase", label: "登记线下采购", method: "POST", path: "/api/v1/operators/operator-one/procurement/{id}/offline_purchase", fields: [
    { name: "receipt_id", label: "本方已核实的整笔收款", kind: "text", required: true, default_value: "receipt-one" },
    { name: "amount_money", label: "采购本金 结算币种", kind: "decimal", required: true },
    { name: "external_method_id", label: "本次线下收款方式", kind: "select", options: [{ value: "method-one", label: "线下转账" }], default_value: "method-one", required: true },
  ] }, { row }, packageMoney);
  fireEvent.change(screen.getByLabelText("采购本金 CNY", { exact: true }), { target: { value: "20" } });
  expect(screen.getByText("购买 50 ATG + 赠送 5 ATG = 合计 55 ATG")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "登记线下采购", exact: true }));
  await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({ amount_money: "20", receipt_id: "receipt-one", external_method_id: "method-one" });
});
it("waits for server-confirmed monetary activation before previewing or submitting procurement", () => {
  const fetch = vi.fn();
  vi.stubGlobal("fetch", fetch);
  const row = { id: "quote-one", values: { gift_tiers: [{ from_money: "0", gift_percent: "0" }] } };
  mount({ name: "purchase", label: "按金额采购", method: "POST", path: "/api/v1/operators/operator-one/procurement/{id}/purchase", fields: [
    { name: "amount_money", label: "本次采购结算币种", kind: "decimal", required: true, default_value: "20" },
  ] }, { row }, { ...packageMoney, status: "scheduled", effective_at: "2000-01-01T00:00:00Z" });
  expect(screen.getByText("基础比例尚未生效，暂不提供采购换算。")).toBeTruthy();
  expect(screen.queryByText("购买 50 ATG + 赠送 0 ATG = 合计 50 ATG")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "按金额采购", exact: true }));
  expect(screen.getByRole("alert").textContent).toContain("基础比例尚未生效");
  expect(fetch).not.toHaveBeenCalled();
});
it("switches brand email inheritance without requiring or submitting hidden SMTP fields", async () => {
 const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"oem",status:"configured"}),{status:200}));vi.stubGlobal("fetch",fetch);
 show({name:"configure",label:"保存邮件服务配置",method:"POST",path:"/api/v1/operators/operator-one/mail",fields:[
  {name:"mode",label:"邮件发送方式",kind:"select",required:true,default_value:"platform",options:[{value:"platform",label:"使用平台默认服务"},{value:"custom",label:"使用本品牌的 SMTP"}]},
  {name:"host",label:"SMTP主机",kind:"text",required:true,visible_when:{field:"mode",values:["custom"]}},
  {name:"from",label:"已授权发信地址",kind:"email",required:true,visible_when:{field:"mode",values:["custom"]}},
  {name:"password",label:"SMTP密码",kind:"password",visible_when:{field:"mode",values:["custom"]}},
 ]});
 expect(screen.queryByLabelText("SMTP主机",{exact:true})).toBeNull();
 fireEvent.change(screen.getByLabelText("邮件发送方式",{exact:true}),{target:{value:"custom"}});
 fireEvent.change(screen.getByLabelText("SMTP主机",{exact:true}),{target:{value:"smtp.oem.example"}});
 fireEvent.change(screen.getByLabelText("SMTP密码",{exact:true}),{target:{value:"oem-secret"}});
 fireEvent.change(screen.getByLabelText("邮件发送方式",{exact:true}),{target:{value:"platform"}});
 fireEvent.click(screen.getByRole("button",{name:"保存邮件服务配置",exact:true}));
 await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));
 expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({mode:"platform"});
});

it("selects an invoice order, carries its issuer and never sends a client amount", async () => {
  const fetch=vi.fn(async(_input:RequestInfo|URL,init?:RequestInit)=>new Response(JSON.stringify(init?.method === "POST" ? {id:"invoice",status:"requested"} : {items:[{value:"purchase-b",label:"套餐购买 · Purchase B · 40 USD",defaults:{issuer_id:"original-seller",amount_money:"999",expected_version:99}}]}),{status:200}));
  vi.stubGlobal("fetch",fetch);
  show({name:"invoice",label:"申请发票",method:"POST",path:"/api/v1/me/invoices",fields:[{name:"issuer_id",label:"原始开票经营方",kind:"hidden"},{name:"lines.0.order_id",label:"购买订单",kind:"text",required:true,lookup_url:"/api/v1/me/references/invoice-orders"}]});
  const picker=await screen.findByRole("combobox",{name:"购买订单"});
  await waitFor(()=>expect((picker as HTMLInputElement).disabled).toBe(false));
  fireEvent.focus(picker);
  fireEvent.click(await screen.findByRole("option",{name:"套餐购买 · Purchase B · 40 USD"}));
  expect(screen.queryByLabelText(/开票金额/)).toBeNull();
  fireEvent.click(screen.getByRole("button",{name:"申请发票",exact:true}));
  await waitFor(()=>expect(fetch.mock.calls.some(([,init])=>init?.method==="POST")).toBe(true));
  const submitted=fetch.mock.calls.find(([,init])=>init?.method==="POST")?.[1];
  expect(JSON.parse(String(submitted?.body))).toEqual({issuer_id:"original-seller",lines:[{order_id:"purchase-b"}]});
});

it("submits the chosen invoice action instead of copying the saved state",async()=>{
 const attempts:unknown[]=[];
 vi.stubGlobal("fetch",vi.fn(async(_input:RequestInfo|URL,init?:RequestInit)=>{attempts.push(JSON.parse(String(init?.body)));return new Response(JSON.stringify({id:"invoice-one",status:"rejected"}),{status:200});}));
 show({name:"reject",label:"拒绝申请",method:"POST",path:"/api/v1/operators/operator-one/invoices/{id}/register",fields:[{name:"state",label:"状态",kind:"hidden",default_value:"rejected",required:true},{name:"reason",label:"拒绝原因",kind:"textarea",required:true}]},{id:"invoice-one",status:"requested",values:{state:"requested"}});
 fireEvent.change(screen.getByLabelText("拒绝原因",{exact:true}),{target:{value:"请核对抬头"}});
 fireEvent.click(screen.getByRole("button",{name:"拒绝申请",exact:true}));
 await waitFor(()=>expect(attempts).toEqual([{state:"rejected",reason:"请核对抬头"}]));
});

it("approves refunds without repeating application evidence and requires a fresh rejection reason",async()=>{
 const attempts:unknown[]=[];
 vi.stubGlobal("fetch",vi.fn(async(_input:RequestInfo|URL,init?:RequestInit)=>{attempts.push(JSON.parse(String(init?.body)));return new Response(JSON.stringify({id:"case-one",status:"approved"}),{status:200});}));
 show({name:"review",label:"审批",method:"POST",path:"/api/v1/operators/operator-one/refunds/{id}/review",fields:[{name:"decision",label:"审核决定",kind:"select",required:true,default_value:"approve",options:[{value:"approve",label:"批准"},{value:"reject",label:"拒绝"}]},{name:"evidence",label:"拒绝原因",kind:"textarea",required:true,visible_when:{field:"decision",values:["reject"]}}]}, {id:"case-one",values:{evidence:"original applicant note"}});
 expect(screen.queryByLabelText("拒绝原因",{exact:true})).toBeNull();
 fireEvent.change(screen.getByLabelText("审核决定",{exact:true}),{target:{value:"reject"}});
 expect(screen.getByLabelText("拒绝原因",{exact:true})).toHaveProperty("value","");
 expect(screen.getByLabelText("拒绝原因",{exact:true})).toHaveProperty("required",true);
 fireEvent.change(screen.getByLabelText("审核决定",{exact:true}),{target:{value:"approve"}});
 fireEvent.click(screen.getByRole("button",{name:"审批",exact:true}));
 await waitFor(()=>expect(attempts).toEqual([{decision:"approve"}]));
});
