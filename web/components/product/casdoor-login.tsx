"use client";

import Link from "next/link";
import { useRouter, useSearchParams } from "next/navigation";
import { useEffect, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { recordBrowserSession } from "@/lib/browser-session";
import { CasdoorEmailSchema, SessionSchema, type PublicContext } from "@/lib/contracts";
import { safeCustomerNext, safeWorkspaceNext, staffSignInDestination } from "@/lib/customer-next";
import { AuthPasswordInput } from "./auth-password-input";
import { CasdoorStaffLink } from "./casdoor-staff-link";
import { useProduct } from "./context";
import { ErrorPanel, Heading, Loading, Notice, useCommand } from "./shared";
import { PolicyLinks } from "@/components/legal/links";
import { SiteIdentity } from "./site-identity";

export function CasdoorLogin({ context, invitation }: { context: PublicContext; invitation?: string }) {
  const { t } = useI18n();
  const { session, sessionError } = useProduct();
  const router = useRouter(), search = useSearchParams();
  const stage = search.get("casdoor");
  const staffOnly = context.internal || invitation !== undefined;
  const next = safeWorkspaceNext(search.get("next"));
  const invite = (search.get("invite_code") || search.get("invite") || "").trim().toUpperCase();
  const [inviteCode, setInviteCode] = useState(invite);
  const start = useCommand("/api/v1/auth/casdoor/start", z.object({ url: z.url() }));
  const emergency = !invitation && context.emergency_login && search.get("emergency") === "1";
  useEffect(() => {
    if (stage !== "staff" || session?.kind !== "staff" || !session.workspaces.length) return;
    router.replace(staffSignInDestination(session, next));
  }, [stage, session, router, next]);
  async function enter(kind: "customer" | "staff") {
    const result = await start.run({ kind, invitation, invite_code: kind === "customer" ? inviteCode.trim() : undefined, next });
    if (result) window.location.assign(result.url);
  }
  if (stage === "staff" && !session && !sessionError) return <Loading />;
  if (!staffOnly && stage === "register") return <CasdoorRegistration context={context} invite={invite} />;
  if (stage === "link-staff" && invitation === undefined && context.casdoor_staff_linking) {
    return <CasdoorStaffLink context={context} next={next} />;
  }
  const canLink = context.casdoor_staff_linking || (!context.internal && context.casdoor_account_linking);
  return <main className="mx-auto max-w-lg px-5 py-12 sm:py-20">
    <Card>
      <Heading eyebrow={context.brand.name} title={t(invitation !== undefined ? "接受经营人员邀请" : staffOnly ? "经营人员登录" : "登录或注册")} />
      {!staffOnly&&<PolicyLinks/>}
      {emergency ? <EmergencyLogin /> : <div className="space-y-4">
        {stage === "failed" && <p role="alert" className="text-sm text-danger">{t("登录未完成，请重试。新员工请从邀请邮件进入。")}</p>}
        {stage === "staff-entry" && <Notice>{t("请从管理端登录并绑定原经营人员账号。新员工请从邀请邮件进入。")}</Notice>}
        {invitation !== undefined && <Notice>{t("请核对邀请来源，并使用自己的 Casdoor 账号接受邀请。")}</Notice>}
        {invitation === undefined && canLink && !stage && <p className="text-sm leading-6 text-ink-secondary">
          {t("首次使用请先登录或注册 Casdoor，返回本站后再绑定原账号。")}
        </p>}
        {!staffOnly && <details open={!!invite}>
          <summary className="cursor-pointer text-sm">{t("邀请码（可选）")}</summary>
          <Input className="mt-2" aria-label={t("邀请码（可选）")} value={inviteCode} maxLength={6} onChange={e => setInviteCode(e.target.value.toUpperCase())} />
        </details>}
        {!staffOnly && <Button className="w-full" disabled={start.busy} onClick={() => enter("customer")}>{t("使用 Casdoor 登录或注册")}</Button>}
        <Button variant={staffOnly ? "default" : "outline"} className="w-full" disabled={start.busy || invitation === ""} onClick={() => enter("staff")}>
          {t(invitation !== undefined ? "使用 Casdoor 接受邀请" : "经营人员使用 Casdoor 登录")}
        </Button>
        {!!start.error && <ErrorPanel error={start.error} />}
        {!!sessionError && <ErrorPanel error={sessionError} />}
        <p className="text-sm text-ink-secondary">{t("退出本站后，Casdoor 可能仍保持登录。使用共用设备时，请同时退出 Casdoor。")}</p>
      </div>}
    </Card>
  </main>;
}

function CasdoorRegistration({ context, invite }: { context: PublicContext; invite: string }) {
  const { t } = useI18n();
  const next = safeCustomerNext(useSearchParams().get("next"));
  const [email, setEmail] = useState(""), [name, setName] = useState(""), [code, setCode] = useState("");
  const send = useCommand("/api/v1/auth/casdoor/email", CasdoorEmailSchema);
  const complete = useCommand("/api/v1/auth/casdoor/register", SessionSchema);
  const link = useCommand("/api/v1/auth/casdoor/link", SessionSchema);
  const cache = useQueryClient(), router = useRouter();
  const verification = send.result;
  const linking = verification?.kind === "link";
  const canLink = !context.internal && context.casdoor_account_linking;
  const busy = send.busy || complete.busy || link.busy;
  const error = send.error || complete.error || link.error;
  const title = linking ? t("绑定原账户") : canLink && !verification ? t("验证邮箱") : t("创建客户账号");
  const description = linking
    ? t("请确认当前 Casdoor 账号属于你。绑定后将使用原账户的余额、密钥和历史记录，服务归属不变。")
    : canLink && !verification
      ? t("已有账户请填写原账户邮箱。新用户请填写联系邮箱。")
      : t("首次使用此品牌，请验证联系邮箱并确认服务归属。");
  return <main className="mx-auto max-w-lg px-5 py-12">
    <PolicyLinks/>
    <Card>
      <Heading eyebrow={context.brand.name} title={title} description={description} />
      <form className="space-y-5" onSubmit={async event => {
        event.preventDefault();
        if (!verification) {
          await send.run({ email: email.trim() });
          return;
        }
        const otp = code.trim().toUpperCase();
        const result = verification.kind === "link"
          ? await link.run({ verification_id: verification.verification_id, code: otp })
          : await complete.run({ registration_id: verification.registration_id, code: otp,
            display_name: name.trim(), operator_id: verification.operator.id, invite_code: invite });
        if (result?.kind === "customer") {
          recordBrowserSession(cache, result);
          router.replace(next || "/workspace");
        }
      }}>
        <label className="block text-sm">{t("邮箱")}<Input type="email" autoComplete="email" value={email} required readOnly={!!verification || busy} onChange={e => setEmail(e.target.value)} /></label>
        {verification?.kind === "registration" && <>
          <SiteIdentity brandName={context.brand.name} operator={verification.operator} />
          <label className="block text-sm">{t("显示名称")}<Input required maxLength={80} value={name} onChange={e => setName(e.target.value)} /></label>
        </>}
        {verification && <>
          <Notice>{verification.message}</Notice>
          <label className="block text-sm">{t("邮箱验证码")}<Input autoComplete="one-time-code" required pattern="[a-zA-Z0-9]{8}" value={code} onChange={e => setCode(e.target.value)} /></label>
          <Button type="button" variant="outline" disabled={busy} onClick={() => { setCode(""); send.reset(); complete.reset(); link.reset(); }}>{t("更换邮箱或重新发送")}</Button>
        </>}
        {!!error && <ErrorPanel error={error} />}
        <Button type="submit" disabled={busy} className="w-full">{linking ? t("确认绑定并登录") : verification ? t("完成注册") : t("发送验证码")}</Button>
        <Link href="/login" className="block text-sm underline">{t("前往登录")}</Link>
      </form>
    </Card>
  </main>;
}

function EmergencyLogin() {
  const { t } = useI18n();
  const login = useCommand("/api/v1/auth/login", SessionSchema);
  const cache = useQueryClient(), router = useRouter();
  return <form className="space-y-4" onSubmit={async event => {
    event.preventDefault();
    const data = new FormData(event.currentTarget);
    const result = await login.run({ kind: "staff", email: data.get("email"), password: data.get("password") });
    if (result?.kind === "staff" && result.workspaces.length) {
      recordBrowserSession(cache, result);
      router.replace(staffSignInDestination(result));
    }
  }}>
    <label className="block text-sm">{t("邮箱")}<Input name="email" type="email" autoComplete="username" required /></label>
    <AuthPasswordInput name="password" autoComplete="current-password" required />
    {!!login.error && <ErrorPanel error={login.error} />}
    <Button type="submit" disabled={login.busy}>{t("登录")}</Button>
  </form>;
}
