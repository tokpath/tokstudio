"use client";
import { OperatorTransitionNotice } from "./operator-transition";
import { useI18n } from "@/components/i18n";
import Link from "next/link";
import { allowNavigation } from "@/lib/navigation-guard";
import { usePathname,useRouter } from "next/navigation";
import { startTransition,useEffect,useOptimistic,useState,type ComponentProps,type ReactNode } from "react";
import { Bell,Boxes,ChartNoAxesCombined,ChevronDown,ChevronRight,PanelLeftClose,PanelLeftOpen,Building2,CircleUserRound,CreditCard,Gift,KeyRound,LayoutDashboard,Menu,Package,Settings2,SlidersHorizontal,Users,X } from "lucide-react";
import { TelegramSupport } from "@/components/legal/links";
import { useProduct } from "./context";
import { useQueryClient } from "@tanstack/react-query";
import { authContinuation,safeWorkspaceNext } from "@/lib/customer-next";
import { canReadResource,customerSections,operatorLanding,sectionForResource,visibleOperatorSections } from "@/lib/navigation";
import { Empty,ErrorPanel,Loading,Notice } from "./shared";
import { UnreadBadge,useUnreadNotifications } from "./notification-count";
import { customerKeyList,customerModelPools,prefetchOperatorResource } from "./resource-page-query";

const icons = { overview:LayoutDashboard, keys:KeyRound, models:Boxes, funds:CreditCard, promotion:Gift, account:CircleUserRound, customers:Users, marketing:Gift, reports:ChartNoAxesCombined, settings:Settings2, inventory:Package };
const kindNames: Record<string, string> = { platform: "平台经营空间", oem: "OEM 经营空间", channel: "渠道经营空间" };
type LinkIntent = Pick<ComponentProps<typeof Link>, "prefetch" | "onMouseEnter" | "onFocus" | "onNavigate">;

