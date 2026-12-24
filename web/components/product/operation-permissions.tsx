"use client";
import { useState } from "react";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import type { Translator } from "@/lib/i18n";
import type { Method } from "./operation-keys";

const subjects: Record<string, string> = {
  system: "系统",
  overview: "工作台",
  reference: "关联资料",
  audit: "操作记录",
  source: "外部数据同步",
  directory: "原厂目录",
  supplier: "供应商密钥",
  supplierModel: "供应商模型",
  group: "模型分组",
  pool: "模型池",
  model: "公开模型",
  route: "路由配置",
  price: "模型与定价",
  request: "请求调用",
  job: "后台任务异常",
  customer: "客户服务",
  gift: "赠送与补偿",
  partnerKey: "经营方管理 Key",
  order: "客户订单",
  receipt: "收款记录",
  inventory: "库存与采购",
  supply: "供货",
  sales: "销售设置",
  payout: "提现",
  invoice: "发票",
  purchaseInvoice: "我方收票",
  invoiceFile: "发票文件",
  evidence: "收款凭证",
  ledger: "资产与账本",
  history: "历史记录",
  promotion: "邀请与分佣",
  campaign: "推广活动",
  commission: "佣金明细",
  report: "经营报表",
  supplierCost: "供应商成本",
  export: "数据导出",
  operator: "下属经营方",
  staff: "人员与权限",
  business: "营业设置",
  appearance: "品牌外观",
  domain: "品牌域名",
  contract: "合作合同",
  exit: "停业",
  takeover: "接管",
  restriction: "业务限制",
  notice: "通知管理",
  mail: "邮件服务",
};
const verbs: Record<string, string> = {
  info: "当前身份",
  methods: "可用方法",
  describe: "参数说明",
  get: "查看详情",
  list: "查看列表",
  sync: "立即同步",
  setInterval: "设置同步间隔",
  create: "创建",
  update: "编辑",
  discover: "读取供应商目录",
  verify: "验证",
  previewDelete: "预览删除影响",
  delete: "删除",
  save: "保存",
  batchSave: "批量保存",
  rename: "重命名",
  updateNames: "多语言名称",
  batchUpdateNames: "批量更新名称",
  copy: "复制",
  updateDescriptions: "多语言简介",
  updateContent: "多语言名称与简介",
  batchUpdateContent: "批量更新名称与简介",
  supplierQuality: "供应商质量",
  batchUpdateDescriptions: "批量更新简介",
  batchCreate: "批量创建",
  setEnabled: "启用或停用",
  archive: "归档",
  restore: "恢复",
  check: "检查配置",
  setPoolMultiplier: "整池倍率",
  setModel: "单独定价",
  followPool: "恢复跟随",
  setAuthorization: "授权或撤销",
  batchSetAuthorization: "批量授权或撤销",
  setListing: "上架或下架",
  batchSetListing: "批量上架或下架",
  correctCharge: "费用冲正",
  redrive: "重新处理",
  invitation: "邀请信息",
  issue: "发放",
  rotate: "轮换",
  revoke: "撤销",
  register: "登记",
  exceptions: "异常收款",
  supplement: "补交付",
  resolve: "结案",
  incoming: "查看采购",
  proof: "下载凭证",
  reverse: "冲正",
  quote: "试算",
  destination: "查看收款资料",
  decide: "支付或拒绝",
  setInstructions: "设置开票说明",
  reject: "拒绝",
  void: "作废",
  request: "申请",
  requestReplacement: "申请重开",
  upload: "上传",
  download: "下载",
  accounts: "账户",
  journals: "流水",
  getPolicy: "查看规则",
  setPolicy: "设置规则",
  grantKOL: "授予 KOL 资格",
  setStatus: "调整状态",
  summary: "汇总",
  financial: "经营报表",
  preview: "预览",
  inviteOwner: "开通首位负责人",
  invite: "邀请",
  setMembership: "调整人员权限",
  set: "设置",
  uploadLogo: "上传 Logo",
  downloadLogo: "下载 Logo",
  enable: "启用",
  disable: "停用",
  notify: "告知",
  begin: "开始",
  refresh: "刷新",
  execute: "执行",
  cancel: "取消",
  unreadCount: "未读数量",
  read: "标为已读",
  readAll: "全部已读",
  announce: "发布通知",
  configure: "配置",
  test: "发送测试邮件",
};
const exceptions: Record<string, string> = {
  "invoice.issue": "开票",
  "supplier.verify": "付费验证",
  "partnerKey.create": "签发管理 Key",
  "credential.create": "创建",
  "credential.edit": "编辑",
  "credential.disable": "停用",
  "credential.enable": "启用",
  "credential.rotate": "轮换",
  "credential.revoke": "撤销",
};
const methodNotes: Record<string, string> = {
  "supplier.discover": "读取可见目录，推理能力需单独验证。",
  "supplier.verify": "会发起真实请求。视频任务受理后仍需确认结果。",
  "request.list": "平台技术人员同时获授导出权限时，可导出全部经营空间的调用明细。",
  "request.correctCharge": "仅能冲正本经营空间的调用。",
  "export.create": "文件语言在创建时确定。跨空间调用明细另需 request.list。",
};
export function methodTitle(t: Translator, name: string) {
  const [subject, verb] = name.split(".");
  const label = subject === "credential" ? "平台运营 API" : subjects[subject];
  return label ? t(label) + " · " + t(exceptions[name] || verbs[verb] || verb) : name;
}
const groups = [
  "工具与查询",
  "多语言文案",
  "模型运营",
  "收款与资产",
  "人员与权限",
  "凭据与敏感资料",
  "外部操作",
  "删除",
  "其他业务",
];
function category(item: Method) {
  const { method, mode } = item;
  if (mode === "download" || mode === "sensitive" || method.startsWith("partnerKey.")) return 5;
  if (mode === "read" || mode === "quote") return 0;
  if (method.endsWith(".delete")) return 7;
  if (item.external || mode === "upload") return 6;
  if (/^staff[.]|^operator[.]|^takeover[.]/.test(method)) return 4;
  if (/^supplier[.]|^mail[.]/.test(method)) return 5;
  if (/Names$|Descriptions$|Content$/.test(method)) return 1;
  if (/^(group|pool|model|supplierModel|price|source|route)[.]/.test(method)) return 2;
  if (/^(request|gift|receipt|supply|sales|payout|invoice|purchaseInvoice|promotion|supplierCost)[.]/.test(method))
    return 3;
  return 8;
}

