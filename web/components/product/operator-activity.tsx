"use client";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { newActionKey, request } from "@/lib/api-client";
import { localeNames, type Locale } from "@/lib/i18n";
import { CopyButton } from "./customer-ui";
import { OperatorPanel } from "./operator-resources";
import { Empty, ErrorPanel, Loading, Status, When, statusLabels } from "./shared";
import { methodTitle } from "./operation-permissions";
import type { OperationKey } from "./operation-keys";

export const ActivitySchema = z.object({
  id: z.string(),
  created_at: z.string(),
  source: z.enum(["staff", "credential", "tool"]),
  staff_id: z.string(),
  method: z.string(),
  request_id: z.string(),
  target: z.string().optional(),
  task_ref: z.string().optional(),
  result: z.string(),
  tool_id: z.string().optional(),
  command_id: z.string().optional(),
  summary: z.record(z.string(), z.unknown()),
});
export const ActivityPageSchema = z.object({ items: z.array(ActivitySchema), next_cursor: z.string().nullable() });
type Activity = z.infer<typeof ActivitySchema>;
const HandoverSchema = z.object({ email: z.string(), access_url: z.string(), initial_password: z.string().optional() });
function Handover({ path }: { path: string }) {
  const { t } = useI18n();
  const [data, setData] = useState<z.infer<typeof HandoverSchema>>();
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  return (
    <div className="my-3 space-y-2 rounded-control border border-hairline p-4 text-sm">
      <p>{t("仅签发人可领取一次。请在关闭前安全交付给受邀人员。")}</p>
      {failed ? (
        <p role="alert">{t("交付信息已领取或已失效。")}</p>
      ) : data ? (
        <>
          {[data.email, data.access_url, data.initial_password].map(
            (value) =>
              value && (
                <div key={value} className="flex items-center gap-2 break-all">
                  <code>{value}</code>
                  <CopyButton value={value} />
                </div>
              ),
          )}
        </>
      ) : (
        <Button
          disabled={busy}
          onClick={async () => {
            setBusy(true);
            try {
              setData(await request(path, HandoverSchema, { method: "POST", body: {}, actionKey: newActionKey() }));
            } catch {
              setFailed(true);
            } finally {
              setBusy(false);
            }
          }}
        >
          {t("领取交付信息")}
        </Button>
      )}
    </div>
  );
}
const labels = { staff: "人工", tool: "工具", credential: "运营 Key" };
const results = {
  applied: "已生效",
  accessed: "已读取",
  unchanged: "无需变更",
  unconfirmed: "结果待核实",
  queued: "排队中",
  scheduled: "已预约",
  verified: "验证通过",
  submitted: "任务已受理",
  failed: "失败",
  discovered: "已读取目录",
  empty: "目录为空",
  unauthorized: "供应商拒绝访问",
  unsupported: "不支持目录接口",
};

const probeFailures: Record<string, string> = {
  invalid_credential: "供应商密钥无效",
  permission_denied: "供应商拒绝访问",
  insufficient_credit: "供应商余额不足",
  invalid_model: "模型或接口不存在",
  invalid_request: "上游拒绝了请求参数",
  rate_limited: "触发上游限流",
  unsupported: "上游不支持该接口",
  voice_unavailable: "没有可用的音色",
  timeout: "上游请求超时",
  network_error: "无法连接供应商",
  upstream_error: "上游服务异常",
  http_error: "上游请求失败",
  invalid_response: "无法识别上游响应",
  directory_limit: "模型目录超出读取上限",
};
const requestScopes: Record<string, string> = {
  self: "本经营空间",
  platform: "全部经营空间",
  subject: "指定经营方",
};

