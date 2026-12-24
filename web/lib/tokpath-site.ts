// The storefront's public identity is never inherited by a custom OEM host.
export function isTokPathStore(raw:string|null) {
  const host=raw?.toLowerCase().split(":")[0];
  return host==="www.tokpath.com"||host==="test.tokpath.com"||host==="localhost"||host==="127.0.0.1";
}

export const tokPath = {
  company:"GME TECHNICAL SERVICES PTE. LTD.",
  collectionAgent:"ATG Artificial Intelligence Co., Ltd.",
  operations:"NICE TALK PTE. LTD.",
  uen:"201937541Z",
  address:"160 ROBINSON ROAD, #19-10, SINGAPORE BUSINESS FEDERATION CENTER, SINGAPORE 068914",
  telegram:"@Niubill99",
  telegramURL:"https://t.me/Niubill99",
  effective:"2026-12-24",
} as const;

export const notices={
  terms:"服务条款",
  privacy:"隐私政策",
  refunds:"交付与退款政策",
  "acceptable-use":"可接受使用政策",
  cookies:"Cookie 政策",
  contact:"联系我们",
} as const;
export type NoticeName=keyof typeof notices;
