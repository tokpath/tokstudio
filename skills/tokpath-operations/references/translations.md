# 为分组和模型池补译

## 确认范围

1. 以平台空间读取 `group.list`、`pool.list` 的所有页。只处理目标池，按 `group_id` 去重。`ungrouped` 是只读集合。空白原文不要编造介绍。模型与池不是同一对象。
2. 核对 `group.get`、`pool.get` 的原始 `name`、`description` 和 `version`。`display_name`、`display_description` 是显示结果，可能有语言回退。缺失要按实际保存的 `names`、`descriptions` 判断。
3. 默认支持 `zh` 中文、`en` 英语、`ja` 日语、`ru` 俄语、`hi` 印地语、`ms` 马来语、`th` 泰语。核对 `system.info.locales`。原文所属语言直接使用原文。品牌如 OpenAI、Gemini、Grok 及 Claude 保留拼写，翻译企业版、用途、限制等描述性部分。
4. 保留协议名、参数、价格、计价单位、上下文门槛、缓存时间与限制。不要把可选能力写成保证，尤其注意禁止、可以、仅限的差别。同组同名时保留原来用于区分的含义。名称简洁，简介用自然短句。池原名、公开调用名、供应商模型名和 ID 均不改。

## 写入

分组仅提交名字。单条 `group.updateNames` 传 `group_id`、`expected_version` 和 `names`。批量 `group.batchUpdateNames` 的 `items` 每项使用同样字段。每个分组名最多 80 个字符。

池名称与简介同批提交以避免版本相撞。单条使用 `pool.updateContent`，批量使用下例。每池至少一种文案。每个池展示名最多 200 字，简介最多 1,000 字。一个批次最多 100 个不同 ID，`mode` 放在 `items` 之外。下例假设只缺英语和马来语。

```json
{
  "method": "pool.batchUpdateContent",
  "params": {
    "mode": "fill_missing",
    "task_ref": "localize/catalog-1",
    "items": [
      {
        "pool_id": "00000000-0000-4000-8000-000000000201",
        "expected_version": 7,
        "names": {"en": "Image creation", "ms": "Penciptaan imej"},
        "descriptions": {
          "en": "Generate and edit images. Billing is based on the number of output images.",
          "ms": "Jana dan sunting imej. Caj dikira mengikut bilangan imej yang dihasilkan."
        }
      }
    ]
  }
}
```

默认 `fill_missing` 保护现有译文。原文有变时，分组检查 `review_locales`，池分别检查 `review_pool_names` 和 `review_locales`。修改已有文字或确认待复核内容仅在授权范围内使用 `replace`，只提交那些语种。简介专用的 `pool.updateDescriptions` 和 `pool.batchUpdateDescriptions` 无权写池名。

## 读回

任何一项版本冲突都会回滚整批。对照原文重新生成差异再预览。外层 `updated_locales`、`skipped_locales` 和 `review_locales` 对应简介，`name_changes` 对应池名。重新读回 `names`、`descriptions` 并检查 `missing_name_locales`、`missing_locales`，包括未提交语言是否保持不变。核实原名、模型数量、倍率、授权和上架状态。向运营人员列出完成、保留、需复核和未处理的对象。
