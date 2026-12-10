// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import { AuthPage } from "./auth";

const route = vi.hoisted(() => ({ search: "", push: vi.fn() }));
vi.mock("next/navigation", () => ({ useRouter: () => ({ push: route.push }), useSearchParams: () => new URLSearchParams(route.search) }));
vi.mock("./context", () => ({ useProduct: () => ({ context: { brand: session.brand, operator: session.operator } }) }));
const response = (data: unknown, init?: ResponseInit) => new Response(JSON.stringify(data), init);
const codeDelivery = { server_time: "2026-11-24T08:00:00Z", expires_at: "2026-11-24T08:05:00Z", message: "已发送验证码，请在5分钟内使用" };
const registerCode = { ...codeDelivery, registration_id: "registration-one", verification_required: true };
const resetCode = { ...codeDelivery, id: "reset-one", status: "accepted" };
const session = { kind: "customer", customer: { id: "customer-one", email: "customer@example.test", display_name: "客户" }, brand: { id: "brand-one", name: "当前品牌", api_base_url: "https://brand.test/v1", theme: {} }, operator: { id: "operator-one", name: "当前经营方", kind: "platform", brand_id: "brand-one" }, csrf_token: "csrf" };
function mount(mode: Parameters<typeof AuthPage>[0]["mode"]) { const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } }); return render(<QueryClientProvider client={cache}><AuthPage mode={mode} /></QueryClientProvider>); }
afterEach(() => { cleanup(); sessionStorage.clear(); vi.useRealTimers(); vi.unstubAllGlobals(); route.search = ""; route.push.mockReset(); });

it.each(["login", "register", "reset"] as const)("toggles the %s password without submitting or losing its value", async mode => {
  const fetch = vi.fn(async () => response({ kind: "password" }));
  vi.stubGlobal("fetch", fetch);
  if (mode === "reset") route.search = "token=opaque-reset-token";
  mount(mode);
  if (mode === "login") {
    fireEvent.change(screen.getByLabelText("邮箱", { exact: true }), { target: { value: "customer@example.test" } });
    fireEvent.click(screen.getByRole("button", { name: "继续", exact: true }));
  }
  const input = await screen.findByLabelText("密码", { exact: true }) as HTMLInputElement;
  expect(input.type).toBe("password");
  expect(input.autocomplete).toBe(mode === "login" ? "current-password" : "new-password");
  fireEvent.change(input, { target: { value: "synthetic-password" } });
  fireEvent.click(screen.getByRole("button", { name: "显示密码" }));
  expect(input.type).toBe("text");
  expect(input.value).toBe("synthetic-password");
  fireEvent.click(screen.getByRole("button", { name: "隐藏密码" }));
  expect(input.type).toBe("password");
  expect(input.value).toBe("synthetic-password");
  expect(fetch).toHaveBeenCalledTimes(mode === "login" ? 1 : 0);
});

it("keeps a wrong password in the existing account login without starting registration", async () => {
  const fetch = vi.fn(async (path: RequestInfo | URL) => String(path).endsWith("/email/continue")
    ? response({ kind: "password" })
    : response({ error: { code: "invalid_credentials", message: "邮箱或密码错误", request_id: "bad-password", retryable: false } }, { status: 401 }));
  vi.stubGlobal("fetch", fetch);
  mount("login");
  fireEvent.change(screen.getByLabelText("邮箱", { exact: true }), { target: { value: "customer@example.test" } });
  fireEvent.click(screen.getByRole("button", { name: "继续", exact: true }));
  fireEvent.change(await screen.findByLabelText("密码", { exact: true }), { target: { value: "wrong-password" } });
  fireEvent.click(screen.getByRole("button", { name: "登录", exact: true }));
  await screen.findByText("邮箱或密码错误");
  expect(screen.queryByLabelText("邮箱验证码")).toBeNull();
  expect(screen.getByRole("link", { name: "忘记密码" }).getAttribute("href")).toBe("/forgot-password");
  expect(fetch.mock.calls.map(([path]) => path)).toEqual(["/api/v1/auth/email/continue", "/api/v1/auth/login"]);
});

