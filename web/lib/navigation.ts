type NavigationItem = readonly [resource: string, label: string];
type NavigationSection = { id: string; group: string; items: readonly NavigationItem[] };

export const customerSections: readonly NavigationSection[] = [
  { id: "overview", group: "概览", items: [["", "概览"]] },
  { id: "keys", group: "API Key", items: [["keys", "API Key"]] },
  { id: "models", group: "模型服务", items: [["models", "模型广场"], ["playground", "在线体验"], ["requests", "使用记录"]] },
  { id: "funds", group: "资产", items: [["buy", "购买 ATG"], ["orders", "购买记录"], ["credit-sources", "余额明细"], ["invoices", "开票与凭证"]] },
  { id: "promotion", group: "推广", items: [["referrals", "邀请与资格"], ["activities", "我的推广活动"], ["commissions", "佣金明细"], ["withdrawals", "佣金提现"]] },
  { id: "account", group: "个人设置", items: [["account", "账号与安全"], ["notifications", "通知"]] },
];
export const operatorNav: readonly NavigationSection[] = [
  { id: "overview", group: "工作台", items: [["overview", "工作台"]] },
  { id: "models", group: "模型", items: [["pricing", "模型与定价"], ["catalog", "公开模型"], ["providers", "模型供应商"], ["routes", "路由配置"], ["supplier-quality", "供应商质量"], ["bifrost", "外部数据同步"], ["requests", "请求调用"], ["jobs", "后台任务异常"]] },
  { id: "customers", group: "客户", items: [["customers", "客户服务"], ["gifts", "赠送与补偿"], ["partner-keys", "经营方管理 Key"]] },
  { id: "inventory", group: "库存与收款", items: [["orders", "订单与收款"], ["payments", "异常收款"], ["procurement", "库存与采购"], ["supplies", "登记供货"], ["sales", "销售设置"], ["withdrawals", "佣金提现"], ["invoices", "票据办理"], ["ledger", "资产与账本"]] },
  { id: "marketing", group: "推广", items: [["marketing", "邀请与分佣"], ["commissions", "佣金明细"], ["activities", "推广活动"]] },
  { id: "reports", group: "经营分析", items: [["reports", "经营报表"], ["calls", "调用记录"], ["supplier-costs", "供应商成本"], ["exports", "数据导出"]] },
  { id: "settings", group: "组织与设置", items: [["operators", "下属经营方"], ["staff", "人员与权限"], ["operation-keys", "平台运营 API"], ["business-status", "营业设置"], ["branding", "品牌外观"], ["channel-themes", "渠道外观"], ["domains", "品牌域名"], ["contracts", "合作合同"], ["takeovers", "停业与接管"], ["restrictions", "业务限制"], ["notifications", "通知管理"], ["mail", "邮件服务"]] },
];
export const operatorSections = operatorNav;
const platformOnly = new Set(["catalog", "providers", "routes", "supplier-quality", "requests", "jobs", "bifrost", "supplier-costs"]);
const retailOnly = new Set(["customers", "procurement", "procurement-invoices", "sales", "orders", "payments", "withdrawals", "marketing", "commissions", "activities", "gifts", "calls"]);
const parentOnly = new Set(["operators", "branding", "domains", "mail", "supplies"]);
const scopeFor: Record<string,string> = { sales:"payments", supplies:"payments", activities:"marketing", "supplier-quality":"providers" };
const resources = new Set([...operatorNav.flatMap(section=>section.items.map(item=>item[0])), "procurement-invoices"]);
type Workspace = { operator: { kind: string; partner_api?:boolean; operation_api?:boolean }; permissions: readonly string[] };
export function staffNotificationPath(workspaces: readonly (Workspace & { operator: { id: string } })[], pathname: string, activeOperatorID?: string): string | undefined {
  const current = workspaces.find(item => pathname === `/manage/${item.operator.id}` || pathname.startsWith(`/manage/${item.operator.id}/`));
  const candidates = current ? [current] : [workspaces.find(item => item.operator.id === activeOperatorID), ...workspaces];
  const workspace = candidates.find(item => item && canReadResource(item, "notifications"));
  return workspace ? `/manage/${encodeURIComponent(workspace.operator.id)}/notifications` : undefined;
}
export function canReadResource(workspace: Workspace | undefined, resource: string): boolean {
  const base = resource.split("/")[0];
  if (!workspace || !resources.has(base)) return false;
  if (base === "calls") return workspace.operator.kind !== "platform" && ["*", "calls.read", "customers.read", "payments.manage"].some(p => workspace.permissions.includes(p));
  if (base === "operation-keys") return !!workspace.operator.operation_api && workspace.permissions.includes("*");
  if (base === "partner-keys") return !!workspace.operator.partner_api && workspace.permissions.includes("*");
  if (retailOnly.has(base) && workspace.operator.kind === "platform") return false;
  if (base === "channel-themes" && workspace.operator.kind !== "channel") return false;
  if (platformOnly.has(base) && workspace.operator.kind !== "platform") return false;
  if (parentOnly.has(base) && workspace.operator.kind === "channel") return false;
  return workspace.permissions.includes("*") || workspace.permissions.includes(`${scopeFor[base] || base}.read`);
}
export function canUseInvoiceWorkspace(workspace: Workspace | undefined): boolean {
 return canReadResource(workspace, "invoices") || canReadResource(workspace, "procurement-invoices");
}
export function visibleOperatorSections(workspace: Workspace): NavigationSection[] {
  return operatorNav.map(section => ({ ...section, items: section.items.filter(([resource]) => canReadResource(workspace, resource) || resource === "invoices" && canUseInvoiceWorkspace(workspace)) })).filter(section => section.items.length > 0);
}
export function operatorResourcePath(operatorID: string, resource: string): string {
  return `/manage/${encodeURIComponent(operatorID)}/${resource === "exits" ? "takeovers" : resource === "procurement-invoices" ? "invoices?section=received" : resource}`;
}
export function operatorLanding(workspace: Workspace & { operator: { id: string; kind: string } }): string {
  const first = visibleOperatorSections(workspace)[0]?.items[0]?.[0];
  return `/manage/${encodeURIComponent(workspace.operator.id)}/${first || "overview"}`;
}
export function sectionForResource(sections: readonly NavigationSection[], resource: string): NavigationSection | undefined {
  const base = resource === "exits" ? "takeovers" : resource === "procurement-invoices" ? "invoices" : resource.split("/")[0];
  return sections.find(section => section.items.some(([item]) => item === base));
}
export function resourceLabel(resource: string): string {
  if (resource === "procurement-invoices") return "我方收票";
  const base = resource.split("/")[0];
  for (const section of operatorNav) for (const [key, label] of section.items) if (key === base) return label;
  for (const section of customerSections) for (const [key, label] of section.items) if (key === base) return label;
  return base;
}
