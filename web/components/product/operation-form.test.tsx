// @vitest-environment jsdom
import { render,fireEvent,screen,waitFor,cleanup,within } from "@testing-library/react";
import { QueryClient,QueryClientProvider } from "@tanstack/react-query";
import { afterEach,expect,it,vi } from "vitest";
import { OperationForm } from "./operation-form";
import type { Operation,Entity,JSONValue } from "@/lib/contracts";
afterEach(()=>{cleanup();sessionStorage.clear();vi.unstubAllGlobals();vi.restoreAllMocks();vi.useRealTimers()});
function show(operation:Operation,row?:Entity){const cache=new QueryClient({defaultOptions:{queries:{retry:false}}});return render(<QueryClientProvider client={cache}><OperationForm operatorID={operation.path.startsWith("/api/v1/me/")?undefined:"operator-one"} operation={operation} row={row}/></QueryClientProvider>)}

it("selects named staff permissions and preserves existing extension grants",async()=>{
  const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"membership",status:"saved"}),{status:200}));vi.stubGlobal("fetch",fetch);
  show({name:"membership",label:"保存成员权限",method:"POST",path:"/api/v1/operators/operator-one/staff/{id}/membership",fields:[{name:"grants",label:"自定义权限",kind:"text",options:[{value:"catalog.manage",label:"维护平台模型与路由"},{value:"payments.manage",label:"管理收款"}]}]},{id:"membership",values:{grants:"catalog.manage,extension.inspect"}});
  expect((screen.getByRole("checkbox",{name:"维护平台模型与路由"})as HTMLInputElement).checked).toBe(true);
  expect((screen.getByRole("checkbox",{name:"现有扩展权限 · extension.inspect"})as HTMLInputElement).checked).toBe(true);
  fireEvent.click(screen.getByRole("checkbox",{name:"管理收款"}));fireEvent.click(screen.getByRole("checkbox",{name:"维护平台模型与路由"}));fireEvent.click(screen.getByRole("button",{name:"保存成员权限",exact:true}));
  await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({grants:"extension.inspect,payments.manage"});
});
it("retains hidden concurrency version and edits actual arrays without showing internal CAS fields",async()=>{const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"membership",status:"saved"}),{status:200}));vi.stubGlobal("fetch",fetch);show({name:"membership",label:"保存成员",method:"POST",path:"/api/v1/operators/operator-one/staff/{id}/membership",include_version:true,fields:[{name:"version",label:"内部版本",kind:"hidden",required:true},{name:"grants",label:"明确权限",kind:"csv",required:true}]},{id:"staff-one",version:7,values:{grants:["reports.view","catalog.manage"]}});expect(screen.queryByText("内部版本")).toBeNull();expect((screen.getByLabelText("明确权限",{exact:false}) as HTMLInputElement).value).toBe("reports.view,catalog.manage");fireEvent.click(screen.getByRole("button",{name:"保存成员",exact:true}));await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({version:7,grants:["reports.view","catalog.manage"]});await waitFor(()=>expect((screen.getByRole("button",{name:"本次操作已完成，关闭后查看最新记录"}) as HTMLButtonElement).disabled).toBe(true));});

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