it("restores the new email registration and preserves the customer continuation through the password step", async () => {
  route.search = new URLSearchParams({ next: "/workspace/models?model=public-model" }).toString();
  const calls: { path: string; body: unknown }[] = [];
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL, init?: RequestInit) => {
    calls.push({ path: String(path), body: JSON.parse(String(init?.body)) });
    if (String(path).endsWith("/email/continue")) return response({ ...registerCode, kind: "registration", operator: session.operator });
    if (String(path).endsWith("/verify")) return response({ id: "customer-one", status: "verified" });
    return response(session);
  }));
  const before = mount("login");
  fireEvent.change(screen.getByLabelText("邮箱", { exact: true }), { target: { value: session.customer.email } });
  fireEvent.click(screen.getByRole("button", { name: "继续", exact: true }));
  fireEvent.change(await screen.findByLabelText("邮箱验证码"), { target: { value: "0A12B34C" } });
  fireEvent.change(screen.getByLabelText("密码", { exact: true }), { target: { value: "synthetic-password" } });
  before.unmount();

  const draft = sessionStorage.getItem("tokstudio:email-code:login");
  expect(draft).toContain("registration-one");
  expect(draft).not.toContain("0A12B34C");
  expect(draft).not.toContain("synthetic-password");
  route.search = "";
  mount("login");
  expect(screen.getByText(`邮箱：${session.customer.email}`)).toBeTruthy();
  fireEvent.change(screen.getByLabelText("邮箱验证码"), { target: { value: " 0a12 b34c " } });
  fireEvent.change(screen.getByLabelText("显示名称"), { target: { value: "客户" } });
  fireEvent.change(screen.getByLabelText("密码", { exact: true }), { target: { value: "synthetic-password" } });
  fireEvent.click(screen.getByRole("button", { name: "完成注册", exact: true }));
  fireEvent.click(await screen.findByRole("button", { name: "前往登录", exact: true }));
  expect((screen.getByLabelText("邮箱", { exact: true }) as HTMLInputElement).value).toBe(session.customer.email);
  const password = screen.getByLabelText("密码", { exact: true }) as HTMLInputElement;
  expect(password.value).toBe("");
  fireEvent.change(password, { target: { value: "synthetic-password" } });
  fireEvent.click(screen.getByRole("button", { name: "登录", exact: true }));
  await waitFor(() => expect(route.push).toHaveBeenCalledWith("/workspace/models?model=public-model"));
  expect(calls).toEqual([
    { path: "/api/v1/auth/email/continue", body: { email: session.customer.email } },
    { path: "/api/v1/auth/verify", body: { registration_id: "registration-one", code: "0A12B34C", password: "synthetic-password", display_name: "客户", operator_id: session.operator.id } },
    { path: "/api/v1/auth/login", body: { email: session.customer.email, password: "synthetic-password" } },
  ]);
  expect(sessionStorage.length).toBe(0);
});

it("normalizes six-character codes without losing leading zeroes or truncating an old long code",async()=>{
  route.search="invite=ab12c3";
  const fetch=vi.fn(async(input:RequestInfo|URL)=>{
    const code=new URL(String(input),"http://localhost").searchParams.get("invite_code")||"";
    return response({brand:session.brand,operator:session.operator,theme:{},availability:[],payment_methods:[],invitation:{code,status:/^[0-9A-Z]{6}$/.test(code)?"valid":"invalid",type:"channel",operator:session.operator}});
  });vi.stubGlobal("fetch",fetch);mount("register");
  const input=screen.getByLabelText("邀请码（可选）") as HTMLInputElement;
  expect(input.value).toBe("AB12C3");
  await waitFor(()=>expect((screen.getByRole("button",{name:"确认归属并发送验证码"}) as HTMLButtonElement).disabled).toBe(false));
  fireEvent.change(input,{target:{value:"0a1b2c"}});expect(input.value).toBe("0A1B2C");
  await waitFor(()=>expect((screen.getByRole("button",{name:"确认归属并发送验证码"}) as HTMLButtonElement).disabled).toBe(false));
  fireEvent.change(input,{target:{value:"AB12C3XXXXXXXXXXXXXXXXXX"}});
  expect(input.value).toBe("AB12C3XXXXXXXXXXXXXXXXXX");
  await waitFor(()=>expect((screen.getByRole("button",{name:"确认归属并发送验证码"}) as HTMLButtonElement).disabled).toBe(true));
  expect(fetch.mock.calls.every(([path])=>String(path).includes("invite_code="))).toBe(true);
});

