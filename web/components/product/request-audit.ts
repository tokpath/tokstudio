import { operatorResourcePath } from "@/lib/navigation";
import type { ReportRange } from "./report-period";

export const requestStatuses = ["accepted", "executing", "submitted", "awaiting_usage", "completed", "failed", "free", "cancelled"];

export const supplierEvidenceLabels: Record<string, string> = {
  missing_evidence: "缺少金额证据",
  reference_only: "仅有参考金额",
  reported: "供应商已报告",
  has_reference: "有参考金额",
  awaiting_evidence: "等待上游结果",
  not_dispatched: "未派发",
  subscription: "订阅账单计费",
};

export function isAuditList(resource: string) {
  return resource === "requests" || resource === "supplier-costs";
}

export function auditListHref(operatorID: string, resource: "requests" | "supplier-costs", range: ReportRange, filters: Record<string, string>) {
  return operatorResourcePath(operatorID, resource) + "?" + new URLSearchParams({ ...range, ...filters });
}
