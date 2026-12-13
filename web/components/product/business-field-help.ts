// Business explanations use explicit field semantics, never guessed values.
export function businessFieldHelp(name: string, existing?: string, lookup?: string): string | undefined {
  if (existing) return existing;
  const key = name.split(".").at(-1) || name;
  if (["price.id", "upstream.id"].includes(name)) return "新建时系统生成唯一编号，编辑时保留原编号，无需手工填写。它用于识别本条价格或路由，不是公开模型 ID，也不会改变模型能力。";
  if (name === "model.id") return "这是应用请求中填写的公开模型 ID，例如 text-pro-v1。请确定稳定且便于识别的名称。供应商模型名称写在模型供应商页，不要把密钥或供应商地址填在这里。";
  if (name === "upstream.identity" || name === "model.identity") return "填写已经核实的模型身份和修订版本，例如 vendor-model-2026-01。上游路由须与对应公开模型身份一致，避免把不同模型或版本混在同一个公开模型下。";
  if (name === "upstream.provider_id") return "选择已保存的供应商凭据后，系统会带入对应供应商引用。它必须指向真实供应商主体，与供应商协议名称和模型名称分别记录。";

  if (["evidence", "evidence_reference", "consent_reference"].includes(key)) return "按实际情况填写说明；有相关资料时可补充。无需编写依据编号，系统自动记录经办人和时间。";
  if (key==="timezone") return "请填写 IANA 时区名称，例如 Asia/Shanghai。";
  if (["expected_version", "version"].includes(key)) return "当前记录版本由系统带入，用于防止两人同时编辑相互覆盖。如果记录已更新，请重新读取后再提交，不需要自己猜版本号。";
  if (["component", "key", "unit"].includes(key)) return "匹配调用实际用量的计费组件，例如 input_tokens。组件标识、单位和模型能力定义必须一致；价格填写每个计价基数对应的金额。";
  if (["per","rate"].includes(key)) return "每百万 Token 收取 2 ATG 时，数量填 1000000，单价填 2。";
  if (["api_base_url"].includes(key)) return "由品牌已验证并启用的域名自动生成 https://域名/v1；渠道沿用品牌入口。未完成域名接入时不提供可用 API 地址。";
  if (["hostname"].includes(key)) return "将该域名解析到平台指定入口，再按页面提示添加验证记录。填写不代表立即生效；必须完成域名所有权和 TLS 检查。";
  if (key === "delivery_mode") return "手动开通可直接设置新账号初始密码，并把登录信息交给本人；首次登录须修改密码。已有账号不会被重设密码，应把接受邀请链接交给本人。邮件邀请需要先配置可用发信服务。";
  if (key === "initial_password") return "仅用于手动开通的新账号，密码为 10–30 位，须包含数字、大写英文字母、小写英文字母、英文特殊符号中的至少两类。首次登录会要求修改。已有账号使用原密码接受邀请。";
  if (key === "role") return "负责人可管理当前经营方；运营、财务、客服、只读角色按实际职责授予权限。上级负责人不会因此取得下级客户与账务的访问权。";
  if (key.endsWith("_seconds")) return "按秒填写等待或有效时长：1 小时为 3600，1 天为 86400。0 是否允许以当前字段规则为准，不要把 0 默认理解为永久有效。";
  if (/verified$|billable_bounds|usage_rules|capabilities/.test(key)) return "填写已经核实的供应商能力与证据。只有参数保留、用量可靠、上界和失败恢复均验证通过，才可开放调用；勾选不能代替联调。";
  if (lookup) return "从当前有权限的业务记录中搜索并选择。看不到目标时先检查是否属于当前经营方，以及前置记录是否已经建立；不要用其他经营方的编号代替。";
  return undefined;
}