it("registers on the same page with a pasted code and carries the whitelisted continuation to login", async () => {
  const next = "/workspace/plans?plan=plan-one&kol_activity=kol-one&invite=forged";
  route.search = new URLSearchParams({ next }).toString();
  const calls: { path: string; body: unknown }[] = [];
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL, init?: RequestInit) => {
    calls.push({ path: String(path), body: JSON.parse(String(init?.body)) });
    return response(String(path).endsWith("/registrations") ? registerCode : { id: "customer-one", status: "verified" });
  }));
  mount("register");
  fireEvent.change(screen.getByLabelText("显示名称"), { target: { value: "新客户" } });
  fireEvent.change(screen.getByLabelText("邮箱", { exact: true }), { target: { value: "customer@example.test" } });
  fireEvent.change(screen.getByLabelText("密码", { exact: true }), { target: { value: "customer-password" } });
  fireEvent.click(screen.getByRole("button", { name: "确认归属并发送验证码" }));
  const input = await screen.findByLabelText("邮箱验证码") as HTMLInputElement;
  expect(screen.getByRole("status").textContent).toBe(codeDelivery.message);
  expect(calls[0]).toEqual({ path: "/api/v1/auth/registrations", body: { email: "customer@example.test", password: "customer-password", display_name: "新客户", next: "/workspace/plans?plan=plan-one&kol_activity=kol-one" } });
  const confirm = screen.getByRole("button", { name: "完成注册" }) as HTMLButtonElement;
  expect(confirm.disabled).toBe(true);
  fireEvent.change(input, { target: { value: " 0a12 b34c\n" } });
  expect(input.value).toBe("0A12B34C");
  fireEvent.click(confirm);
  fireEvent.click(confirm);
  const link = await screen.findByRole("link", { name: "前往登录" });
  expect(calls).toHaveLength(2);
  expect(calls[1]).toEqual({ path: "/api/v1/auth/verify", body: { registration_id: "registration-one", code: "0A12B34C" } });
  expect(new URL(link.getAttribute("href")!, "https://brand.test").searchParams.get("next")).toBe("/workspace/plans?plan=plan-one&kol_activity=kol-one");
});

it("keeps the existing token confirmation route for email changes", async () => {
  route.search = new URLSearchParams({ token: "opaque-mail-token", next: "/workspace/models?model=public-model" }).toString();
  const fetch = vi.fn(async (_path: RequestInfo | URL, init?: RequestInit) => response({ id: "customer-one", status: "email_changed" }));
  vi.stubGlobal("fetch", fetch);
  mount("verify"); fireEvent.click(screen.getByRole("button", { name: "验证邮箱" }));
  const link = await screen.findByRole("link", { name: "前往登录" });
  expect(JSON.parse(String(fetch.mock.calls[0][1]?.body))).toEqual({ token: "opaque-mail-token" });
  expect(new URL(link.getAttribute("href")!, "https://brand.test").searchParams.get("next")).toBe("/workspace/models?model=public-model");
});

