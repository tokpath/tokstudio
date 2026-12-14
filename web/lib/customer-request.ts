export const pendingRequestStatuses = ["accepted", "executing", "submitted", "awaiting_usage"];

const reasonLabels: Record<string, string> = {
  route_capacity_or_health_unavailable: "模型暂时不可用，请稍后重试。",
  upstream_authentication_failed: "模型暂时不可用，请稍后重试。",
  request_not_dispatched: "本次请求未发送至模型。",
  request_cancelled: "本次请求已取消。",
  request_cancelled_before_dispatch: "本次请求在发送至模型前已取消。",
  rate_limited: "模型服务当前请求过多，请稍后重试。",
  upstream_error: "模型服务未返回有效结果。请稍后重试或切换模型。",
  model_execution_failed: "模型服务未返回有效结果。请稍后重试或切换模型。",
  route_contract_violation: "模型服务未返回有效结果。请稍后重试或切换模型。",
  input_quantity_unavailable: "无法核实本次请求的输入用量。",
  unsupported_capability: "模型当前不支持所选能力。",
  invalid_model_request: "模型未能处理本次输入，请检查输入内容。",
  upstream_timeout: "模型响应超时。请先在「使用记录」核对本次费用，再决定是否重试。",
  upstream_outcome_pending: "模型请求结果仍待核实。",
  usage_unavailable: "未取得可靠用量，本次未扣费，预占已释放。",
  estimated_usage:"服务商未提供完整用量，按可核实的输入和输出估算扣费。",
  usage_unverified_before_deadline: "未能核实本次实际用量，请以账单记录为准。",
  usage_bound_exceeded: "本次用量超出已确认的计量范围。",
  temporary_result_storage_unavailable: "暂时无法保存结果。请在「使用记录」查看本次费用。",
};

export function customerRequestReason(reason?: string, status?: string) {
  if (!reason) return status === "failed" ? reasonLabels.model_execution_failed : "";
  if (reason === "usage_unverified_before_deadline" && status === "free") return "在核实期限内未确认用量。本次未扣费，预占已释放。";
  return Object.hasOwn(reasonLabels, reason) ? reasonLabels[reason] : "请在「使用记录」查看本次请求的状态及费用。";
}

export function customerRequestResultURL(id: string, resultURL?: string | null) {
  return resultURL === `/api/v1/me/requests/${encodeURIComponent(id)}/result` ? resultURL : undefined;
}
