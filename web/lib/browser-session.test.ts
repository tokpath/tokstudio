import {expect,it} from "vitest";
import {QueryClient} from "@tanstack/react-query";
import {SessionSchema} from "./contracts";
import {applySessionIdentity} from "./browser-session";

const session=(permissions:string[])=>SessionSchema.parse({
  kind:"staff",staff:{id:"one",email:"owner@example.test",display_name:"Owner"},
  workspaces:[{operator:{id:"op",brand_id:"brand",name:"op",kind:"platform"},permissions}],
});

it("drops old data when access changes and keeps stable grants on refresh",()=>{
  const cache=new QueryClient();
  cache.setQueryData(["session"],session(["pricing.read","pricing.manage"]));
  const data=["records","op"];
  cache.setQueryData(data,"prior scope");
  applySessionIdentity(cache,session(["pricing.manage","pricing.read"]));
  expect(cache.getQueryData(data)).toBe("prior scope");
  applySessionIdentity(cache,session(["pricing.read"]));
  expect(cache.getQueryData(data)).toBeUndefined();
  cache.setQueryData(data,"narrower scope");
  applySessionIdentity(cache,{kind:"anonymous"});
  expect(cache.getQueryData(data)).toBeUndefined();
});