export function Permissions({
  methods,
  value,
  change,
  disabled,
}: {
  methods: Method[];
  value: string[];
  change: (next: string[]) => void;
  disabled: boolean;
}) {
  const { t } = useI18n();
  const [search, setSearch] = useState("");
  const query = search.trim().toLocaleLowerCase();
  const toggle = (names: string[], on: boolean) =>
    change(on ? [...new Set([...value, ...names])] : value.filter((name) => !names.includes(name)));
  const presets = [
    ["只读查询", methods.filter((m) => category(m) === 0)],
    ["多语言文案", methods.filter((m) => category(m) === 1 || /^(group|pool)[.](get|list)$/.test(m.method))],
    [
      "模型运营",
      methods.filter(
        (m) =>
          category(m) === 2 ||
          (m.mode === "read" &&
            /^(group|pool|model|supplier|supplierModel|directory|source|route|price)[.]/.test(m.method)),
      ),
    ],
  ] as const;
  return (
    <fieldset className="space-y-3" disabled={disabled}>
      <legend className="mb-2 font-semibold">
        {t("允许的操作")} · {value.length} / {methods.length}
      </legend>
      <div className="flex flex-wrap gap-2">
        {presets.map(
          ([title, items]) =>
            items.length > 0 && (
              <Button
                variant="outline"
                type="button"
                size="sm"
                key={title}
                onClick={() =>
                  toggle(
                    [...items, ...methods.filter((m) => m.method.startsWith("system."))].map((m) => m.method),
                    true,
                  )
                }
              >
                + {t(title)}
              </Button>
            ),
        )}
        <Button type="button" size="sm" variant="ghost" onClick={() => change([])}>
          {t("清除")}
        </Button>
      </div>
      <Input
        aria-label={t("搜索操作")}
        placeholder={t("搜索操作")}
        value={search}
        onChange={(e) => setSearch(e.target.value)}
      />
      {groups.map((group, i) => {
        const visible = methods.filter(
          (m) => category(m) === i && (m.method + " " + methodTitle(t, m.method)).toLocaleLowerCase().includes(query),
        );
        if (!visible.length) return null;
        const total = visible.filter((m) => value.includes(m.method)).length;
        return (
          <details
            key={group + String(!!query)}
            open={query ? true : undefined}
            className="rounded-control border border-hairline"
          >
            <summary className="cursor-pointer px-3 py-3 text-sm font-medium">
              {t(group)}{" "}
              <span className="ml-2 text-ink-mute">
                {total} / {visible.length}
              </span>
            </summary>
            <div className="divide-y divide-hairline border-t border-hairline">
              <label className="flex items-center gap-2 bg-canvas px-3 py-2 text-sm">
                <input
                  type="checkbox"
                  checked={total === visible.length}
                  onChange={(e) =>
                    toggle(
                      visible.map((m) => m.method),
                      e.target.checked,
                    )
                  }
                />
                {t("选择本组显示项")}
              </label>
              {visible.map((m) => (
                <label
                  className="flex cursor-pointer items-start gap-2.5 px-3 py-2 text-sm hover:bg-canvas"
                  key={m.method}
                >
                  <input
                    className="mt-1"
                    type="checkbox"
                    checked={value.includes(m.method)}
                    onChange={(e) => toggle([m.method], e.target.checked)}
                  />
                  <span className="min-w-0 flex-1">
                    {methodTitle(t, m.method)}
                    <code className="mt-0.5 block break-all text-xs text-ink-mute">{m.method}</code>
                    {methodNotes[m.method] && (
                      <span className="mt-1 block text-xs text-ink-secondary">{t(methodNotes[m.method])}</span>
                    )}
                  </span>
                  {m.paid ? (
                    <span className="text-xs text-hold">{t("可能扣费")}</span>
                  ) : m.external ? (
                    <span className="text-xs text-hold">{t("外部操作")}</span>
                  ) : m.dry_run ? (
                    <span className="text-xs text-ink-mute">{t("可预览")}</span>
                  ) : null}
                </label>
              ))}
            </div>
          </details>
        );
      })}
    </fieldset>
  );
}