const fields: Record<string, string> = {
  id: "原业务编号",
  before: "变更前",
  status: "状态",
  version: "版本",
  expected_version: "原版本",
  effective_at: "生效时间",
  error_code: "失败原因",
  http_status: "上游 HTTP 状态码",
  candidate_id: "候选模型 ID",
  operation: "调用能力",
  checked_at: "验证时间",
  discovery_status: "目录读取结果",
  request_scope: "调用明细范围",
  subject_id: "经营方编号",
  locale: "文件语言",
  count: "记录数",
  quantity: "发放数量",
  currency: "币种",
  amount: "金额",
  enabled: "启用",
  multiplier: "价格倍率",
  pool_count: "模型池数量",
  affected_operator_count: "涉及经营方数量",
  affected_operator_ids: "经营方编号",
  updated_locales: "已更新语言",
  skipped_locales: "已跳过语言",
  interval_hours: "同步间隔（小时）",
  plan_id: "预约编号",
  plan_ids: "预约编号",
  job_id: "任务编号",
  order_id: "订单编号",
  model_id: "模型 ID",
  pool_id: "模型池 ID",
  customer_id: "客户 ID",
  buyer_id: "采购方",
  connection_id: "供应商密钥",
  invoice_id: "发票编号",
  supply_id: "供货单号",
  group_id: "模型分组",
  handover_expires_at: "交付有效期至",
  role: "角色",
  member_status: "人员状态",
  feature: "业务",
  mode: "方式",
  delivery_mode: "交付方式",
  authorization_version: "授权版本",
  listing_version: "上架版本",
  export_id: "导出编号",
  access: "权限",
  previous_price_version: "原价格版本",
  price_version: "价格版本",
};
function Changes({ summary }: { summary: Activity["summary"] }) {
  const { t } = useI18n();
  const { methods, previous_methods, changes, impact, ...details } = summary;
  const previous = Array.isArray(previous_methods) ? previous_methods.map(String) : [];
  const next = Array.isArray(methods) ? methods.map(String) : [];
  const grants = [
    [t("新增权限"), next.filter((v) => !previous.includes(v))],
    [t("移除权限"), previous.filter((v) => !next.includes(v))],
  ] as const;
  const pairs = Object.entries({ ...details, ...asFields(changes), ...asFields(impact) }).filter(
    ([, value]) => value !== undefined && value !== null && value !== "" && (!Array.isArray(value) || value.length),
  );
  function display(field: string, value: unknown) {
    if (typeof value === "boolean") return t(value ? "是" : "否");
    if (field.endsWith("_at") && typeof value === "string") return <When value={value} seconds />;
    if (Array.isArray(value)) return value.join(" · ");
    if (field === "locale" && typeof value === "string") return localeNames[value as Locale] || value;
    if (field === "request_scope" && typeof value === "string") return t(requestScopes[value] || value);
    if (field === "error_code" && typeof value === "string" && probeFailures[value] && summary.connection_id)
      return <>{t(probeFailures[value])} <code>{value}</code></>;
    if (typeof value === "string" && ["status", "member_status", "before", "discovery_status"].includes(field))
      return t((results as Record<string, string>)[value] || statusLabels[value] || value);
    return String(value);
  }
  if (!pairs.length && !grants.some(([, items]) => items.length)) return null;
  return (
    <div className="space-y-4 border-t border-hairline pt-4 text-sm">
      <h3 className="font-semibold">{t("变更明细")}</h3>
      <dl className="space-y-2">
        {pairs.map(([k, v]) => (
          <div key={k} className="grid grid-cols-[minmax(5rem,32%)_1fr] gap-2">
            <dt className="text-ink-mute">{t(fields[k] || k)}</dt>
            <dd className="min-w-0 break-words [overflow-wrap:anywhere]">{display(k, v)}</dd>
          </div>
        ))}
      </dl>
      {grants.map(
        ([label, items]) =>
          items.length > 0 && (
            <details key={label}>
              <summary className="cursor-pointer">
                {label} · {items.length}
              </summary>
              <ul className="space-y-1 py-2 text-ink-secondary">
                {items.map((v) => (
                  <li className="break-words" key={v}>
                    {methodTitle(t, v)}
                  </li>
                ))}
              </ul>
            </details>
          ),
      )}
    </div>
  );
}
function asFields(value: unknown): Record<string, unknown> {
  return value && typeof value === "object" && !Array.isArray(value) ? (value as Record<string, unknown>) : {};
}