it("restores a pending registration after a same-tab reload without retaining the password or code", async () => {
  route.search = new URLSearchParams({ next: "/workspace/models?model=public-model" }).toString();
  const calls: Record<string, string>[] = [];
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL, init?: RequestInit) => {
    calls.push(JSON.parse(String(init?.body)));
    return response(String(path).endsWith("/registrations") ? registerCode : { id: "customer-one", status: "verified" });
  }));
  const before = mount("register");
  fireEvent.change(screen.getByLabelText("显示名称"), { target: { value: "新客户" } });
  fireEvent.change(screen.getByLabelText("邮箱", { exact: true }), { target: { value: "customer@example.test" } });
  fireEvent.change(screen.getByLabelText("密码", { exact: true }), { target: { value: "customer-password" } });
  fireEvent.click(screen.getByRole("button", { name: "确认归属并发送验证码" }));
  fireEvent.change(await screen.findByLabelText("邮箱验证码"), { target: { value: "0A12B34C" } });
  before.unmount();

  const stored = sessionStorage.getItem("tokstudio:email-code:register");
  expect(stored).toContain("registration-one");
  expect(stored).not.toContain("customer-password");
  expect(stored).not.toContain("0A12B34C");
  route.search = "";
  mount("register");
  expect(screen.getByText("邮箱：customer@example.test")).toBeTruthy();
  const code = screen.getByLabelText("邮箱验证码") as HTMLInputElement;
  expect(code.value).toBe("");
  fireEvent.change(code, { target: { value: "0A12B34C" } });
  fireEvent.click(screen.getByRole("button", { name: "完成注册" }));
  const link = await screen.findByRole("link", { name: "前往登录" });
  expect(new URL(link.getAttribute("href")!, "https://brand.test").searchParams.get("next")).toBe("/workspace/models?model=public-model");
  expect(calls).toHaveLength(2);
  expect(calls[1]).toEqual({ registration_id: "registration-one", code: "0A12B34C" });
  expect(sessionStorage.length).toBe(0);
});

it("resends password codes at the server deadline, handles a 429 and completes with the latest code", async () => {
  vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
  vi.setSystemTime(new Date("2030-01-01T00:00:00Z"));
  const posts: { path: string; body: unknown }[] = [];
  let resends = 0;
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL, init?: RequestInit) => {
    const body = JSON.parse(String(init?.body));
    posts.push({ path: String(path), body });
    if (String(path).endsWith("/complete")) {
      if (body.code === "INVALID0") return response({ error: { code: "invalid_verification_code", message: "验证码无效", request_id: "invalid", retryable: false } }, { status: 400 });
      return response({ id: "reset-one", status: "password_changed" });
    }
    if (String(path).endsWith("/resend")) {
      if (++resends === 1) return response({ error: { code: "verification_resend_not_ready", message: "验证码尚未过期", request_id: "early", retryable: false } }, { status: 429, headers: { "Retry-After": "2" } });
      return response({ ...resetCode, server_time: "2026-11-24T08:05:02Z", expires_at: "2026-11-24T08:10:02Z" });
    }
    return response(resetCode);
  }));
  mount("forgot");
  fireEvent.change(screen.getByLabelText("邮箱", { exact: true }), { target: { value: "customer@example.test" } });
  fireEvent.click(screen.getByRole("button", { name: "发送验证码", exact: true }));
  const input = await screen.findByLabelText("邮箱验证码") as HTMLInputElement;
  expect(screen.getByText("验证码剩余 5:00")).toBeTruthy();
  const resend = screen.getByRole("button", { name: "重新发送验证码" }) as HTMLButtonElement;
  expect(resend.disabled).toBe(true);
  fireEvent.change(input, { target: { value: "INVALID0" } });
  const password = screen.getByLabelText("密码", { exact: true }) as HTMLInputElement;
  fireEvent.change(password, { target: { value: "new-customer-password" } });
  fireEvent.click(screen.getByRole("button", { name: "显示密码" }));
  expect(password.type).toBe("text");
  fireEvent.click(screen.getByRole("button", { name: "隐藏密码" }));
  fireEvent.click(screen.getByRole("button", { name: "更新密码" }));
  await screen.findByText("验证码无效");
  expect(input.disabled).toBe(false);

  await act(() => vi.advanceTimersByTimeAsync(300_000));
  expect(screen.getByText("验证码已过期，请重新发送。")).toBeTruthy();
  fireEvent.click(resend);
  await screen.findByText("验证码尚未过期");
  expect(resend.disabled).toBe(true);
  await act(() => vi.advanceTimersByTimeAsync(2000));
  expect(resend.disabled).toBe(false);
  fireEvent.click(resend);
  await screen.findByText("验证码剩余 5:00");
  expect(input.value).toBe("");
  expect(posts.filter(item => item.path.endsWith("/resend")).map(item => item.body)).toEqual([{ id: "reset-one" }, { id: "reset-one" }]);

  fireEvent.change(input, { target: { value: "0A12B34C" } });
  fireEvent.click(screen.getByRole("button", { name: "更新密码" }));
  await screen.findByRole("link", { name: "重新登录" });
  expect(posts.at(-1)).toEqual({ path: "/api/v1/auth/password-resets/complete", body: { id: "reset-one", code: "0A12B34C", password: "new-customer-password" } });
});

