export const requestStatuses = ["accepted", "executing", "submitted", "awaiting_usage", "completed", "failed", "billed_failure", "partial_usage", "free", "cancelled", "metering_exception", "estimated_usage", "usage_unavailable"];

export function isAuditList(resource: string) {
  return resource === "requests" || resource === "supplier-costs";
}
