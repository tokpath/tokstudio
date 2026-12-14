import { z } from "zod";
import { APIErrorSchema } from "./contracts";
import { getClientLocale } from "./i18n";

export class APIError extends Error {
  constructor(public code: string, message: string, public requestId: string, public retryable: boolean, public nextAction?: string, public status?: number, public retryAfterAt?: number, public keyID?: string, public modelID?: string, public buyerID?: string, public poolID?: string) { super(message); this.name = "APIError"; }
}

let csrfToken: string | undefined;
export function setCSRFToken(token?: string) { csrfToken = token; }
export function newActionKey() { return crypto.randomUUID(); }
let recheckSession: (() => void) | undefined;
export function onBrowserSessionFailure(callback: () => void) {
  recheckSession = callback;
  return () => { if (recheckSession === callback) recheckSession = undefined; };
}
function reportSessionFailure(path: string, status: number, code?: string) {
  if (code === "csrf_required" || (status === 403 && path.startsWith("/api/v1/operators/")) || (status === 401 && (code === "session_expired" || code === "unauthenticated" ||
    /^\/api\/v1\/(me\/|operators\/)/.test(path)))) recheckSession?.();
}

const requestTimeoutMs = 12_000;
// Ordinary commands stay short so a dead connection is not left ambiguous.
// A file upload includes the transfer and the private-storage write after it.
const uploadTimeoutMs = 180_000;

// An idle tab often keeps a connection the proxy has already closed. The next
// click then waits until the browser gives up. A short timeout drops that
// attempt; a read is tried once more on a new connection.
export function warmConnection() {
  const ping = () => {
    const signal = typeof AbortSignal.timeout === "function" ? AbortSignal.timeout(8_000) : undefined;
    return fetch("/api/healthz", { cache: "no-store", credentials: "same-origin", signal }).catch(() => undefined);
  };
  void ping().then(() => ping());
}

async function readResponse<Output>(response: Response, schema: z.ZodType<Output>, path: string): Promise<Output> {
  let body: unknown;
  try { body = await response.json(); }
  catch {
    reportSessionFailure(path, response.status);
    throw new APIError("invalid_response", "服务返回了无法识别的结果，请稍后查询操作状态。", response.headers.get("X-Request-ID") || "", true, undefined, response.status);
  }
  if (!response.ok) {
    const parsed = APIErrorSchema.safeParse(body);
    if (parsed.success) {
      const e = parsed.data.error;
      reportSessionFailure(path, response.status, e.code);
      const retryAfter = response.headers.get("Retry-After");
      const seconds = retryAfter && /^\d+$/.test(retryAfter) ? Number(retryAfter) : NaN;
      const retryAfterAt = Number.isSafeInteger(seconds) ? Date.now() + seconds * 1000 : undefined;
      throw new APIError(e.code, e.message, e.request_id, e.retryable, e.next_action, response.status, retryAfterAt, e.key_id, e.model_id, e.buyer_id, e.pool_id);
    }
    reportSessionFailure(path, response.status);
    throw new APIError("service_error", response.status === 401 ? "请先登录。" : "服务暂时无法完成操作，请稍后重试。", response.headers.get("X-Request-ID") || "", response.status >= 500, undefined, response.status);
  }
  const result = schema.safeParse(body);
  if (!result.success) throw new APIError("contract_mismatch", "服务数据格式与当前页面不一致，请联系经营方核实。", response.headers.get("X-Request-ID") || "", false);
  return result.data;
}