it("keeps a hidden supplier address when editing the rest of its configuration", async () => {
  const posts: Array<{ configuration: { supplier_model: Record<string, JSONValue> } }> = [];
  vi.stubGlobal("fetch", vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") {
      posts.push(JSON.parse(String(init.body)));
      return Response.json({ id: "existing-supplier-model", status: "saved" });
    }
    return Response.json({ items: [{ value: "key-one", label: "测试供应商密钥", defaults: { provider_id: "provider-one" } }] });
  }));
  const operation: Operation = { name: "model", label: "编辑供应商模型", method: "POST", path: "/api/v1/operators/operator-one/providers", fields: [
    { name: "configuration", label: "供应商模型", kind: "json", required: true },
  ] };
  show(operation, { id: "existing-supplier-model", version: 1, values: {
    id: "existing-supplier-model", model: "provider-model", provider: "openai", enabled: true, credential_id: "key-one", provider_id: "provider-one",
    keep_base_url: true, capabilities: [{ operation: "chat" }],
  } });
  const input = screen.getByRole<HTMLInputElement>("textbox", { name: /^API Base URL/ });
  await waitFor(() => expect(input.disabled).toBe(false));
  expect(input.value).toBe("");
  fireEvent.change(screen.getByRole("textbox", { name: /^供应商模型名称/ }), { target: { value: "updated-provider-model" } });
  fireEvent.click(screen.getByRole("button", { name: "编辑供应商模型", exact: true }));
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0].configuration.supplier_model).toMatchObject({ keep_base_url: true, model: "updated-provider-model" });
  expect(posts[0].configuration.supplier_model).not.toHaveProperty("base_url");
});

function mount(operation: Operation, props: Partial<React.ComponentProps<typeof OperationForm>> = {}) {
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={cache}><OperationForm operatorID={operation.path.startsWith("/api/v1/me/") ? undefined : "operator-one"} operation={operation} {...props} /></QueryClientProvider>);
}
function referenceFetch(){return vi.fn(async(input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify(String(input).includes("/references/")?{items:[{value:"model-one",label:"业务模型一"}]}:{id:"saved",status:"published"}),{status:200}));}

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

it("keeps the payload fixed for a safe retry without locking navigation",async()=>{
  const close=vi.fn(),blocked=vi.fn();
  const fetch=vi.fn().mockRejectedValueOnce(new TypeError("connection lost")).mockImplementation(async()=>new Response(JSON.stringify({id:"withdrawal",status:"requested"}),{status:200}));vi.stubGlobal("fetch",fetch);
  mount({name:"withdraw",label:"申请提现",method:"POST",path:"/api/v1/operators/operator-one/withdrawals",fields:[{name:"amount_money",label:"申请金额 MYR",kind:"decimal",required:true}]},{onClose:close,onBlockedChange:blocked});
  const amount=screen.getByLabelText("申请金额 MYR",{exact:false});
  fireEvent.change(amount,{target:{value:"0.000000000000000001"}});
  fireEvent.click(screen.getByRole("button",{name:"申请提现",exact:true}));
  await screen.findByText("本次办理结果待核实");
  expect((amount as HTMLInputElement).disabled).toBe(true);
  expect((screen.getByRole("button",{name:"关闭",exact:true})as HTMLButtonElement).disabled).toBe(false);
  expect(blocked).toHaveBeenLastCalledWith(false);
  expect(close).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button",{name:"重试本次操作",exact:true}));
  await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(2));
  expect(fetch.mock.calls[1][1].body).toBe(fetch.mock.calls[0][1].body);
  expect(fetch.mock.calls[1][1].headers.get("Idempotency-Key")).toBe(fetch.mock.calls[0][1].headers.get("Idempotency-Key"));
  await screen.findByRole("button",{name:"返回记录",exact:true});expect(blocked).toHaveBeenLastCalledWith(false);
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
      return Response.json({ items: [{ value: "model-one", label: "业务模型一", defaults: { routing_version: 7, route_strategy: "lowest_latency", route_bindings: [{ id: "binding-one", supplier_model_id: "supplier-one", enabled: true }] } }] });
    }
    return Response.json({ items: [{ value: "model-two", label: "业务模型二", defaults: { public_model_id: "model-two", identity: "revision-two", expected_version: 99, routing_version: 11, route_strategy: "priority", route_bindings: [{ id: "binding-two", supplier_model_id: "supplier-two", enabled: true }] } }] });
  });
  vi.stubGlobal("fetch", fetch);
  mount({name:"save",label:"保存路由",method:"POST",path:"/api/v1/operators/operator-one/routes",fields:[{name:"configuration",label:"配置 JSON",kind:"json",required:true}]},{row:{id:"model-one",version:7,values:{public_model_id:"model-one",strategy:"lowest_latency",bindings:[{id:"binding-one",supplier_model_id:"supplier-one",priority:-2,enabled:true}]}}});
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
      return Response.json({ items: [{ value: modelID, label: modelID, defaults: { routing_version: 1, route_strategy: "lowest_latency", route_bindings: [currentBinding] } }] });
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
  expect(submitted.configuration).toEqual({ expected_version: 1, route: { public_model_id: modelID, strategy: "lowest_latency", bindings: [currentBinding] } });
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
  mount({name:"withdraw",label:"申请提现",method:"POST",path:"/api/v1/operators/operator-one/withdrawals",confirmation:"确认已核实金额和收款资料",fields:[{name:"amount_money",label:"申请金额 MYR",kind:"decimal",required:true}]},{onClose:vi.fn()});
  const amount=screen.getByLabelText("申请金额 MYR",{exact:false}),confirmation=screen.getByRole("checkbox",{name:"确认已核实金额和收款资料"});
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
  mount({name:"allocate",label:"关联款项",method:"POST",path:"/api/v1/operators/operator-one/payments/receipt/allocate",fields:[{name:"amount_money",label:"分配金额 MYR",kind:"decimal",default_value:"0.000000000000000001"}]},{onClose:vi.fn()});
  fireEvent.click(screen.getByRole("button",{name:"关联款项",exact:true}));await screen.findByText("本次办理结果待核实");
  expect((screen.getByRole("button",{name:"关闭",exact:true})as HTMLButtonElement).disabled).toBe(false);
  expect((screen.getByLabelText("分配金额 MYR")as HTMLInputElement).disabled).toBe(true);
  expect(screen.queryByText("关联款项已受理")).toBeNull();
});

