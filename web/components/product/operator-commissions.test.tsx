// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { SearchParamsContext } from "next/dist/shared/lib/hooks-client-context.shared-runtime";
import { afterEach, expect, it, vi } from "vitest";
import { useInsertionEffect } from "react";
import type { ResourcePage, Session } from "@/lib/contracts";
import { OperatorCommissionsScreen } from "./operator-commissions";

let permissions = ["*"];
vi.mock("./context", () => ({ useProduct: () => ({ session: {kind:"staff",staff:{id:"staff-one",email:"finance@example.test",display_name:"Finance"},workspaces:[{operator:{id:"operator-one",kind:"oem",brand_id:"brand-one",name:"OEM"},permissions}]} as Session }) }));
afterEach(() => { cleanup(); vi.unstubAllGlobals(); vi.restoreAllMocks(); permissions = ["*"]; window.history.replaceState(null,"","/"); });
const page = (name:string, extra:Partial<ResourcePage> = {}):ResourcePage => ({title:name,description:"",items:[{id:name,status:"effective",values:{name}}],columns:[],operations:[],row_operations:[],...extra});
const response = (value:unknown) => new Response(JSON.stringify(value),{status:200,headers:{"Content-Type":"application/json"}});
function CommitAddress({ url }: { url?: string }) {
  // Next updates location in an insertion effect, after the new list renders.
  useInsertionEffect(() => { if (url) window.history.replaceState(null, "", url); }, [url]);
  return null;
}
function mount(record?:string, search?:string) {
  const cache = new QueryClient({defaultOptions:{queries:{retry:false,staleTime:60_000}}});
  const content = (value?:string, params?:string, url?:string) => <QueryClientProvider client={cache}><SearchParamsContext.Provider value={params === undefined ? null : new URLSearchParams(params)}><CommitAddress url={url}/><OperatorCommissionsScreen operatorID="operator-one" record={value}/></SearchParamsContext.Provider></QueryClientProvider>;
  const view = render(content(record, search));
  return (value?:string, params?:string, url?:string) => view.rerender(content(value, params, url));
}

it("shows only referral rules and payout applications and clears old filters",async()=>{
 window.history.replaceState(null,"","/manage/operator-one/commissions?q=old&cursor=old-page");
 const calls:string[]=[];
 vi.stubGlobal("fetch",vi.fn(async(input:RequestInfo|URL)=>{const url=String(input);calls.push(url);return response(page(url.includes("withdrawals")?"Payout application":"Referral rule"))}));
 mount();await screen.findByText("Referral rule");
 expect(screen.getAllByRole("tab")).toHaveLength(2);
 expect(screen.queryByRole("tab",{name:"提现方式"})).toBeNull();
 fireEvent.click(screen.getByRole("tab",{name:"提现申请"}));await screen.findByText("Payout application");
 expect(calls.at(-1)).toBe("/api/v1/operators/operator-one/withdrawals?view=requests");
 expect(window.location.search).not.toContain("cursor=");
});

it("lets payout staff enter applications directly without reading marketing rules",async()=>{
  permissions=["withdrawals.read","withdrawals.manage"];
  window.history.replaceState(null,"","/manage/operator-one/commissions?section=requests&record=payout-one");
  const fetch=vi.fn(async()=>response(page("Original payout")));vi.stubGlobal("fetch",fetch);
  mount("payout-one");await screen.findByText("Original payout");
  expect(screen.queryByRole("tab",{name:"分佣规则"})).toBeNull();
  expect(screen.getByRole("tab",{name:"提现申请"}).getAttribute("aria-selected")).toBe("true");
  expect(fetch.mock.calls).toHaveLength(1);
  expect(screen.getByRole("link",{name:"返回全部记录"}).getAttribute("href")).toBe("/manage/operator-one/commissions?section=requests");
});

it("does not expose payout data to staff who manage only referral rules",async()=>{
  permissions=["commissions.read","marketing.manage"];
  window.history.replaceState(null,"","/manage/operator-one/commissions?section=methods");
  const calls:string[]=[];
  vi.stubGlobal("fetch",vi.fn(async(input:RequestInfo|URL)=>{calls.push(String(input));return response(page("Referral rule"));}));
  mount();await screen.findByText("Referral rule");
  expect(screen.getAllByRole("tab")).toHaveLength(1);
  expect(calls.every(url=>!url.includes("withdrawals"))).toBe(true);
});

