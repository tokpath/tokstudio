"use client";

import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { APIError, request } from "@/lib/api-client";
import { PlaygroundResultSchema, type PlaygroundResult } from "@/lib/contracts";
import { customerRequestResultURL } from "@/lib/customer-request";
import { localeTags } from "@/lib/i18n";
import { useQuery } from "@tanstack/react-query";
import { Download } from "lucide-react";
import { useMemo, useState } from "react";
import { useProduct } from "./context";
import { useOrderDeadlineClock } from "./customer-ui";
import { resourceViewerKey } from "./resource-page-query";
import { When } from "./shared";

type PlayableMedia = "audio" | "video";

function previewImages(requestID: string, sources?: string[]): string[] {
  return (sources ?? []).slice(0, 4).filter(src => {
    if (src.startsWith("/")) {
      const localImage = /^(\/[^?]+)\?view=image&index=[0-3]$/.exec(src);
      return Boolean(localImage && customerRequestResultURL(requestID, localImage[1]));
    }

    const header = /^data:(image\/(?:png|jpeg|webp|gif));base64,/.exec(src);
    if (header) {
      const size = src.length - header[0].length;
      return size > 0 && size <= 14 * 1024 * 1024 && size % 4 === 0 && /^[A-Za-z0-9+/]+={0,2}$/.test(src.slice(header[0].length));
    }

    const authority = /^https:\/\/([^/?#]+)/i.exec(src)?.[1];
    if (!authority || authority.includes("@") || /[\\\s\u0000-\u001f\u007f]/.test(src)) return false;
    try {
      const url = new URL(src);
      return url.protocol === "https:" && Boolean(url.hostname) && !url.username && !url.password;
    } catch {
      return false;
    }
  });
}

function ResultImage({ src, index }: { src: string; index: number }) {
  const { t } = useI18n();
  const [brokenSrc, setBrokenSrc] = useState<string>();
  if (src === brokenSrc) return <p role="status" className="text-sm text-ink-secondary">{t("图像预览加载失败。")}</p>;
  return <img src={src} referrerPolicy="no-referrer" alt={t("本次生成图像 {index}", { index })} className="max-h-[36rem] max-w-full rounded-control object-contain" onError={() => setBrokenSrc(src)} />;
}

function ResultPlayer({ kind, url, expired }: { kind: PlayableMedia; url: string; expired: boolean }) {
  const { t } = useI18n();
  const [failed, setFailed] = useState(false);
  if (failed) return <p role="status" className="text-sm text-ink-secondary">{expired ? t("无法播放此结果。") : t("无法播放此结果。请下载原始结果。")}</p>;
  return kind === "audio"
    ? <audio aria-label={t("音频预览")} controls preload="none" src={url} className="w-full" onError={() => setFailed(true)} />
    : <video aria-label={t("视频预览")} controls playsInline preload="none" src={url} className="max-h-[36rem] w-full rounded-control" onError={() => setFailed(true)} />;
}

function playableMedia(result: PlaygroundResult | undefined, url: string | undefined): PlayableMedia | undefined {
  return url && (result?.media_kind === "audio" || result?.media_kind === "video") ? result.media_kind : undefined;
}

export function CustomerRequestResult({ requestID, resultURL, expiresAt, initial }: {
  requestID: string;
  resultURL?: string | null;
  expiresAt?: string | null;
  initial?: PlaygroundResult;
}) {
  const { t, locale } = useI18n();
  const { session } = useProduct();
  const [requested, setRequested] = useState(false);
  const downloadURL = customerRequestResultURL(requestID, resultURL);
  const initialImages = useMemo(() => previewImages(requestID, initial?.images), [requestID, initial?.images]);
  const inlineURL = customerRequestResultURL(requestID, initial?.result_url);
  const hasInline = Boolean(initial?.text?.trim() || initialImages.length || initial?.tool_calls?.length || initial?.vector_summary || playableMedia(initial, inlineURL));
  const shouldFetch = Boolean(downloadURL && !(Date.parse(expiresAt ?? "") <= Date.now()) && !hasInline && (initial || requested));
  const preview = useQuery({
    queryKey: ["request-result-preview", resourceViewerKey(session), requestID],
    enabled: shouldFetch,
    queryFn: async ({ signal }) => {
      const result = await request(`${downloadURL}?view=preview`, PlaygroundResultSchema, { signal });
      if (result.request_id !== requestID) throw new Error("Mismatched request result");
      return result;
    },
    gcTime: 0,
    staleTime: Infinity,
    retry: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });
  const fetched = initial || requested ? preview.data : undefined;
  const expiry = expiresAt ?? fetched?.result_expires_at;
  const now = useOrderDeadlineClock([expiry]);
  const expired = Date.parse(expiry ?? "") <= Math.max(now, Date.now());
  const unavailable = preview.error instanceof APIError && preview.error.status === 410;
  const loading = shouldFetch && (preview.isPending || preview.isFetching);
  const result = hasInline ? initial : fetched;
  const storedImages = useMemo(() => previewImages(requestID, fetched?.images), [requestID, fetched?.images]);
  const images = hasInline ? initialImages : storedImages;
  const mediaURL = customerRequestResultURL(requestID, result?.result_url) ?? downloadURL;
  const media = playableMedia(result, mediaURL);
  const text = result?.text;
  const vectors = result?.vector_summary;
  const hasPreview = Boolean(text?.trim() || images.length || media || result?.tool_calls?.length || vectors);
  const showDownload = downloadURL && !expired && !unavailable;
  const showGet = showDownload && !initial && !requested;
  const showRetry = showDownload && shouldFetch && preview.isError && !loading;
  const numberFormat = new Intl.NumberFormat(localeTags[locale]);
  let message: string | undefined;
  if (expired) message = t("暂存结果已过期。");
  else if (unavailable || (!initial && !downloadURL)) message = t("暂存结果已过期或不再可用。");
  else if (loading) message = t("正在读取暂存结果…");
  else if (showRetry) message = t("暂时无法读取暂存结果，请重试。");
  else if (!hasPreview && !showGet) message = t("此结果没有可预览的内容。");

  return <section className="min-w-0 space-y-3 rounded-control border border-hairline bg-canvas p-4">
    <div className="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h3 className="text-sm font-semibold">{t("本次暂存结果")}</h3>
        {expiry && <p className="mt-1 text-xs text-ink-mute">{t("保留至")} <When value={expiry} /></p>}
        {!expiry && showDownload && <p className="mt-1 text-xs text-ink-mute">{t("保留期限尚未返回，请尽快取得结果。")}</p>}
      </div>
      {showDownload && <div className="flex flex-wrap gap-2">
        {showGet && <Button type="button" size="sm" onClick={() => setRequested(true)}>{t("取得暂存结果")}</Button>}
        {showRetry && <Button type="button" size="sm" onClick={() => void preview.refetch()}>{t("重试读取")}</Button>}
        <Button asChild size="sm" variant="outline"><a href={downloadURL} download rel="noreferrer"><Download aria-hidden="true" />{t("下载原始结果")}</a></Button>
      </div>}
    </div>
    {message && <p role={showRetry ? "alert" : "status"} className={`text-sm ${showRetry ? "text-danger" : "text-ink-secondary"}`}>{message}</p>}
    {hasPreview && <div className="space-y-3">
      {text?.trim() && <pre className="max-h-[36rem] overflow-auto whitespace-pre-wrap break-words rounded-control bg-canvas-raised p-4 text-sm leading-7">{text}</pre>}
      {!!result?.tool_calls?.length&&<section className="space-y-2">
        <h4 className="text-sm font-medium">{t("工具调用")}</h4>
        {result.tool_calls.map((call,i)=><div key={i} className="min-w-0 rounded-control bg-canvas-raised p-3">
          <div className="flex flex-wrap items-baseline gap-x-2 break-all font-mono text-sm"><strong>{call.name}</strong><span className="text-xs text-ink-secondary">{call.id}</span></div>
          <pre className="mt-2 max-h-72 overflow-auto whitespace-pre-wrap break-words text-sm">{call.arguments}</pre>
        </div>)}
        <p className="text-xs text-ink-secondary">{t("仅展示模型请求的工具和参数，未执行工具。")}</p>
      </section>}
      {images.length > 0 && <div className={images.length > 1 ? "grid gap-3 sm:grid-cols-2" : undefined}>
        {images.map((src, index) => <ResultImage key={index} src={src} index={index + 1} />)}
      </div>}
      {media && mediaURL && <ResultPlayer key={media} kind={media} url={mediaURL} expired={expired || unavailable} />}
      {vectors && <div className="flex flex-wrap gap-x-5 gap-y-2 rounded-control bg-canvas-raised p-3 text-sm">
        <p>{t("向量数量：{count}", { count: numberFormat.format(vectors.count) })}</p>
        {vectors.dimensions !== undefined && <p>{t("向量维度：{dimensions}", { dimensions: numberFormat.format(vectors.dimensions) })}</p>}
      </div>}
    </div>}
    {!initial && showDownload && <p className="text-xs leading-6 text-ink-mute">{t("读取同一结果不会重新调用模型或新增模型费用。")}</p>}
  </section>;
}