it.each(["/workspace/models?model=public-model", "//evil.test", "/\\evil.test"])("redirects login only to a whitelisted internal task: %s", async next => {
  route.search = new URLSearchParams({ next, invite: "original-inviter" }).toString();
  const posts: Record<string, string>[] = [];
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL, init?: RequestInit) => {
    if (String(path).includes("/public/context")) {
      return response({ brand: session.brand, operator: session.operator, theme: {}, availability: [], payment_methods: [],
        invitation: { code: "ORIGINAL-INVITER", status: "invalid" } });
    }
    posts.push(JSON.parse(String(init?.body)));
    return response(String(path).endsWith("/email/continue") ? { kind: "password" } : session);
  }));
  mount("login");
  fireEvent.change(screen.getByLabelText("邮箱", { exact: true }), { target: { value: "customer@example.test" } });
  fireEvent.click(screen.getByRole("button", { name: "继续", exact: true }));
  fireEvent.change(await screen.findByLabelText("密码", { exact: true }), { target: { value: "customer-password" } });
  fireEvent.click(screen.getByRole("button", { name: "登录", exact: true }));
  await waitFor(() => expect(route.push).toHaveBeenCalledWith(next.startsWith("/workspace/models") ? next : "/workspace"));
  expect(posts).toEqual([
    { email: "customer@example.test", invite_code: "ORIGINAL-INVITER" },
    { email: "customer@example.test", password: "customer-password" },
  ]);
});

it("asks for a workspace only after credentials match both independent identities", async () => {
 const calls: Record<string,string>[]=[];
 vi.stubGlobal("fetch",vi.fn(async (path:RequestInfo|URL,init?:RequestInit)=>{
  if (String(path).endsWith("/email/continue")) return response({kind:"password"});
  const body=JSON.parse(String(init?.body));calls.push(body);
  return response(body.kind ? session : {kind:"workspace_choice",choices:["customer","staff"]});
 }));
 mount("login"); expect(screen.queryByRole("radio")).toBeNull();
 fireEvent.change(screen.getByLabelText("邮箱",{exact:true}),{target:{value:"customer@example.test"}});
 fireEvent.click(screen.getByRole("button",{name:"继续",exact:true}));
 fireEvent.change(await screen.findByLabelText("密码",{exact:true}),{target:{value:"customer-password"}});
 fireEvent.click(screen.getByRole("button",{name:"登录",exact:true}));
 const choice=await screen.findByRole("radio",{name:"客户服务"});
 expect(calls[0].kind).toBeUndefined();expect(route.push).not.toHaveBeenCalled();
 fireEvent.click(choice); fireEvent.click(screen.getByRole("button",{name:"登录",exact:true}));
 await waitFor(()=>expect(route.push).toHaveBeenCalledWith("/workspace"));
 expect(calls[1].kind).toBe("customer");
});

it("sends a newly provisioned employee to change their initial password",async()=>{
 vi.stubGlobal("fetch",vi.fn(async(path:RequestInfo|URL)=>response(String(path).endsWith("/email/continue")
   ? {kind:"password"}
   : {kind:"staff",staff:session.customer,workspaces:[],requires_password_change:true,csrf_token:"csrf"})));
 mount("login");
 fireEvent.change(screen.getByLabelText("邮箱",{exact:true}),{target:{value:"managed@example.test"}});
 fireEvent.click(screen.getByRole("button",{name:"继续",exact:true}));
 fireEvent.change(await screen.findByLabelText("密码",{exact:true}),{target:{value:"initial-password-test"}});
 fireEvent.click(screen.getByRole("button",{name:"登录",exact:true}));
 await waitFor(()=>expect(route.push).toHaveBeenCalledWith("/change-password"));
});
