"use client";
import { z } from "zod";
import { normalizeLocale } from "@/lib/i18n";
import { useI18n,LanguageControl } from "@/components/i18n";
import Link from "next/link";
import { allowNavigation } from "@/lib/navigation-guard";
import { createContext,useContext,useEffect,useMemo,useRef,type ReactNode,type CSSProperties } from "react";
import { useQuery,useQueryClient } from "@tanstack/react-query";
import { usePathname,useRouter } from "next/navigation";
import { WorkspaceSearch } from "./workspace-search";
import { StockSchema } from "@/lib/atg";
import { creditsQuery, resourceViewerKey } from "./resource-page-query";
import { ThemeSchema,PublicContextSchema,SessionSchema,CommandResultSchema,type PublicContext,type Session } from "@/lib/contracts";
import { request,onBrowserSessionFailure,warmConnection } from "@/lib/api-client";
import { applySessionIdentity,browserSessionChangeKey,recordBrowserSession,sessionScope } from "@/lib/browser-session";
import { operatorQueryScope } from "@/lib/command-refresh";
import { formatDecimal,safeAssetURL } from "@/lib/decimal";
import { brandForeground,brandInk,resolveTheme } from "@/lib/theme";
import { canReadResource, operatorLanding } from "@/lib/navigation";
import { LogOut, Monitor } from "lucide-react";
import { useTheme } from "next-themes";
import { Button } from "@/components/ui/button";
import { ErrorPanel,useCommand } from "./shared";
import { TokPathSite } from "@/components/legal/links";
import { SiteFooter,SiteIdentity } from "./site-identity";
import { TokPathLogo } from "./tokpath-logo";

