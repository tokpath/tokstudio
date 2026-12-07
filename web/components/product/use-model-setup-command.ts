"use client";

import { useRef, useState } from "react";
import { z } from "zod";
import { APIError, newActionKey, request } from "@/lib/api-client";

export const selectStyle =
  "min-h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3 text-sm";
export function useModelSetupCommand() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>();
  const pending = useRef(false);
  const previous = useRef<{ path: string; body: unknown; key: string } | null>(null);
  async function post<T>(path: string, schema: z.ZodType<T>, body: unknown): Promise<T | undefined> {
    if (pending.current) return;
    const last = previous.current;
    const key =
      last && last.path === path && JSON.stringify(last.body) === JSON.stringify(body)
        ? last.key
        : newActionKey();
    previous.current = { path, body, key };
    pending.current = true;
    setBusy(true);
    setError(undefined);
    try {
      const result = await request(path, schema, { method: "POST", body, actionKey: key, timeoutMs: 120000 });
      previous.current = null;
      return result;
    } catch (err) {
      if (err instanceof APIError && !err.retryable) previous.current = null;
      setError(err);
    } finally {
      pending.current = false;
      setBusy(false);
    }
  }
  return { post, busy, error, clearError: () => setError(undefined) };
}