export async function downloadCSV(path: string, filename: string) {
  if (!path.startsWith("/api/v1/")) throw new Error("Business API path must start with /api/v1/");
  const response = await fetch(path, { credentials: "same-origin", cache: "no-store", headers: { Accept: "text/csv", "Accept-Language": getClientLocale() }, signal: AbortSignal.timeout(requestTimeoutMs) });
  if (!response.ok) await readResponse(response, z.unknown(), path);
  const url = URL.createObjectURL(await response.blob());
  const link = document.createElement("a");
  link.href = url;
  link.download = filename;
  document.body.append(link);
  link.click();
  link.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function uploadWithProgress<Output>(path: string, schema: z.ZodType<Output>, options: { method?: "GET" | "POST" | "PATCH" | "DELETE"; body?: unknown; actionKey?: string; onUploadProgress?: (loaded: number, total: number) => void }): Promise<Output> {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    xhr.open(options.method || "POST", path);
    xhr.withCredentials = true;
    xhr.setRequestHeader("Accept", "application/json");
    xhr.setRequestHeader("Accept-Language", getClientLocale());
    xhr.setRequestHeader("Idempotency-Key", options.actionKey || "");
    if (csrfToken) xhr.setRequestHeader("X-CSRF-Token", csrfToken);
    xhr.timeout = uploadTimeoutMs;
    xhr.upload.onprogress = event => options.onUploadProgress?.(event.loaded, event.lengthComputable ? event.total : 0);
    const fail = () => reject(new APIError("network_unknown", "连接中断，操作结果尚未核实。请沿用本次操作重试或查询记录。", "", true));
    xhr.onerror = fail;
    xhr.ontimeout = fail;
    xhr.onload = () => {
      const headers = new Headers();
      const requestId = xhr.getResponseHeader("X-Request-ID");
      if (requestId) headers.set("X-Request-ID", requestId);
      readResponse(new Response(xhr.responseText, { status: xhr.status, headers }), schema, path).then(resolve, reject);
    };
    xhr.send(options.body as XMLHttpRequestBodyInit);
  });
}

export async function request<Output>(path: string, schema: z.ZodType<Output>, options: { method?: "GET" | "POST" | "PATCH" | "DELETE"; body?: unknown; actionKey?: string; signal?: AbortSignal; timeoutMs?: number; onUploadProgress?: (loaded: number, total: number) => void } = {}): Promise<Output> {
  const method = options.method || "GET";
  if (!path.startsWith("/api/v1/")) throw new Error("Business API path must start with /api/v1/");
  const headers = new Headers({ Accept: "application/json", "Accept-Language": getClientLocale() });
  const multipart = options.body instanceof FormData;
  if (options.body !== undefined && !multipart) headers.set("Content-Type", "application/json");
  if (method !== "GET") {
    if (!options.actionKey) throw new Error("Writing a business action requires its stable idempotency key");
    headers.set("Idempotency-Key", options.actionKey);
    if (csrfToken) headers.set("X-CSRF-Token", csrfToken);
  }
  if (multipart && options.onUploadProgress) return uploadWithProgress(path, schema, options);
  const attempts = method === "GET" ? 2 : 1;
  const timeout = options.timeoutMs ?? (multipart ? uploadTimeoutMs : /\/domains\/[^/]+\/verify$/.test(path) ? 60_000 : requestTimeoutMs);
  let lastError: unknown;
  for (let attempt = 0; attempt < attempts; attempt++) {
    const controller = new AbortController();
    let timedOut = false;
    const timer = setTimeout(() => { timedOut = true; controller.abort(); }, timeout);
    const stop = () => controller.abort();
    options.signal?.addEventListener("abort", stop);
    try {
      if (options.signal?.aborted) throw new DOMException("The operation was aborted.", "AbortError");
      const response = await fetch(path, { method, credentials: "include", cache: "no-store", headers, body: options.body !== undefined ? (multipart ? options.body as FormData : JSON.stringify(options.body)) : undefined, signal: controller.signal });
      return await readResponse(response, schema, path);
    } catch (error) {
      if (options.signal?.aborted) throw error;
      lastError = timedOut || !(error instanceof APIError) ? new APIError("network_unknown", "连接中断，操作结果尚未核实。请沿用本次操作重试或查询记录。", "", true) : error;
      if (error instanceof APIError) throw error;
    } finally {
      clearTimeout(timer);
      options.signal?.removeEventListener("abort", stop);
    }
  }
  throw lastError;
}