it("leaves linked application context when returning to all applications on the same route",async()=>{
  window.history.replaceState(null,"","/manage/operator-one/commissions?section=requests&record=payout-one");
  const calls:string[]=[];
  vi.stubGlobal("fetch",vi.fn(async(input:RequestInfo|URL)=>{const url=String(input);calls.push(url);return response(page(url.includes("record=")?"Linked payout":"All payouts"));}));
  const rerender=mount("payout-one");await screen.findByText("Linked payout");
  window.history.replaceState(null,"","/manage/operator-one/commissions?section=requests");
  rerender();await screen.findByText("All payouts");
  expect(calls.at(-1)).not.toContain("record=");
  expect(screen.queryByText("正在办理关联事项")).toBeNull();
});

it("keeps canonical tab URLs and reuses both reads when traversing history", async () => {
  window.history.replaceState(null, "", "/manage/operator-one/commissions?section=rules");
  const replace = vi.spyOn(window.history, "replaceState");
  const fetch = vi.fn(async (input: RequestInfo | URL) => response(page(String(input).includes("withdrawals") ? "Payout application" : "Referral rule")));
  vi.stubGlobal("fetch", fetch);
  mount();
  await screen.findByText("Referral rule");
  expect(replace).not.toHaveBeenCalled();

  fireEvent.mouseEnter(screen.getByRole("tab", { name: "提现申请" }));
  await waitFor(() => expect(fetch).toHaveBeenCalledTimes(2));
  fireEvent.click(screen.getByRole("tab", { name: "提现申请" }));
  await screen.findByText("Payout application");
  expect(window.location.search).toBe("?section=requests");

  window.history.back();
  await screen.findByText("Referral rule");
  expect(window.location.search).toBe("?section=rules");
  window.history.forward();
  await screen.findByText("Payout application");
  expect(window.location.search).toBe("?section=requests");
  expect(fetch.mock.calls.map(([path]) => path)).toEqual(["/api/v1/operators/operator-one/commissions", "/api/v1/operators/operator-one/withdrawals?view=requests"]);
});

it("keeps the new tab and filters when the router commits the address after rendering", async () => {
  window.history.replaceState(null, "", "/manage/operator-one/commissions?section=requests&record=payout-one&q=old-customer");
  const fetch = vi.fn(async (input: RequestInfo | URL) => response(page(String(input).includes("withdrawals") ? "Payout application" : "Referral rule")));
  vi.stubGlobal("fetch", fetch);
  const show = mount("payout-one", window.location.search);
  await screen.findByText("Payout application");
  expect(screen.getByText("正在办理关联事项")).toBeTruthy();

  show(undefined, "section=rules", "/manage/operator-one/commissions?section=rules");
  await screen.findByText("Referral rule");
  expect(screen.queryByText("正在办理关联事项")).toBeNull();
  expect(window.location.search).toBe("?section=rules");
  expect(fetch.mock.calls.filter(([path]) => String(path).includes("/commissions"))).toEqual([["/api/v1/operators/operator-one/commissions", expect.anything()]]);
});

it("keeps an uncertain payout action mounted when switching tabs and retries the original action",async()=>{
  permissions=["*"];
  window.history.replaceState(null,"","/manage/operator-one/commissions?section=requests");
  const attempts:{key:string|null;body:string}[]=[];
  vi.stubGlobal("fetch",vi.fn(async(input:RequestInfo|URL,init?:RequestInit)=>{
    if(init?.method==="POST"){
      expect(String(input)).toBe("/api/v1/operators/operator-one/withdrawals/payout-one/approve");
      attempts.push({key:new Headers(init.headers).get("Idempotency-Key"),body:String(init.body)});
      if(attempts.length===1)throw new TypeError("network interrupted");
      return response({id:"payout-one",status:"approved"});
    }
    return response(page("Payout application",{items:[{id:"payout-one",status:"requested",values:{name:"Payout application"},allowed_actions:["approve"]}],row_operations:[{name:"approve",label:"审核申请",method:"POST",path:"/api/v1/operators/operator-one/withdrawals/{id}/approve",fields:[]}]}));
  }));
  mount();fireEvent.click(await screen.findByRole("button",{name:"审核申请"}));
  fireEvent.click(screen.getByRole("button",{name:"审核申请",exact:true}));
  await screen.findByRole("button",{name:"重试本次操作"});
  fireEvent.click(screen.getByRole("tab",{name:"分佣规则",hidden:true}));
  expect(window.location.search).toContain("section=requests");
  expect(screen.getByRole("dialog")).toBeTruthy();
  fireEvent.click(screen.getByRole("button",{name:"重试本次操作"}));
  await waitFor(()=>expect(attempts).toHaveLength(2));
  expect(attempts[1]).toEqual(attempts[0]);
  await screen.findByRole("button",{name:"本次操作已完成，关闭后查看最新记录"});
});
