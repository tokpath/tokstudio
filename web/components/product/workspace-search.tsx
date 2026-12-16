"use client";
import Link from "next/link";
import { useEffect, useRef, useState } from "react";
import { ArrowUpRight, Search, X } from "lucide-react";
import { useI18n } from "@/components/i18n";
import { Input } from "@/components/ui/input";
import { allowNavigation } from "@/lib/navigation-guard";
import { customerSections, operatorResourcePath, visibleOperatorSections } from "@/lib/navigation";
import type { Session } from "@/lib/contracts";

type Workspace = Extract<Session, { kind:"staff" }>["workspaces"][number];

export function WorkspaceSearch({ workspace }: { workspace?: Workspace }) {
  const { t } = useI18n();
  const dialog = useRef<HTMLDialogElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const [value,setValue] = useState("");
  const [open,setOpen] = useState(false);
  const [active,setActive] = useState(0);
  const sections = workspace ? visibleOperatorSections(workspace) : customerSections;
  const pages = sections.flatMap(group => group.items.map(([key,label]) => ({
    key, label:t(label), group:t(group.group),
    href:workspace ? operatorResourcePath(workspace.operator.id,key) : "/workspace"+(key?"/"+key:"")
  })));
  if (!workspace) pages.unshift({key:"new-key",label:t("创建 API Key"),group:t("API Key"),href:"/workspace/keys?create=1"});
  const query = value.trim().toLocaleLowerCase();
  // Operations with a required target lead to the appropriate selector. Never
  // offer a command for a hidden page or run a mutation from the search box.
  const actions: Record<string,string[]> = {};
  if (!workspace) {
    actions.requests = ["费用明细与结果", "下载对账单"];
  } else if (!workspace.transition) {
    const can = (permission:string) => workspace.permissions.some(value => value === "*" || value === permission);
    if (can("catalog.manage")) {
      actions.catalog = ["创建模型池", "复制模型池"];
      actions.providers = ["接入供应商模型"];
      actions.routes = ["配置路由"];
      actions.bifrost = ["设置同步间隔"];
    }
    if (can("sales.manage")) {
      actions.pricing = ["上架", "下架"];
      if (workspace.operator.kind !== "channel") actions.pricing.push("授权管理");
      if (workspace.operator.kind === "platform") actions.pricing.push("整池倍率", "编辑倍率");
    }
  }
  const contains = (text:string) => text.toLocaleLowerCase().includes(query);
  const matches = pages.flatMap(p => {
    if ([p.label,p.group,p.key,...(p.key==="bifrost"?["models.dev","Bifrost"]:[])].some(contains)) return [p];
    const action = actions[p.key]?.map(key => t(key)).find(contains);
    return action ? [{...p,group:action}] : [];
  });
  function show(){
    setValue(""); setActive(0); setOpen(true);
  }
  function close(){
    dialog.current?.close();
    // Reset synchronously. The native close event can arrive after the next shortcut.
    setOpen(false);
  }
  useEffect(()=>{
    if(open){dialog.current?.showModal();input.current?.focus()}
  },[open]);
  useEffect(()=>{
    function shortcut(event:KeyboardEvent){
      if ((event.ctrlKey||event.metaKey)&&event.key.toLowerCase()==="k"&&!event.isComposing&&!document.querySelector('dialog[open],[role="dialog"][data-state="open"]')) {
        event.preventDefault(); show();
      }
    }
    window.addEventListener("keydown",shortcut);
    return ()=>window.removeEventListener("keydown",shortcut);
  },[]);
  useEffect(()=>{
    if (open) dialog.current?.querySelector("[data-selected=true]")?.scrollIntoView?.({block:"nearest"});
  },[active,open]);
  return <>
    <button type="button" onClick={show} aria-label={t("搜索页面和操作")} aria-haspopup="dialog"
      className="flex min-h-9 shrink-0 items-center gap-2 rounded-control p-2 text-sm text-ink-secondary hover:bg-canvas lg:w-64 lg:border lg:border-hairline lg:bg-canvas lg:px-3 lg:text-[13px]">
      <Search size={16}/><span className="hidden flex-1 truncate text-left lg:block">{t("搜索页面和操作")}</span><kbd className="hidden text-xs text-ink-mute lg:inline">⌘ K</kbd>
    </button>
    {open&&<dialog ref={dialog} aria-label={t("搜索页面和操作")} className="mx-auto mb-auto mt-[10vh] w-[min(94vw,34rem)] overflow-hidden rounded-xl border border-hairline bg-canvas-raised text-ink shadow-xl backdrop:bg-black/35"
      onClick={e=>{if(e.target===e.currentTarget)close()}}
      onCancel={event=>{event.preventDefault();close()}}>
      <div className="p-3">
        <div className="flex items-center gap-2"><Input ref={input} value={value} autoComplete="off" placeholder={t("搜索页面和操作")}
          aria-label={t("搜索页面和操作")} aria-controls="workspace-destinations" aria-activedescendant={matches[active]?`destination-${active}`:undefined}
          onChange={e=>{setValue(e.target.value); setActive(0)}}
          onKeyDown={e=>{
            if(e.nativeEvent.isComposing||!matches.length)return;
            if(e.key==="Enter"){ e.preventDefault(); dialog.current?.querySelector<HTMLAnchorElement>("[data-selected=true]")?.click(); }
            if(e.key==="ArrowDown"||e.key==="ArrowUp"){
              e.preventDefault();setActive(i=>(i+(e.key==="ArrowDown"?1:-1)+matches.length)%matches.length);
            }
          }}/>
          <button type="button" aria-label={t("关闭")} className="rounded-control p-2 hover:bg-canvas" onClick={close}><X size={18}/></button>
        </div>
        <nav id="workspace-destinations" className="mt-2 max-h-[54dvh] overflow-y-auto" aria-label={t("搜索结果")}>
          {matches.map((item,i)=><Link key={item.key} href={item.href} prefetch={false} id={`destination-${i}`} data-selected={active===i}
            onNavigate={e=>{ if(!allowNavigation()){e.preventDefault();return} close() }}
            className="flex min-h-11 items-center gap-3 rounded-control px-3 py-2 text-sm hover:bg-canvas data-[selected=true]:bg-brand-soft data-[selected=true]:text-brand-emphasis">
            <span className="flex-1 font-medium">{item.label}</span>{item.group !== item.label && <span className="text-xs text-ink-secondary">{item.group}</span>}<ArrowUpRight size={15}/>
          </Link>)}
          {!matches.length&&<p role="status" className="p-5 text-sm text-ink-secondary">{t("没有匹配的页面")}</p>}
        </nav>
      </div>
    </dialog>}
  </>;
}
