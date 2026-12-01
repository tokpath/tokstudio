export const pendingRequestStatuses = ["accepted", "executing", "submitted", "awaiting_usage", "cancellation_requested"];

const reasonLabels: Record<string, string> = {
  route_capacity_or_health_unavailable: "模型暂时不可用，请稍后重试。",
  upstream_authentication_failed: "模型暂时不可用，请稍后重试。",
  subscription_reauth_required: "模型暂时不可用，请稍后重试。",
  subscription_auth_unavailable: "模型暂时不可用，请稍后重试。",
  request_not_dispatched: "本次请求未发送至模型。",
  request_cancelled: "本次请求已取消。",
  request_cancelled_before_dispatch: "本次请求在发送至模型前已取消。",
  rate_limited: "模型服务当前请求过多，请稍后重试。",
  upstream_error: "模型服务未返回可确认的结果。",
  model_execution_failed: "模型服务未返回可确认的结果。",
  route_contract_violation: "模型服务未返回可确认的结果。",
  input_quantity_unavailable: "无法核实本次请求的输入用量。",
  unsupported_capability: "模型当前不支持所选能力。",
  invalid_model_request: "模型未能处理本次输入，请检查输入内容。",
  upstream_timeout: "模型服务响应超时。",
  upstream_outcome_pending: "模型请求结果仍待核实。",
  usage_unavailable: "本次实际用量待核实。",
  usage_unverified_before_deadline: "未能核实本次实际用量，请以账单记录为准。",
  usage_bound_exceeded: "本次用量超出已确认的计量范围。",
  temporary_result_storage_unavailable: "结果暂存服务不可用，请在用量账单查看本次费用。",
};

export function customerRequestReason(reason?: string, status?: string) {
  if (!reason) return "";
  if (reason === "usage_unverified_before_deadline" && status === "free") return "在核实期限内未确认用量。本次未扣费，预占已释放。";
  return Object.hasOwn(reasonLabels, reason) ? reasonLabels[reason] : "请在用量账单查看本次请求的状态及费用。";
}

export function customerRequestResultURL(id: string, resultURL?: string | null) {
  return resultURL === `/api/v1/me/requests/${encodeURIComponent(id)}/result` ? resultURL : undefined;
}