const Context = createContext<{ context?: PublicContext; session?: Session; sessionError?: unknown; tokPathLogo?: boolean; reload: () => void }>({ reload: () => {} });
export function useProduct() { return useContext(Context); }
export function ProductProvider({ children }: { children: ReactNode }) {
  const { t } = useI18n();
  const pathname = usePathname();
  const cache = useQueryClient();
  const insideWorkspace = pathname.startsWith("/workspace") || pathname.startsWith("/manage/");
  const routeOperator = pathname.startsWith("/manage/") ? pathname.split("/")[2] : undefined;
  const context = useQuery({ queryKey: ["public-context"], queryFn: () => request("/api/v1/public/context", PublicContextSchema) });
  const session = useQuery<Session>({
    queryKey: ["session"],
    refetchInterval: query => query.state.data?.kind === "staff" ? 30_000 : false,
    refetchOnWindowFocus: "always",
    queryFn: async ({ signal }) => {
      const value = await request("/api/v1/auth/me", SessionSchema, { signal });
      if (!signal.aborted) applySessionIdentity(cache, value);
      return value;
    },
  });
  useEffect(() => {
    const refresh = () => void cache.invalidateQueries({ queryKey: ["session"], exact: true }, { cancelRefetch: false });
    const sync = (event: StorageEvent) => { if (event.key === browserSessionChangeKey) refresh(); };
    const unsubscribe = onBrowserSessionFailure(refresh);
    window.addEventListener("storage", sync);
    return () => { unsubscribe(); window.removeEventListener("storage", sync); };
  }, [cache]);
  useEffect(() => {
    let hiddenAt = 0;
    const onChange = () => {
      if (document.visibilityState === "hidden") { hiddenAt = Date.now(); return; }
      if (hiddenAt && Date.now() - hiddenAt >= 45_000) warmConnection();
      hiddenAt = 0;
    };
    document.addEventListener("visibilitychange", onChange);
    return () => document.removeEventListener("visibilitychange", onChange);
  }, []);
  useEffect(() => {
    if (routeOperator) void cache.invalidateQueries({ queryKey: ["session"], exact: true }, { cancelRefetch: false });
  }, [cache, routeOperator]);
  const transitions = session.data?.kind === "staff" ? JSON.stringify(session.data.workspaces.map(w => [w.operator.id, w.transition?.state ?? null])) : "[]";
  const previousTransitions = useRef<Map<string, string | null>>(new Map());
  useEffect(() => {
    const current = new Map<string, string | null>(JSON.parse(transitions));
    const changed = new Set<string>();
    for (const [operator, state] of current) {
      if (previousTransitions.current.has(operator) && previousTransitions.current.get(operator) !== state) changed.add(encodeURIComponent(operator));
    }
    previousTransitions.current = current;
    if (changed.size) void cache.invalidateQueries({ predicate: ({ queryKey }) => changed.has(operatorQueryScope(queryKey) || "") });
  }, [cache, transitions]);
  const current = session.data;
  const { bindAccount } = useI18n();
  const person = current?.kind === "customer" ? current.customer : current?.kind === "staff" ? current.staff : undefined;
  const account = person ? current?.kind + ":" + person.id : "";
  const savedLocale = normalizeLocale(person?.locale);
  useEffect(() => bindAccount?.(account, savedLocale, async locale => {
    await request("/api/v1/auth/locale", z.object({locale:z.literal(locale)}), {
      method: "POST", actionKey: crypto.randomUUID(), body: {locale},
    });
  }), [bindAccount, account, savedLocale]);
  const activeStaffWorkspace = current?.kind === "staff" ? current.workspaces.find(item => encodeURIComponent(item.operator.id) === routeOperator) : undefined;
  const retail = context.data?.internal ? undefined : context.data;
  const storeHost = useContext(TokPathSite);
  const presentationOperator = current?.kind === "customer" ? current.operator : activeStaffWorkspace?.operator || retail?.operator;
  // A customer of a separate channel can sign in on the shared domain.
  // Keep that seller's identity on checkout, even on the main storefront.
  const officialStore = storeHost && (pathname.startsWith("/legal/") || !presentationOperator ||
    (presentationOperator.kind === "oem" && (!retail?.operator || retail.operator.id === presentationOperator.id)));
  // Staff may enter another brand's workspace through the shared login host.
  // Its session already carries that workspace's resolved brand/channel theme.
  const resolved = ThemeSchema.parse(activeStaffWorkspace
    ? activeStaffWorkspace.operator.theme ?? (activeStaffWorkspace.operator.brand_id === context.data?.brand.id ? retail?.theme ?? context.data?.brand.theme ?? {} : {})
    : current?.kind === "customer" ? resolveTheme(current.brand.theme, current.operator.theme)
    : resolveTheme(context.data?.brand.theme, retail?.theme));
  // Only the built-in, unchanged starter palette follows the product theme.
  // Configured OEM and channel colors also apply to dialogs portalled to body.
  const branded = activeStaffWorkspace ? activeStaffWorkspace.operator.kind === "platform" || activeStaffWorkspace.operator.name === "TokPath" :
    context.data?.internal || (current?.kind === "customer" ? current.brand.name : context.data?.brand.name) === "TokPath";
  const theme = branded && !resolved.logo_url && !resolved.accent_color && resolved.primary_color === "#2563eb" &&
    resolved.background_color === "#ffffff" && resolved.text_color === "#111827" ? {} : resolved;
  const style = useMemo(() => ({
    ...(theme.primary_color ? {
      "--oem-brand": theme.primary_color, "--brand": theme.primary_color,
      "--brand-primary": theme.primary_color, "--on-brand": brandForeground(theme.primary_color),
      "--oem-ink-light": brandInk(theme.primary_color,theme.background_color||"#f7f7f8")||"var(--ink)",
      "--oem-ink-dark": brandInk(theme.primary_color,"#1b1c1f")||"var(--ink)",
      "--brand-press": theme.accent_color || theme.primary_color,
      "--on-brand-press": brandForeground(theme.accent_color || theme.primary_color),
      "--brand-soft": "color-mix(in srgb,var(--brand-primary) 12%,var(--canvas-raised))",
    } : theme.accent_color ? {
      "--brand-press": theme.accent_color, "--on-brand-press": brandForeground(theme.accent_color),
    } : {}),
    ...(theme.background_color ? { "--branding-background": theme.background_color } : {}),
    ...(theme.text_color ? { "--branding-text": theme.text_color } : {}),
  }) as CSSProperties, [theme.primary_color, theme.accent_color, theme.background_color, theme.text_color]);
  useEffect(() => {
    // Dialogs render under body, outside the page wrapper. Give them the same
    // theme, and remove the previous workspace's values when switching/logout.
    const body = document.body, hadTheme = body.classList.contains("product-theme-root");
    const previous = Object.keys(style).map(key => [key, body.style.getPropertyValue(key), body.style.getPropertyPriority(key)]);
    body.classList.add("product-theme-root");
    for (const [key, value] of Object.entries(style)) body.style.setProperty(key, String(value));
    return () => {
      for (const [key, value, priority] of previous) {
        if (value) body.style.setProperty(key, value, priority); else body.style.removeProperty(key);
      }
      if (!hadTheme) body.classList.remove("product-theme-root");
    };
  }, [style]);
  const rawLogo = safeAssetURL(theme.logo_url);
  const logo = rawLogo?.startsWith("/v1/branding/assets/")
    ? activeStaffWorkspace
      ? `/api/v1/operators/${encodeURIComponent(activeStaffWorkspace.operator.id)}/branding/assets/${rawLogo.split("/")[4]}/content`
      : `/api${rawLogo}?operator_id=${encodeURIComponent(presentationOperator?.id || "")}`
    : rawLogo;
  const internal=context.data?.internal;
  const authEntry = pathname === "/login" || pathname === "/register";
  const presentationName = activeStaffWorkspace?.operator.name || (current?.kind === "customer" ? current.brand.name : context.data?.brand.name) || "TokenHub";
  const platform = activeStaffWorkspace ? activeStaffWorkspace.operator.kind === "platform" : internal;
  const wordmark = !logo && presentationName === "TokPath";
  const tokPathLogo = wordmark || (!logo && platform);

  return <TokPathSite.Provider value={officialStore}><Context.Provider value={{ context: context.data, session: current, sessionError: session.error, tokPathLogo, reload: () => { void context.refetch(); void session.refetch(); } }}>
    {tokPathLogo && <link rel="icon" type="image/svg+xml" href="/tokpath-icon.svg" />}
    <div key={insideWorkspace && current ? sessionScope(current) : "public"} style={style} className="product-theme min-h-screen bg-canvas text-ink">
      <a href={insideWorkspace ? "#workspace-content" : "#site-content"} className="sr-only focus:not-sr-only focus:absolute focus:left-4 focus:top-4 focus:z-50 focus:rounded-control focus:bg-canvas-raised focus:px-4 focus:py-3">{t("跳到页面内容")}</a>
      <header className={insideWorkspace ? "th-app-header" : "th-public-header"}>
        <div className={`th-topbar mx-auto flex items-center gap-x-1 gap-y-1 px-3 py-2 md:gap-x-3 lg:px-6 ${insideWorkspace?"flex-nowrap":"flex-wrap max-md:[&>a:first-child]:flex-1"}`}>
          <Link href="/" aria-label={presentationName} className={`th-wordmark flex min-w-0 items-center gap-2 whitespace-nowrap font-semibold tracking-tight ${context.isPending ? "invisible" : ""}`}>
            {wordmark ? <>
              <TokPathLogo className={insideWorkspace ? "hidden h-[27px] w-auto sm:block" : "h-[27px] w-auto max-w-full"} />
              {insideWorkspace && <TokPathLogo markOnly className="size-8 shrink-0 sm:hidden" />}
            </> : <>
              {logo ? <img alt="" src={logo} className="h-8 w-8 object-contain" />
                : tokPathLogo ? <TokPathLogo markOnly className="size-8 shrink-0" />
                : <span aria-hidden className="grid size-8 shrink-0 place-items-center rounded-[10px] bg-brand text-sm text-on-brand shadow-sm">T</span>}
              <span className={insideWorkspace?"sr-only max-w-40 truncate sm:not-sr-only sm:truncate":"max-w-40 truncate"}>{presentationName}</span>
            </>}
          </Link>
          {insideWorkspace && (activeStaffWorkspace || current?.kind==="customer") && <WorkspaceSearch key={activeStaffWorkspace?.operator.id||"personal"} workspace={activeStaffWorkspace}/>}
          {retail && !insideWorkspace && current?.kind!=="staff" && <nav aria-label={t("网站")} className={`order-3 flex w-full flex-wrap items-center gap-x-3 text-sm text-ink-secondary md:order-none md:w-auto md:flex-1 md:gap-x-5`}>
          <Link className="th-header-link" href="/models" aria-current={pathname === "/models" ? "page" : undefined}>{t("模型与价格")}</Link>
          <Link className="th-header-link" href="/workspace/buy" aria-current={pathname === "/workspace/buy" ? "page" : undefined}>{t("购买 ATG")}</Link></nav>}
          {current?.kind === "customer" ? <div className="ml-auto flex min-w-0 items-center gap-1 text-[13px] sm:gap-3"><HeaderBalance/><Link className={insideWorkspace ? "hidden" : "hidden xl:inline"} href="/workspace">{t("客户工作台")}</Link><span className="th-account-user"><span aria-hidden>{Array.from(current.customer.display_name)[0]?.toUpperCase()}</span><span className="max-w-36 truncate">{current.customer.display_name}</span></span><Logout /></div> : current?.kind === "staff" ? <div className="ml-auto flex min-w-0 items-center gap-1 text-[13px] sm:gap-3">{activeStaffWorkspace && canReadResource(activeStaffWorkspace,"procurement") && <HeaderStock session={current} workspace={activeStaffWorkspace}/>}<Link className={insideWorkspace ? "hidden" : "hidden xl:inline"} href={current.workspaces.length ? operatorLanding(current.workspaces.find(item => item.operator.id === current.active_operator_id) || current.workspaces[0]) : "/login"}>{t("经营管理")}</Link><span className="th-account-user"><span aria-hidden>{Array.from(current.staff.display_name)[0]?.toUpperCase()}</span><span className="max-w-36 truncate">{current.staff.display_name}</span></span><Logout /></div> : context.data && !authEntry && <Button asChild size="sm" className="ml-auto shrink-0 max-md:max-w-[43%] max-md:px-2"><Link href="/login">{t(internal?"经营人员登录":"登录或注册")}</Link></Button>}
          <div className={`flex shrink-0 items-center gap-1 md:gap-3 ${authEntry && current?.kind !== "staff" && current?.kind !== "customer" ? "ml-auto" : ""}`}>
            <LanguageControl compact={insideWorkspace ? true : "narrow"} />
            <ThemeControl />
          </div>
        </div>
      </header>
      {context.isError && <div className="mx-auto max-w-[1500px] px-5 pt-4"><ErrorPanel error={context.error} retry={() => void context.refetch()} compact /></div>}
      {retail && !insideWorkspace && !authEntry && <SiteIdentity brandName={retail.brand.name} operator={presentationOperator} />}
      <div id="site-content">{children}</div>
      {retail && !authEntry && <SiteFooter operator={presentationOperator} insideWorkspace={insideWorkspace} />}
    </div>
  </Context.Provider></TokPathSite.Provider>;
}
function Logout() {
  const { t } = useI18n();
  const command = useCommand("/api/v1/auth/logout", CommandResultSchema, "POST", { invalidateQueries: false });
 const queryClient = useQueryClient(), router = useRouter();
  return <span className="relative shrink-0"><button title={t("退出")} className="grid size-9 place-items-center rounded-control text-xs hover:bg-canvas text-ink-mute transition-colors hover:text-ink" disabled={command.busy} onClick={async () => { if (!allowNavigation()) return; const result = await command.run({}); if (result) { recordBrowserSession(queryClient, { kind: "anonymous" }); router.replace("/login"); } }}><LogOut aria-hidden size={16}/><span className="sr-only">{command.unresolved ? t("重试退出") : t("退出")}</span></button>{!!command.error && <span role="alert" className="absolute right-0 top-full z-10 w-44 rounded-control border border-hairline bg-canvas-raised p-2 text-danger">{command.error instanceof Error ? t(command.error.message) : t("退出失败")}</span>}</span>;
}