it("accepts the ledger's exact eighteenth decimal place and rejects a nineteenth before submitting",async()=>{
  const fetch=vi.fn(async(_input:RequestInfo|URL,_init?:RequestInit)=>new Response(JSON.stringify({id:"receipt",status:"saved"}),{status:200}));vi.stubGlobal("fetch",fetch);
  mount({name:"receipt",label:"登记精确金额",method:"POST",path:"/api/v1/operators/operator-one/payments",fields:[{name:"amount_money",label:"金额 MYR",kind:"decimal",required:true}]});
  const amount=screen.getByLabelText("金额 MYR",{exact:false});fireEvent.change(amount,{target:{value:"0.0000000000000000001"}});fireEvent.click(screen.getByRole("button",{name:"登记精确金额",exact:true}));
  expect(screen.getByRole("alert").textContent).toContain("最多 18 位小数");expect(fetch).not.toHaveBeenCalled();
  fireEvent.change(amount,{target:{value:"0.000000000000000001"}});fireEvent.click(screen.getByRole("button",{name:"登记精确金额",exact:true}));await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(1));
  expect(JSON.parse(String(fetch.mock.calls[0]?.[1]?.body))).toEqual({amount_money:"0.000000000000000001"});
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

it("can leave an unknown save to check the list without replaying it",async()=>{
  const close=vi.fn(),blocked=vi.fn();
  const fetch=vi.fn().mockRejectedValue(new TypeError("connection lost"));vi.stubGlobal("fetch",fetch);
  mount({name:"review",label:"登记处理结果",method:"POST",path:"/api/v1/operators/operator-one/payments",fields:[{name:"reason",label:"处理结果",kind:"text",required:true}]},{onClose:close,onBlockedChange:blocked});
  fireEvent.change(screen.getByLabelText("处理结果",{exact:false}),{target:{value:"lookup"}});
  fireEvent.click(screen.getByRole("button",{name:"登记处理结果",exact:true}));
  await screen.findByText("本次办理结果待核实");
  fireEvent.click(screen.getByRole("button",{name:"关闭并查看记录"}));
  expect(close).toHaveBeenCalledOnce();
  expect(blocked).toHaveBeenLastCalledWith(false);
  expect(fetch).toHaveBeenCalledOnce();
});