export function WorkspaceShell({ children, operatorID }: { children: ReactNode; operatorID?: string }) {
  const { t } = useI18n();
  const { session, sessionError, reload } = useProduct();
  const workspace = session?.kind === "staff" ? session.workspaces.find(item => item.operator.id === operatorID) : undefined;
  const unread = useUnreadNotifications(session?.kind === "customer" ? "/api/v1/me/notifications/unread-count" : workspace && canReadResource(workspace, "notifications") ? `/api/v1/operators/${encodeURIComponent(workspace.operator.id)}/notifications/unread-count` : undefined);
  const path = usePathname(), router = useRouter();
  const cache = useQueryClient();
  const [destination, setDestination] = useOptimistic(path);
  // undefined follows the route, null deliberately closes every group.
  const [expanded, setExpanded] = useState<string | null>();
  const [collapsed, setCollapsed] = useState(false);
  const [smallScreen, setSmallScreen] = useState(false);
  useEffect(() => {
    try { setCollapsed(localStorage.getItem("tokpath.sidebar") === "compact"); } catch { /* session-only */ }
    const viewport = window.matchMedia?.("(min-width: 1024px)");
    if (!viewport) return;
    const sync = () => setSmallScreen(!viewport.matches);
    sync();
    viewport.addEventListener?.("change", sync);
    return () => viewport.removeEventListener?.("change", sync);
  }, []);
  function toggleSidebar() {
    setCollapsed(!collapsed);
    try { localStorage.setItem("tokpath.sidebar", collapsed ? "full" : "compact"); } catch { /* session-only */ }
  }
  const [mobileOpen, setMobileOpen] = useState(false), [continuation, setContinuation] = useState<string>();
  useEffect(() => { setExpanded(undefined); setMobileOpen(false); setContinuation(safeWorkspaceNext(path + window.location.search)); }, [path, session?.kind]);
  if (sessionError) return <main className="mx-auto max-w-3xl p-8"><ErrorPanel error={sessionError} retry={reload} /></main>;
  if (!session) return <main className="mx-auto max-w-3xl px-5 py-16"><Loading /></main>;
  if (session.kind === "anonymous") return <main className="mx-auto max-w-xl px-5 py-20"><Empty title={t("登录后查看你的工作空间")}><Link href={authContinuation("/login", continuation)} className="text-brand-emphasis underline">{t("前往登录")}</Link></Empty></main>;
  if (session.kind === "staff" && session.requires_password_change) return <main className="mx-auto max-w-xl px-5 py-20"><Notice>{t("请先修改初始密码，再进入经营空间")}<Link href="/change-password" className="ml-2 underline">{t("修改初始密码")}</Link></Notice></main>;
  if ((!operatorID && session.kind !== "customer") || (operatorID && session.kind !== "staff")) return <main className="mx-auto max-w-2xl p-8"><Notice>{t("当前登录身份无法访问此空间。")}<Link href="/login" className="ml-2 underline">{t("使用对应身份登录")}</Link></Notice></main>;
  if (operatorID && !workspace) return <main className="mx-auto max-w-2xl p-8"><Empty title={t("没有这个经营空间的访问权限")}>{t("请联系经营方负责人授予相应人员权限。")}</Empty></main>;
  const sections = workspace ? visibleOperatorSections(workspace) : customerSections;
  const base = operatorID ? `/manage/${encodeURIComponent(operatorID)}` : "/workspace";
  const navigating = destination !== path;
  const sidebarPath = destination === base || destination.startsWith(`${base}/`) ? destination : path;
  const rawResource = sidebarPath.slice(base.length).replace(/^\//, "").split("/")[0];
  const resource = rawResource==="procurement-invoices"?"invoices":rawResource==="exits"?"takeovers":rawResource;
  const contentResource = path.slice(base.length).replace(/^\//, "").split("/")[0];

  const activeSection = sectionForResource(sections,resource);
  function hrefFor(resource: string) {
    return `${base}${resource ? `/${resource}` : ""}`;
  }
  function navigate(href: string) {
    setMobileOpen(false);

    startTransition(() => {
      setDestination(href.split("?")[0]);
      router.push(href);
    });
  }
  function intentFor(item: string, prepare = true): LinkIntent {
    if (!session || session.kind === "anonymous") return {};
    const href = hrefFor(item);
    const prefetch = () => {
      if (href === window.location.pathname + window.location.search) return;
      router.prefetch(href);
      if (workspace && session.kind === "staff") {
        prefetchOperatorResource(cache, session, workspace, item, "");
      } else if (session.kind === "customer") {
        if (item === "keys" || item === "") void cache.prefetchQuery(customerKeyList(session));
        if (item === "models") void cache.prefetchQuery(customerModelPools(session));
      }
    };
    return {
      prefetch: false,
      onMouseEnter: prepare ? prefetch : undefined,
      onFocus: prepare ? prefetch : undefined,
      onNavigate: event => {
        event.preventDefault();
        if (href === window.location.pathname + window.location.search) { setMobileOpen(false); return; }
        if (!allowNavigation()) return;
        prefetch();
        navigate(href);
      },
    };
  }
  const displayName = workspace?.operator.name || (session.kind === "customer" ? session.operator.name : t("工作空间"));
  const primarySections = sections.map(section => ({ ...section, items: section.items.filter(([item]) => item !== "notifications") })).filter(section => section.items.length);
  const tools: readonly (readonly [string, string])[] = workspace ? (canReadResource(workspace, "notifications") ? [["notifications", "通知管理"]] : []) : [["notifications","通知"]];
  const utilityLinks = tools.map(([item, label]) => {
    const Icon = item === "notifications" ? Bell : CircleUserRound;
    const unreadLabel = item === "notifications" && unread > 0 ? t(label === "通知管理" ? "通知管理，{count} 条未读" : "通知，{count} 条未读", { count: unread }) : undefined;
    return <Link key={item} href={hrefFor(item)} {...intentFor(item)} aria-label={unreadLabel || t(label)} title={t(label)} aria-current={resource === item ? "page" : undefined} className={`th-nav-item ${resource === item ? "bg-brand-soft font-semibold text-brand-emphasis" : "text-ink-secondary hover:bg-canvas"}`}><span className="relative inline-flex"><Icon size={17} aria-hidden="true" />{item === "notifications" && <UnreadBadge count={unread} />}</span><span className="th-side-label">{t(label)}</span></Link>;
  });
  if (session.kind === "customer") utilityLinks.push(<TelegramSupport key="support" sidebar/>);
  const openID = expanded === undefined || navigating ? (resource === "notifications" ? null : activeSection?.id) : expanded;
  const openSection = primarySections.find(section => section.id === openID && section.items.length > 1);
  const subnav = openSection && <nav aria-label={t("{value0}内导航",{value0:t(openSection.group)})} className="th-task-tabs">
    {openSection.items.map(([item,label])=><Link key={item} href={hrefFor(item)} {...intentFor(item)} aria-current={resource===item?"page":undefined}>{t(label)}</Link>)}
  </nav>;
  const navigation = (desktop:boolean) => primarySections.map(section => {
    const Icon = icons[section.id as keyof typeof icons] || SlidersHorizontal;
    const active = resource !== "notifications" && section.id === activeSection?.id;
    const [first,label] = section.items[0];
    const multiple = section.items.length > 1;
    const title = t(multiple || !workspace ? section.group : label);
    const open = section.id === openSection?.id;
    const content = <><Icon size={17} aria-hidden strokeWidth={1.8}/><span className="th-side-label">{title}</span></>;
    if (!multiple) return <Link key={section.id} href={hrefFor(first)} {...intentFor(first)} title={title}
      aria-label={title} aria-current={active ? "page" : undefined} className="th-nav-item">{content}</Link>;
    const Chevron = open ? ChevronDown : ChevronRight;
    return <div key={section.id}>
      <button type="button" title={title} aria-label={title} aria-expanded={open}
        data-active={active && (!open || collapsed && desktop)} aria-current={active ? "location" : undefined}
        className="th-nav-item w-full text-left" onClick={() => setExpanded(open ? null : section.id)}>
        {content}<Chevron aria-hidden className="th-side-label ml-auto size-3.5"/>
      </button>
      {open && (desktop ? !collapsed && !smallScreen : mobileOpen) && subnav}
    </div>;
  });
  return <div className="th-workspace" data-compact={collapsed||undefined}>
    <aside className="th-sidebar">
      <div className="th-side-intro">
        <div className="th-side-identity">
          <span aria-hidden>{workspace ? <Building2 size={16}/> : <CircleUserRound size={17}/>}</span>
          <div className="min-w-0">
            <p className="hidden text-[11px] text-ink-mute lg:block">{workspace ? t(kindNames[workspace.operator.kind]) : t("客户工作台")}</p>
            <p className="truncate text-[13px] font-semibold" title={displayName}>{displayName}</p>
          </div>
        </div>
        <button type="button" aria-label={mobileOpen ? t("收起工作台导航") : t("打开工作台导航")} aria-expanded={mobileOpen} aria-controls="mobile-workspace-nav"
          onClick={() => setMobileOpen(value => !value)} className="flex min-h-11 items-center gap-2 rounded-control px-3 text-sm lg:hidden">
          {mobileOpen ? <X size={18} /> : <Menu size={18} />}<span>{activeSection ? t(activeSection.group) : t("导航")}</span>
        </button>
        <button type="button" onClick={toggleSidebar} className="th-side-toggle" aria-expanded={!collapsed}
          title={t(collapsed?"展开侧边栏":"收起侧边栏")} aria-label={t(collapsed?"展开侧边栏":"收起侧边栏")}>
          {collapsed ? <PanelLeftOpen size={16}/> : <PanelLeftClose size={16}/>}
        </button>
      </div>
      {session.kind === "staff" && session.workspaces.length > 1 && <label className="th-side-switch mt-1 block px-2 text-xs text-ink-secondary lg:mt-4">{t("切换已授权经营空间")}<select aria-label={t("经营空间")} className="mt-2 min-h-10 w-full rounded-control border border-hairline bg-canvas-raised px-2 text-sm text-ink" value={operatorID} onChange={event => { if (!allowNavigation()) return; const target = session.workspaces.find(item => item.operator.id === event.target.value); if (target) navigate(operatorLanding(target)); }}>{session.workspaces.map(item => <option value={item.operator.id} key={item.operator.id}>{item.operator.name}</option>)}</select></label>}
      <nav aria-label={t("工作台")} className="sidebar-scroll mt-4 hidden min-h-0 flex-1 space-y-1 lg:block">{navigation(true)}</nav>
      <div id="mobile-workspace-nav" className={`${mobileOpen ? "block" : "hidden"} mt-4 lg:hidden`}><nav aria-label={t("移动工作台")} className="space-y-1">{navigation(false)}</nav>{utilityLinks.length > 0 && <nav aria-label={t("移动工作台工具")} className="mt-4 border-t border-hairline pt-3">{utilityLinks}</nav>}</div>
      {utilityLinks.length > 0 && <nav aria-label={t("工作台工具")} className="hidden shrink-0 space-y-1 border-t border-hairline pt-3 lg:block">{utilityLinks}</nav>}
    </aside>
    <div className="min-w-0">
      {(smallScreen ? !mobileOpen : collapsed) && subnav && <div className="th-content-tabs">{subnav}</div>}
      <main id="workspace-content" className="th-main" aria-busy={navigating || undefined}>
        {operatorID && <OperatorTransitionNotice operatorID={operatorID} />}
        {navigating && <div role="status" aria-label={t("正在加载")} className="h-1 w-full animate-pulse rounded-full bg-brand"/>}
        <div key={`${base}/${contentResource}`} className={navigating?"pointer-events-none opacity-50":undefined} inert={navigating||undefined} hidden={navigating&&!destination.startsWith(base+"/")&&destination!==base}>{children}</div>
      </main>
    </div>
  </div>;
}