function ThemeControl() {
  const { t } = useI18n();
  const { theme, setTheme } = useTheme();
  return <label className="relative flex size-10 shrink-0 items-center justify-center overflow-hidden rounded-control text-ink-mute hover:bg-canvas focus-within:ring-2 focus-within:ring-brand"><Monitor size={15} aria-hidden="true" /><select aria-label={t("显示主题")} value={theme || "system"} onChange={event => setTheme(event.target.value)} className="absolute inset-0 size-full min-w-0 cursor-pointer appearance-none opacity-0"><option value="system">{t("跟随系统")}</option><option value="light">{t("浅色")}</option><option value="dark">{t("深色")}</option></select></label>;
}

function HeaderBalance(){
 const {session}=useProduct();
 const {t}=useI18n();
 const query=useQuery(creditsQuery(session));
 if(!query.data) return null;
 return <Link className="th-top-balance" title={t("可用 ATG")} href="/workspace/buy">
  <span className="max-w-36 truncate">{formatDecimal(query.data.customer_atg.available)} ATG</span><span className="hidden sm:inline" aria-hidden>＋</span>
 </Link>
}

function HeaderStock({ session, workspace }: {session: Extract<Session,{kind:"staff"}>; workspace: Extract<Session,{kind:"staff"}>["workspaces"][number]}){
 const {t}=useI18n();
 const id=encodeURIComponent(workspace.operator.id),path="/api/v1/operators/"+id+"/atg/inventory";
 const stock=useQuery({queryKey:["atg",path,resourceViewerKey(session,workspace)],queryFn:({signal})=>request(path, StockSchema,{signal}),staleTime:15000});
 return <Link href={`/manage/${id}/procurement`} className={`flex min-w-0 items-center gap-1.5 rounded-control px-2 py-1.5 text-xs font-medium tabular-nums ${stock.data?.low?"bg-hold-soft text-hold":"bg-brand-soft text-brand-emphasis"}`}>
    <span className="sr-only sm:not-sr-only">{t("可售库存")}</span><span className="max-w-32 truncate">{stock.data?formatDecimal(stock.data.available):"—"} ATG</span>
 </Link>
}
