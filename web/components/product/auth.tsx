"use client";
import { useI18n } from "@/components/i18n";
import Link from "next/link";
import { useRouter, useSearchParams } from "next/navigation";
import { type ComponentProps, type FormEvent, useEffect, useId, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { z } from "zod";
import { type PublicContext, PublicContextSchema, RegistrationResultSchema, PasswordResetCodeResultSchema, EmailContinueResultSchema, LoginResultSchema, CommandResultSchema } from "@/lib/contracts";
import { authContinuation, safeCustomerNext, safeWorkspaceNext } from "@/lib/customer-next";
import { canReadResource, canUseInvoiceWorkspace, operatorLanding } from "@/lib/navigation";
import { passwordPolicy, validNewPassword } from "@/lib/password";
import { APIError, request } from "@/lib/api-client";
import { recordBrowserSession } from "@/lib/browser-session";
import { useProduct } from "./context";
import { TokPathLogo } from "./tokpath-logo";
import { CasdoorLogin } from "./casdoor-login";
import { ErrorPanel, Heading, Loading, Notice, useCommand } from "./shared";
import { SiteFooter, SiteIdentity } from "./site-identity";
import { Card } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { ArrowUpRight, Eye, EyeOff, KeyRound, Layers3, ReceiptText } from "lucide-react";

const emailCodePattern = /^[0-9A-Z]{8}$/;
const codeDeliverySchema = z.union([RegistrationResultSchema, PasswordResetCodeResultSchema]);
const pendingCodeSchema = z.object({ id: z.string().min(1), email: z.string().min(1), expiresAt: z.number(), scope: z.string(), next: z.string().optional(), inviteCode: z.string().optional() });
type PendingCode = z.infer<typeof pendingCodeSchema>;

function storePendingCode(key: string, value?: PendingCode) {
  try {
    if (value) sessionStorage.setItem(key, JSON.stringify(value));
    else sessionStorage.removeItem(key);
  } catch { /* The current form remains usable when storage is unavailable. */ }
}

type AuthMode = "login" | "register" | "verify" | "forgot" | "reset";

export function AuthPage({ mode }: { mode: AuthMode }) {
  const { context } = useProduct();
  if (!context) return <main className="mx-auto max-w-lg px-5 py-12"><Loading /></main>;
  if (context.casdoor) return <CasdoorLogin context={context} />;
  const staffEntry = context.internal && (mode === "register" || mode === "verify");
  return <AuthForm mode={staffEntry ? "login" : mode} context={context} />;
}

function AuthForm({ mode, context }: { mode: AuthMode; context: PublicContext }) {
  const { tokPathLogo } = useProduct();
  const { t } = useI18n();
  const router = useRouter(), search = useSearchParams(), queryClient = useQueryClient();
  const retail = context.internal ? undefined : context;
  const staffLogin = context.internal && mode === "login";
  const [passwordStep, setPasswordStep] = useState<{ next?: string }>();
  const next = safeCustomerNext(search.get("next"));
  const workspaceNext = safeWorkspaceNext(passwordStep?.next ?? search.get("next"));
  const invite = context.internal ? undefined : search.get("invite_code") || search.get("invite") || undefined;
  const initialCode = (invite || "").trim().toUpperCase();
  const [editedCode, setEditedCode] = useState<{ initial: string; value: string }>();
  const code = editedCode?.initial === initialCode ? editedCode.value : initialCode;
  const [kind, setKind] = useState<"customer" | "staff" | undefined>(undefined), [email, setEmail] = useState(""), [password, setPassword] = useState(""), [name, setName] = useState("");
  const continueEmail = useCommand("/api/v1/auth/email/continue", EmailContinueResultSchema, "POST", { invalidateQueries: false });
  const login = useCommand("/api/v1/auth/login", LoginResultSchema, "POST", { invalidateQueries: false });
  const [choices, setChoices] = useState<string[]>([]);
  const canRegister = !context.internal && (mode === "register" || mode === "login");
  const codeDeliveryPath = canRegister ? "/api/v1/auth/registrations" : "/api/v1/auth/password-resets";
  const send = useCommand(codeDeliveryPath, codeDeliverySchema, "POST", { invalidateQueries: false });
  const resend = useCommand(`${codeDeliveryPath}/resend`, codeDeliverySchema, "POST", { invalidateQueries: false });
  const verify = useCommand("/api/v1/auth/verify", CommandResultSchema);
  const reset = useCommand("/api/v1/auth/password-resets/complete", CommandResultSchema);
  const google = useCommand("/api/v1/auth/google/start", z.object({ url: z.string() }));
  // The tab's session storage is scoped to the brand origin. Keep the entry invitation bound to the draft.
  const codeStorageKey = canRegister || mode === "forgot" ? `tokstudio:email-code:${mode}` : undefined;
  const codeScope = canRegister ? initialCode : "";
  const [pendingCode, setPendingCode] = useState<PendingCode>();
  const delivery = codeStorageKey && pendingCode?.scope === codeScope ? pendingCode : undefined;
  const emailEntry = !staffLogin && mode === "login" && !delivery && !passwordStep;
  const passwordLogin = staffLogin || (mode === "login" && !delivery && !!passwordStep);
  const unifiedRegistration = mode === "login" && !!delivery;
  const editAttribution = (mode === "register" && !delivery) || unifiedRegistration;
  const [emailCode, setEmailCode] = useState("");
  const [now, setNow] = useState(Date.now);
  const submitting = useRef(false);
  useEffect(() => {
    if (!codeStorageKey) return;
    try {
      const saved = pendingCodeSchema.safeParse(JSON.parse(sessionStorage.getItem(codeStorageKey) ?? "null"));
      if (!saved.success || saved.data.scope !== codeScope) {
        storePendingCode(codeStorageKey);
        setPendingCode(undefined);
        return;
      }
      setPendingCode(saved.data);
      setEmail(saved.data.email);
      if (mode === "login" && saved.data.inviteCode !== undefined) {
        setEditedCode({ initial: codeScope, value: saved.data.inviteCode });
      }
      setNow(Date.now());
    } catch { storePendingCode(codeStorageKey); }
  }, [codeStorageKey, codeScope, mode]);

  const completion = canRegister ? verify : reset;
  const completed = !!delivery && !!completion.result && !completion.busy;
  const retryAfterAt = resend.error instanceof APIError && resend.error.code === "verification_resend_not_ready" ? resend.error.retryAfterAt : undefined;
  const expiresAt = delivery ? Math.max(delivery.expiresAt, retryAfterAt ?? 0) : undefined;
  const secondsLeft = expiresAt === undefined ? 0 : Math.max(0, Math.ceil((expiresAt - now) / 1000));
  useEffect(() => {
    if (expiresAt === undefined || completed) return;
    const timer = window.setInterval(() => {
      const current = Date.now();
      setNow(current);
      if (current >= expiresAt) window.clearInterval(timer);
    }, 1000);
    return () => window.clearInterval(timer);
  }, [expiresAt, completed]);

  const attribution = useQuery({ queryKey: ["registration-context", code], queryFn: () => request(`/api/v1/public/context?invite_code=${encodeURIComponent(code)}`, PublicContextSchema), enabled: (editAttribution || emailEntry) && !!code });
  const title = {
    login: staffLogin ? t("经营人员登录") : unifiedRegistration ? t("创建客户账号") : passwordLogin ? t("登录你的空间") : t("登录或注册"),
    register: delivery ? t("验证邮箱") : t("创建客户账号"),
    verify: t("验证邮箱"), forgot: delivery ? t("设置新密码") : t("找回密码"), reset: t("设置新密码"),
  }[mode];
  const action = delivery ? completion : emailEntry ? continueEmail : passwordLogin ? login : mode === "verify" ? verify : mode === "reset" ? reset : send;
  const invitation = attribution.data?.internal ? undefined : attribution.data?.invitation;
  const invitedOperator = !attribution.isError && invitation?.status === "valid" ? invitation.operator : undefined;
  const sentRegistration = resend.result ?? send.result;
  const verifiedOperator = delivery && sentRegistration && "operator" in sentRegistration ? sentRegistration.operator : undefined;
  const targetOperator = delivery && !unifiedRegistration ? verifiedOperator : code ? invitedOperator : retail?.brand_operator ?? retail?.operator;
  const displayedOperator = mode === "register" || unifiedRegistration || emailEntry && code ? targetOperator : retail?.operator;
  const registrationReady = !!targetOperator || send.unresolved;
  const brandName = context.brand.name;
  const description = editAttribution ? t("正式注册完成后确定经营归属和邀请关系，请核对后再提交。")
    : delivery ? undefined
    : emailEntry ? t("输入邮箱继续。新邮箱会收到验证码。")
    : mode === "forgot" ? t("输入注册邮箱，我们会发送验证码。")
    : t("输入邮箱和密码，系统将自动进入你可使用的空间。");
  const [passwordError, setPasswordError] = useState(false);
  const needsNewPassword = mode === "reset" || unifiedRegistration || (delivery ? mode === "forgot" : mode === "register");
  const token = search.get("token") || "";
  const busy = action.busy || (!!delivery && resend.busy) || google.busy;
  const unresolved = delivery && resend.unresolved ? resend : action;
  const inputsLocked = busy || unresolved.unresolved;
  const error = action.error ?? (delivery && resend.error);
  const verificationID = delivery ? (canRegister ? { registration_id: delivery.id } : { id: delivery.id }) : undefined;
  const codeReady = !resend.unresolved && (completion.unresolved || (secondsLeft > 0 && emailCodePattern.test(emailCode)));
  const submitDisabled = busy || (delivery ? !codeReady || (unifiedRegistration && !registrationReady && !completion.unresolved) : (
    (passwordLogin && choices.length > 0 && !kind) || (mode === "register" && !registrationReady) ||
    ((mode === "verify" || mode === "reset") && !token)
  ));

  function receiveCode(result: z.infer<typeof codeDeliverySchema>) {
    const current = Date.now();
    const serverTime = Date.parse(result.server_time);
    const delivered = {
      id: "registration_id" in result ? result.registration_id : result.id,
      expiresAt: current + Date.parse(result.expires_at) - serverTime,
      scope: codeScope,
      email: delivery?.email ?? email.trim().toLowerCase(),
      next: delivery?.next ?? next ?? undefined,
      ...(mode === "login" ? { inviteCode: code } : {}),
    };
    setPendingCode(delivered);
    if (codeStorageKey) storePendingCode(codeStorageKey, delivered);
    setNow(current);
    setEmailCode("");
    completion.reset();
  }

  function setCode(value: string) {
    setEditedCode({ initial: initialCode, value });
    if (unifiedRegistration && delivery && codeStorageKey) {
      const updated = { ...delivery, inviteCode: value };
      setPendingCode(updated);
      storePendingCode(codeStorageKey, updated);
    }
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (submitting.current || busy || completed) return;
    if (delivery) {
      if (resend.unresolved) return;
      if (!action.unresolved && (expiresAt === undefined || Date.now() >= expiresAt || !emailCodePattern.test(emailCode))) return;
      if (unifiedRegistration && !completion.unresolved && !targetOperator) return;
    } else if (mode === "register" && !registrationReady) return;
    if (needsNewPassword && !action.unresolved && !validNewPassword(password)) {
      setPasswordError(true);
      return;
    }

    submitting.current = true;
    try {
      if (delivery) {
        const result = await completion.run({
          ...verificationID, code: emailCode,
          ...(mode === "forgot" ? { password } : {}),
          ...(unifiedRegistration ? { password, display_name: name.trim(), operator_id: targetOperator?.id, ...(code ? { invite_code: code } : {}) } : {}),
        });
        if (result) {
          if (codeStorageKey) storePendingCode(codeStorageKey);
          setPassword("");
          setEmailCode("");
        }
      } else if (mode === "register" || mode === "forgot") {
        const result = await send.run(mode === "register" ? { email, password, display_name: name, ...(code ? { invite_code: code } : {}), ...(next ? { next } : {}) } : { email });
        if (result) {
          receiveCode(result);
          setPassword("");
        }
      } else if (emailEntry) {
        const result = await continueEmail.run({ email, ...(code ? { invite_code: code } : {}) });
        if (result?.kind === "registration") receiveCode(result);
        else if (result?.kind === "password") setPasswordStep({});
      } else if (passwordLogin) {
        const result = await login.run({ kind: staffLogin ? "staff" : kind, email, password });
        if (result?.kind === "workspace_choice") { setChoices(result.choices); setKind(undefined); }
        if (result && result.kind !== "anonymous" && result.kind !== "workspace_choice") {
          recordBrowserSession(queryClient, result);
        }
        if (result?.kind === "customer") router.push(workspaceNext?.startsWith("/workspace") ? workspaceNext : "/workspace");
        else if (result?.kind === "staff") {
          const [, , operatorID, resource] = workspaceNext?.split("?")[0].split("/") || [];
          const workspace = workspaceNext?.startsWith("/manage/") ? result.workspaces.find(item => item.operator.id === operatorID) : undefined;
          const canResume = workspace && (canReadResource(workspace, resource) || resource === "invoices" && canUseInvoiceWorkspace(workspace) || resource === "commissions" && canReadResource(workspace, "withdrawals"));
          const first = result.workspaces.find(item => item.operator.id === result.active_operator_id) || result.workspaces[0];
          router.push(result.requires_password_change ? "/change-password" : canResume && workspaceNext ? workspaceNext : first ? operatorLanding(first) : "/login");
        }
      } else if (mode === "verify" && token) {
        await verify.run({ token });
      } else if (mode === "reset" && token) {
        await reset.run({ token, password });
      }
    } finally {
      submitting.current = false;
    }
  }

  async function resendCode() {
    if (expiresAt === undefined || Date.now() < expiresAt || submitting.current || busy || completion.unresolved
        || (unifiedRegistration && !targetOperator && !resend.unresolved)) return;
    submitting.current = true;
    try {
      completion.reset();
      const result = await resend.run({ ...verificationID, ...(unifiedRegistration && code ? { invite_code: code } : {}) });
      if (result) receiveCode(result);
    } finally {
      submitting.current = false;
    }
  }

  function editDetails() {
    continueEmail.reset();
    login.reset();
    send.reset();
    resend.reset();
    completion.reset();
    if (codeStorageKey) storePendingCode(codeStorageKey);
    setPendingCode(undefined);
    setEmailCode("");
    setPassword("");
    setPasswordError(false);
    setPasswordStep(undefined);
    setChoices([]);
    setKind(undefined);
  }

  const submitLabel = delivery ? canRegister ? t("完成注册") : t("更新密码") : {
    login: emailEntry ? t("继续") : t("登录"), register: t("确认归属并发送验证码"), verify: t("验证邮箱"), forgot: t("发送验证码"), reset: t("更新密码"),
  }[mode];
  const loginNext = safeCustomerNext(delivery?.next || next);
  const showInviteInput = editAttribution || emailEntry && (!!initialCode || continueEmail.error instanceof APIError && ["business_restricted", "invalid_invite_code"].includes(continueEmail.error.code));
  return <>
    {canRegister && brandName && <SiteIdentity brandName={brandName} operator={displayedOperator} />}
    <main className={context.internal ? "mx-auto max-w-lg px-5 py-12 sm:py-20" : "th-auth-layout"}>
      {!context.internal && <aside className="th-auth-intro">
        {tokPathLogo && <TokPathLogo markOnly className="mb-6 size-12" />}
        <h2 className="text-balance text-[38px] font-semibold leading-[1.25] tracking-tight">{t("选择模型，接入应用")}</h2>
        <ul className="mt-7 space-y-4">
          {[{ icon: Layers3, title: "一个额度池，多种模型" }, { icon: KeyRound, title: "为每个应用单独建 Key" }, { icon: ReceiptText, title: "从请求追溯每笔费用" }].map(item =>
            <li key={item.title} className="flex items-center gap-3 text-sm text-ink-secondary">
              <span className="inline-grid size-8 place-items-center rounded-lg border border-hairline bg-canvas-raised text-brand-emphasis"><item.icon className="size-4" /></span>
              {t(item.title)}
            </li>)}
        </ul>
        <Link href="/models" className="mt-8 inline-flex w-fit items-center gap-2 text-sm font-medium text-brand-emphasis">{t("探索模型与价格")}<ArrowUpRight className="size-4" /></Link>
      </aside>}
      <div className="th-auth-card"><Card><Heading eyebrow={context.internal ? brandName : undefined} title={title} description={description} />
    {!delivery && context?.google_sign_in && canRegister && <div className="mb-6 space-y-3"><Button type="button" variant="outline" className="w-full" disabled={inputsLocked || (mode === "register" && !targetOperator)} onClick={async () => { const result = await google.run({ ...(code ? { invite_code: code } : {}), ...(next ? { next } : {}) }); if (result?.url) window.location.assign(result.url); }}>{google.busy ? t("正在前往 Google…") : t("使用 Google 账号继续")}</Button>{!!google.error && <ErrorPanel error={google.error} />}<p className="text-xs leading-6 text-ink-mute">{t("Google 登录只进入当前品牌。新账号按本页归属注册；已经用密码注册的邮箱仍使用密码登录。")}</p><div className="flex items-center gap-3 pt-2 text-[11px] text-ink-mute"><span className="h-px flex-1 bg-hairline" /><span>{t("使用邮箱继续")}</span><span className="h-px flex-1 bg-hairline" /></div></div>}
    {!completed && <form className="space-y-5" onSubmit={submit}>
      {passwordLogin && choices.length > 0 && <fieldset className="flex gap-4 rounded-control border border-hairline p-3 text-sm"><legend className="px-1 text-ink-mute">{t("此账号可进入两个空间，请选择本次要办理的业务")}</legend>{[["customer", t("客户服务")], ["staff", t("经营管理")]].filter(([value]) => choices.includes(value)).map(([value, label]) => <label key={value} className="flex items-center gap-2"><input type="radio" checked={kind === value} onChange={() => setKind(value as "customer" | "staff")} disabled={inputsLocked} />{t(label)}</label>)}</fieldset>}
      {!delivery && mode === "register" && <label className="block text-sm">{t("显示名称")}<Input value={name} onChange={e => setName(e.target.value)} autoComplete="nickname" required maxLength={80} disabled={inputsLocked} className="mt-2" /></label>}
      {!delivery && (canRegister || staffLogin || mode === "forgot") && <label className="block text-sm">{t("邮箱")}<Input type="email" name="email" value={email} onChange={e => setEmail(e.target.value)} autoComplete={mode === "login" ? "username" : "email"} readOnly={passwordLogin && !staffLogin} required disabled={inputsLocked} className="mt-2" /></label>}
      {delivery && <>
        <div role="status"><Notice>{secondsLeft > 0 ? t("已发送验证码，请在5分钟内使用") : t("验证码已过期，请重新发送。")}</Notice></div>
        <p className="break-all text-sm text-ink-secondary">{t("邮箱：{email}", { email: delivery.email })}</p>
        <label className="block text-sm">{t("邮箱验证码")}
          <Input value={emailCode} onChange={event => setEmailCode(event.target.value.toUpperCase().replace(/\s/g, ""))}
            autoComplete="one-time-code" autoCapitalize="characters" spellCheck={false} autoFocus
            aria-describedby="email-code-format" required disabled={inputsLocked || secondsLeft === 0} className="mt-2 font-mono" />
        </label>
        <p id="email-code-format" className="text-xs text-ink-mute">{t("8位数字或大写字母。")}</p>
      </>}
      {unifiedRegistration && <label className="block text-sm">{t("显示名称")}<Input value={name} onChange={e => setName(e.target.value)} autoComplete="nickname" required maxLength={80} disabled={inputsLocked} className="mt-2" /></label>}
      {(passwordLogin || needsNewPassword) && <AuthPasswordInput key={needsNewPassword ? "new" : "current"} name="password" value={password} onChange={e => { setPassword(e.target.value); setPasswordError(false); setChoices([]); setKind(undefined); }} autoComplete={needsNewPassword ? "new-password" : "current-password"} autoFocus={passwordLogin} aria-describedby={needsNewPassword ? "password-policy" : undefined} aria-invalid={passwordError || undefined} required disabled={inputsLocked} />}
      {needsNewPassword && <p id="password-policy" role={passwordError ? "alert" : undefined} className={passwordError ? "text-xs text-danger" : "text-xs text-ink-mute"}>{t(passwordPolicy)}</p>}
      {showInviteInput && <div>
        <label className="block text-sm">{t("邀请码（可选）")}<Input autoCapitalize="characters" spellCheck={false} placeholder={t("例如 A1B2C3")} value={code} onChange={e => setCode(e.target.value.trim().toUpperCase())} autoComplete="off" disabled={inputsLocked} className="mt-2" /></label>
        <p className="mt-2 text-xs text-ink-mute">{t("6位数字或大写字母，小写输入会自动转为大写。")}</p>
        {code && <button type="button" onClick={() => setCode("")} disabled={inputsLocked} className="mt-2 text-xs text-brand-emphasis underline">{t("显式移除邀请码，改为品牌直属注册")}</button>}
        {code && attribution.isError ? <div className="mt-3"><ErrorPanel error={attribution.error} retry={() => void attribution.refetch()} /></div>
          : code && !targetOperator && !attribution.isPending ? <p role="alert" className="mt-3 text-sm text-danger">{t(invitation?.message || "邀请码无效，请更正或显式移除。")}</p> : null}
        {targetOperator && <div className="mt-4"><Notice>{t("品牌：")}{brandName}<br />{t("经营方：")}{targetOperator.name}{targetOperator.legal_name && <> · {targetOperator.legal_name}</>}<br />{t("邀请人：")}{code && invitation?.type === "user" ? invitation.inviter_display_name || t("已核实的邀请人") : t("无用户邀请人")}</Notice></div>}
        {code && attribution.isPending && <p role="status" className="mt-3 text-sm text-ink-mute">{t("正在核实")}</p>}
      </div>}
      {mode === "verify" && <Notice>{token ? t("点击下方按钮验证本次邮箱注册。重复验证不会重复建立账号或发放奖励。") : t("链接缺少验证凭据，请从邮箱中的完整链接进入。")}</Notice>}
      {!!error && <ErrorPanel error={error} />}
      {unresolved.unresolved && <Notice>{t("上次操作结果尚未核实；输入已锁定，再次提交会沿用原操作编号。")}{unresolved.actionKey && <span className="block break-all font-mono text-xs">{unresolved.actionKey}</span>}</Notice>}
      <Button type="submit" className="w-full" disabled={submitDisabled}>{action.busy ? t("正在处理…") : action.unresolved ? t("重试本次操作") : submitLabel}</Button>
      {delivery && <div className="flex flex-wrap items-center justify-between gap-3">
        <Button type="button" variant="outline" disabled={busy || completion.unresolved || secondsLeft > 0 || (unifiedRegistration && !targetOperator && !resend.unresolved)} onClick={resendCode}>
          {resend.busy ? t("正在处理…") : resend.unresolved ? t("重试本次操作") : t("重新发送验证码")}
        </Button>
        {secondsLeft > 0 && <span className="text-xs tabular-nums text-ink-mute">{t("验证码剩余 {time}", { time: `${Math.floor(secondsLeft / 60)}:${String(secondsLeft % 60).padStart(2, "0")}` })}</span>}
        <button type="button" onClick={editDetails} disabled={inputsLocked} className="text-xs text-brand-emphasis underline">
          {mode === "register" ? t("返回修改注册信息") : t("返回修改邮箱")}
        </button>
      </div>}
    </form>}
    {verify.result && (mode === "verify" || canRegister && completed) && <Notice>{t(verify.result.message || "邮箱验证已完成。")}{unifiedRegistration
      ? <button type="button" className="ml-2 underline" onClick={() => { editDetails(); setPasswordStep({ next: loginNext }); }}>{t("前往登录")}</button>
      : <Link href={authContinuation("/login", loginNext)} className="ml-2 underline">{t("前往登录")}</Link>}</Notice>}
    {reset.result && (mode === "reset" || mode === "forgot" && completed) && <Notice>{t(reset.result.message || "密码已更新。")}<Link href={authContinuation("/login", loginNext)} className="ml-2 underline">{t("重新登录")}</Link></Notice>}
    {(emailEntry || passwordLogin) && <div className="mt-6 flex justify-between text-sm text-brand-emphasis"><Link href={authContinuation("/forgot-password", passwordStep?.next ?? next)}>{t("忘记密码")}</Link>{passwordLogin && !staffLogin && <button type="button" onClick={editDetails} disabled={inputsLocked} className="underline">{t("返回修改邮箱")}</button>}</div>}
    {mode === "forgot" && retail?.staff_recovery_url && <a href={retail.staff_recovery_url} className="mt-6 block text-sm text-brand-emphasis underline">{t("经营人员请到平台找回密码")}</a>}
  </Card></div></main>
  {canRegister && <SiteFooter operator={displayedOperator} brandName={brandName} />}
  </>;
}

function AuthPasswordInput(props: ComponentProps<typeof Input>) {
  const { t } = useI18n();
  const id = useId();
  const [visible, setVisible] = useState(false);
  const label = t(visible ? "隐藏密码" : "显示密码");
  const Icon = visible ? EyeOff : Eye;
  return <div>
    <label htmlFor={id} className="block text-sm">{t("密码")}</label>
    <div className="relative mt-2">
      <Input {...props} id={id} type={visible ? "text" : "password"} className="pr-12" />
      <Button type="button" size="icon" variant="ghost" className="absolute inset-y-0 right-0 h-11 w-11"
        aria-controls={id} aria-label={label} title={label} disabled={props.disabled} onClick={() => setVisible(previous => !previous)}>
        <Icon aria-hidden="true" className="h-4 w-4" />
      </Button>
    </div>
  </div>;
}