export function ActivityRows({ rows, tools = [], base }: { rows: Activity[]; tools?: OperationKey[]; base: string }) {
  const { t } = useI18n();
  const [active, setActive] = useState<Activity>();
  const tool = (id?: string) => tools.find((k) => k.id === id)?.name || id;
  if (!rows.length) return <Empty />;
  return (
    <>
      <div className="divide-y divide-hairline">
        {rows.map((row) => (
          <button
            type="button"
            onClick={() => setActive(row)}
            key={row.id}
            className="flex w-full flex-wrap items-center justify-between gap-3 rounded-control px-2 py-3 text-left text-sm hover:bg-canvas"
          >
            <div className="min-w-0 flex-1 basis-56">
              <p className="break-all font-medium">{methodTitle(t, row.method)}</p>
              <p className="mt-1 break-all text-xs text-ink-mute">
                <When value={row.created_at} seconds /> · {t(labels[row.source])} {tool(row.tool_id)} {row.task_ref}
              </p>
            </div>
            <Status value={row.result} labels={results} />
          </button>
        ))}
      </div>
      {active && (
        <OperatorPanel
          open
          title={methodTitle(t, active.method)}
          description={active.method}
          close={() => setActive(undefined)}
        >
          <Status value={active.result} labels={results} />
          {typeof active.summary.handover_expires_at === "string" &&
            Date.parse(active.summary.handover_expires_at) > Date.now() && (
              <Handover key={active.id} path={base + "/operator-activity/" + active.id + "/delivery"} />
            )}
          <dl className="my-5 space-y-3 text-sm">
            <div>
              {t("时间")} · <When value={active.created_at} seconds />
            </div>
            {[
              ["操作编号", active.id],
              ["请求编号", active.request_id],
              ["幂等编号", active.command_id],
              ["任务标记", active.task_ref],
              ["操作人 ID", active.staff_id],
              ["工具", tool(active.tool_id)],
              ["目标", active.target],
            ].map(
              ([label, value]) =>
                value && (
                  <div key={label}>
                    <dt className="text-ink-mute">{t(label!)}</dt>
                    <dd className="flex items-center gap-2">
                      <code className="break-all">{value}</code>
                      <CopyButton value={value} />
                    </dd>
                  </div>
                ),
            )}
          </dl>
          <Changes summary={active.summary} />
        </OperatorPanel>
      )}
    </>
  );
}

export function ActivityLog({ base, tools }: { base: string; tools: OperationKey[] }) {
  const { t } = useI18n();
  const [search, setSearch] = useState("");
  const [cursors, setCursors] = useState<string[]>([]);
  const args = new URLSearchParams(search);
  if (cursors.length) args.set("cursor", cursors.at(-1)!);
  const path = base + "/operator-activity?" + args.toString();
  const data = useQuery({
    queryKey: ["operator-activity", path],
    queryFn: ({ signal }) => request(path, ActivityPageSchema, { signal }),
  });
  return (
    <>
      <form
        className="mb-3 flex flex-wrap items-end gap-2 text-sm"
        onSubmit={(e) => {
          e.preventDefault();
          const params = new URLSearchParams();
          for (const [k, v] of new FormData(e.currentTarget)) {
            if (v) params.set(k, k === "from" || k === "to" ? new Date(String(v)).toISOString() : String(v).trim());
          }
          if (!cursors.length && params.toString() === search) void data.refetch();
          setCursors([]);
          setSearch(params.toString());
        }}
      >
        <label>
          {t("来源")}
          <select
            name="source"
            className="mt-1 block h-11 rounded-control border border-hairline bg-canvas-raised px-2"
          >
            <option value="">{t("全部")}</option>
            {Object.entries(labels).map(([k, v]) => (
              <option key={k} value={k}>
                {t(v)}
              </option>
            ))}
          </select>
        </label>
        <label>
          {t("工具")}
          <select
            name="tool_id"
            className="mt-1 block h-11 max-w-56 rounded-control border border-hairline bg-canvas-raised px-2"
          >
            <option value="">{t("全部")}</option>
            {tools.map((k) => (
              <option key={k.id} value={k.id}>
                {k.name} · {k.hint}
              </option>
            ))}
          </select>
        </label>
        {[
          ["from", "开始时间"],
          ["to", "结束时间（不含）"],
          ["staff_id", "操作人 ID"],
          ["request_id", "请求编号"],
          ["task_ref", "任务标记"],
          ["target", "目标"],
          ["method", "操作"],
          ["result", "结果"],
        ].map(([k, label]) => (
          <label key={k} className="min-w-0 max-w-full flex-1 basis-40">
            {t(label)}
            <Input className="mt-1" name={k} type={k === "from" || k === "to" ? "datetime-local" : "text"} />
          </label>
        ))}
        <Button type="submit">{t("查询")}</Button>
      </form>
      {data.isError ? (
        <ErrorPanel error={data.error} retry={() => void data.refetch()} />
      ) : data.data ? (
        <ActivityRows base={base} key={path} rows={data.data.items} tools={tools} />
      ) : (
        <Loading />
      )}
      <div className="mt-4 flex justify-end gap-2">
        {cursors.length > 0 && (
          <Button variant="outline" onClick={() => setCursors(cursors.slice(0, -1))}>
            {t("上一页")}
          </Button>
        )}
        {data.data?.next_cursor && (
          <Button variant="outline" onClick={() => setCursors([...cursors, data.data!.next_cursor!])}>
            {t("下一页")}
          </Button>
        )}
      </div>
    </>
  );
}
