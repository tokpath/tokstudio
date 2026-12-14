import {z} from "zod";
import { Decimal, RequestSchema, collection } from "@/lib/contracts";

export const statementPage = collection(RequestSchema).extend({
  totals:z.object({requests:z.number(), failed:z.number(), charged_atg:Decimal}).optional()
});

export function dayValue(date=new Date()){
  return [String(date.getFullYear()),String(date.getMonth()+1).padStart(2,"0"),String(date.getDate()).padStart(2,"0")].join("-");
}

// Both ends are local calendar midnights. Adding a fixed 24 hours would
// include the wrong requests when the device observes daylight saving.
export function dayRange(from:string, through:string){
  const start=new Date(from+"T00:00:00"), end=new Date(through+"T00:00:00");
  if(!Number.isFinite(start.getTime())||!Number.isFinite(end.getTime())||dayValue(start)!==from||dayValue(end)!==through) return;
  end.setDate(end.getDate()+1);
  const limit=new Date(start); limit.setDate(limit.getDate()+31);
  if(start>=end||end>limit) return;
  return {from:start.toISOString(),until:end.toISOString()};
}
