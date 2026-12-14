"use client";

import { useEffect,useState } from "react";
import { useSearchParams } from "next/navigation";

// Native history entries keep the App Router's current segment mounted.
// Updating a local filter must not refetch the shell or reset a text input.
export function setListQuery(changes: Record<string,string>, {push=false,trail}:{push?:boolean;trail?:string[]}={}) {
  const url=new URL(window.location.href);
  for(const [key,value] of Object.entries(changes)) {
    if(value) url.searchParams.set(key,value); else url.searchParams.delete(key);
  }
  if(url.href===window.location.href)return;
  const current=window.history.state;
  const state=current?.drawer?{drawer:current.drawer,returnY:current.returnY,origin:current.origin}:{};
  if(push)window.history.pushState({}, "", url);
  else window.history.replaceState({...state,trail:trail??current?.trail}, "", url);
}

export function showRecord(id: string, key="record", detail:Record<string,string>={}) {
  const url=new URL(window.location.href);
  if(url.searchParams.get(key)===id)return;
  const replacing=url.searchParams.has(key);
  url.searchParams.set(key,id);
  for(const [field,value] of Object.entries(detail)) {
    if(value)url.searchParams.set(field,value);else url.searchParams.delete(field);
  }
  const page=window.history.state?.tokenhubAuditPage;
  const state={drawer:key,origin:url.pathname,returnY:window.scrollY,trail:window.history.state?.trail,
    tokenhubAuditPage:page&&{...page,href:url.href}};
  if(replacing)window.history.replaceState(window.history.state?.drawer===key?state:{}, "", url);
  else window.history.pushState(state,"",url);
}

export function hideRecord(key="record", clear:Record<string,string>={}) {
  const state=window.history.state;
  if(state?.drawer===key && state.origin===window.location.pathname && window.history.length>1)window.history.back();
  else setListQuery({[key]:"",...clear});
}

export function useListRecord(key="record") {
  const selected=useSearchParams()?.get(key)||undefined;
  return [selected,(id?:string)=>id?showRecord(id,key):hideRecord(key)] as const;
}

// On a direct reload the table may finish loading after the browser restores
// scroll. Only restore a position saved when this drawer was opened here.
export function useDrawerScroll(ready:boolean,key="record") {
  const selected=useSearchParams()?.get(key);
  useEffect(()=>{
    const state=window.history.state;
    if(!ready||!selected||state?.drawer!==key||state.origin!==window.location.pathname||!Number.isFinite(state.returnY)||!state.returnY) return;
    const frame=requestAnimationFrame(()=>window.scrollTo({top:state.returnY,behavior:"instant"}));
    return ()=>cancelAnimationFrame(frame);
  },[ready,selected,key]);
}

// Keep a controlled input responsive while the router updates. Browser
// history is the source of truth only on initial load and history traversal.
export function useListFilter(field:string) {
  const [value,setValue] = useState("");
  useEffect(()=>{
    const sync=()=>setValue(new URLSearchParams(window.location.search).get(field)||"");
    sync();
    window.addEventListener("popstate",sync);
    return ()=>window.removeEventListener("popstate",sync);
  },[field]);
  return [value,(next:string)=>{setValue(next);setListQuery({[field]:next});}] as const;
}
