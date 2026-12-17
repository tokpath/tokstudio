"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { type FormEvent, useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import type { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { APIError, newActionKey, request } from "@/lib/api-client";
import { recordBrowserSession } from "@/lib/browser-session";
import { CasdoorStaffLinkSchema, SessionSchema, type PublicContext } from "@/lib/contracts";
import { authContinuation, staffSignInDestination } from "@/lib/customer-next";
import { AuthPasswordInput } from "./auth-password-input";
import { ErrorPanel, Heading, Loading } from "./shared";

const path = "/api/v1/auth/casdoor/staff-link";

export function CasdoorStaffLink({ context, next }: { context: PublicContext; next?: string }) {
  const { t } = useI18n();
  const router = useRouter(), cache = useQueryClient();
  const [pending, setPending] = useState<z.infer<typeof CasdoorStaffLinkSchema>>();
  const [error, setError] = useState<unknown>();
  const [busy, setBusy] = useState(false);
  const sending = useRef(false);

  // Pin the identity shown here. A focus refresh must not switch the account
  // behind a form already filled in when another tab signs in.
  useEffect(() => {
    const controller = new AbortController();
    request(path, CasdoorStaffLinkSchema, { signal: controller.signal }).then(setPending).catch(err => {
      if (!controller.signal.aborted) setError(err);
    });
    return () => controller.abort();
  }, []);

  async function confirm(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!pending || sending.current) return;
    const form = event.currentTarget;
    const data = new FormData(form);
    sending.current = true;
    setBusy(true);
    setError(undefined);
    try {
      const session = await request(path, SessionSchema, {
        method: "POST", actionKey: newActionKey(),
        body: { link_id: pending.link_id, email: String(data.get("email")).trim(), password: data.get("password") },
      });
      if (session.kind === "staff") {
        form.reset();
        recordBrowserSession(cache, session);
        router.replace(staffSignInDestination(session, next));
      }
    } catch (err) {
      setError(err);
      if (err instanceof APIError && (err.code === "session_expired" || err.code === "invalid_verification" || err.retryable)) {
        setPending(undefined);
      }
    } finally {
      sending.current = false;
      setBusy(false);
    }
  }

  return <main className="mx-auto max-w-lg px-5 py-12 sm:py-20">
    <Card>
      <Heading eyebrow={context.brand.name} title={t("绑定原经营人员账号")} />
      {!pending && !error && <Loading />}
      {pending && <form className="space-y-5" onSubmit={confirm}>
        <div className="space-y-1 text-sm leading-6 text-ink-secondary">
          {pending.account && <p>{t("当前 Casdoor 账号")} · <bdi className="font-medium text-ink [overflow-wrap:anywhere]">{pending.account}</bdi></p>}
          <p>{t("请确认当前 Casdoor 账号属于你。绑定后保留原经营空间和权限，原密码将失效。")}</p>
        </div>
        <label className="block text-sm">{t("原经营人员邮箱")}
          <Input className="mt-2" name="email" type="email" autoComplete="username" required disabled={busy} />
        </label>
        <AuthPasswordInput caption={t("原经营人员密码")} name="password" autoComplete="current-password" required disabled={busy} />
        {error instanceof APIError && error.code === "invalid_credentials"
          ? <p role="alert" className="text-sm text-danger">{t("请核对原经营人员邮箱和密码。已绑定、已停用或仍使用初始密码的账号无法绑定。")}</p>
          : !!error && <ErrorPanel error={error} />}
        <Button type="submit" className="w-full" disabled={busy}>{t("确认绑定并登录")}</Button>
      </form>}
      {!pending && !!error && <ErrorPanel error={error} />}
      <p className="mt-5 text-center text-sm text-ink-secondary">{t("新员工请从邀请邮件进入。")}</p>
      <Link className="mt-2 block text-center text-sm underline" href={authContinuation("/login", next)}>{t("前往登录")}</Link>
    </Card>
  </main>;
}
