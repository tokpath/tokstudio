import { operatorResourcePath } from "@/lib/navigation";
import type { ReportRange } from "./report-period";

export const requestStatuses = ["accepted", "executing", "submitted", "awaiting_usage", "completed", "failed", "free", "cancelled", "metering_exception", "estimated_usage", "usage_unavailable"];

export function isAuditList(resource: string) {
  return resource === "requests" || resource === "supplier-costs";
}

export function auditListHref(operatorID: string, resource: "requests" | "supplier-costs", range: ReportRange, filters: Record<string, string>) {
  return operatorResourcePath(operatorID, resource) + "?" + new URLSearchParams({ ...range, ...filters });
}
