import { translate, type Locale, type Translator } from "@/lib/i18n";

export const exampleProtocols = ["openai", "anthropic", "gemini", "elevenlabs"] as const;
export type ExampleProtocol = (typeof exampleProtocols)[number];
type ExampleLanguage = "curl" | "python";

export function browserCapability(operation: string) {
  return ({ image_generation: "image", video_generation: "video" } as Record<string, string>)[operation] || operation;
}

const paths: Record<string, string> = {
  chat: "chat/completions", responses: "responses", embedding: "embeddings",
  image: "images/generations", image_edit: "images/edits", speech: "audio/speech",
  transcription: "audio/transcriptions", video: "videos",
};

export function sdkBaseURL(brandBaseURL: string, protocol: ExampleProtocol) {
  const base = brandBaseURL.trim().replace(/\/+$/, "");
  return protocol === "openai" ? base : base.replace(/\/v1(?:beta)?$/, "");
}

type ExampleRequest = {
  endpoint: string;
  body: Record<string, unknown>;
  apiKeyHeader: string;
  apiKeyPrefix?: string;
  headers?: Record<string, string>;
  outputFile?: string;
};

function exampleRequest(base: string, model: string, operation: string, protocol: ExampleProtocol, t: Translator): ExampleRequest {
  const greeting = t("你好");
  const messages = [{ role: "user", content: greeting }];

  switch (protocol) {
    case "anthropic":
      return {
        endpoint: `${base}/messages`,
        apiKeyHeader: "x-api-key",
        headers: { "anthropic-version": "2023-06-01" },
        body: { model, max_tokens: 1024, messages },
      };
    case "gemini":
      return {
        endpoint: `${base}/models/${encodeURIComponent(model)}:generateContent`,
        apiKeyHeader: "x-goog-api-key",
        body: operation === "image" || operation === "image_edit" ? {
          contents: [{ role: "user", parts: [
            { text: t("<你的描述>") },
            ...(operation === "image_edit" ? [{ inlineData: { mimeType:"image/png", data:"<BASE64_PNG>" } }] : []),
          ] }],
          generationConfig: { responseModalities: ["TEXT","IMAGE"] },
        } : { contents: [{ role: "user", parts: [{ text: greeting }] }] },
      };
    case "elevenlabs":
      return {
        endpoint: `${base}/text-to-speech/JBFqnCBsd6RMkjVDRZzb`,
        apiKeyHeader: "xi-api-key",
        body: { model_id: model, text: greeting },
        outputFile: "audio.mp3",
      };
    default: {
      let body: Record<string, unknown>;
      switch (operation) {
        case "chat": body = { model, messages }; break;
        case "responses":
        case "embedding": body = { model, input: greeting }; break;
        case "speech": body = { model, input: greeting, voice: t("<模型支持的音色>") }; break;
        default: body = { model, prompt: t("<你的描述>") };
      }
      return {
        endpoint: `${base}/${paths[operation] || "chat/completions"}`,
        apiKeyHeader: "Authorization",
        apiKeyPrefix: "Bearer ",
        body,
        outputFile: operation === "speech" ? "speech.bin" : undefined,
      };
    }
  }
}

function shellQuote(value: string) {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

function curlExample(endpoint: string, headers: string[], options: string[]) {
  const lines = [
    `curl ${shellQuote(endpoint)}`,
    ...headers.map(header => `  -H "${header}"`),
    '  -H "Idempotency-Key: $REQUEST_ID"',
    ...options,
  ];
  return `REQUEST_ID=$(uuidgen)\n${lines.join(" \\\n")}`;
}

function multipartExample(endpoint: string, model: string, operation: string, language: ExampleLanguage, t: Translator) {
  const edit = operation === "image_edit";
  const field = edit ? "image" : "file";
  const file = t(edit ? "<本地图片路径>" : "<本地音频路径>");
  const form = { model, ...(edit ? { prompt: t("<你的描述>") } : {}) };
  if (language === "curl") {
    const fields = Object.entries(form).map(([key, value]) => `  -F ${shellQuote(`${key}=${value}`)}`);
    return curlExample(endpoint, ["Authorization: Bearer $TOKENHUB_API_KEY"], [
      ...fields,
      `  -F ${shellQuote(`${field}=@${file}`)}`,
    ]);
  }
  return `import os
import uuid

import requests

with open(${JSON.stringify(file)}, "rb") as upload:
    response = requests.post(
        ${JSON.stringify(endpoint)},
        headers={
            "Authorization": "Bearer " + os.environ["TOKENHUB_API_KEY"],
            "Idempotency-Key": str(uuid.uuid4()),
        },
        data=${JSON.stringify(form)},
        files={${JSON.stringify(field)}: upload},
    )
    response.raise_for_status()
    print(response.json())`;
}

export function apiExample(
  brandBaseURL: string,
  modelID: string,
  operation: string,
  language: ExampleLanguage,
  locale: Locale = "zh",
  parameters: Record<string, unknown> = {},
  protocol: ExampleProtocol = "openai",
) {
  const sdkBase = sdkBaseURL(brandBaseURL, protocol);
  if (!sdkBase) return "";
  const base = protocol === "openai" ? sdkBase : `${sdkBase}/${protocol === "gemini" ? "v1beta" : "v1"}`;
  const t = (source: string) => translate(locale, source);
  operation = browserCapability(operation);
  if (protocol === "openai" && (operation === "transcription" || operation === "image_edit")) {
    return multipartExample(`${base}/${paths[operation]}`, modelID, operation, language, t);
  }
  const { endpoint, apiKeyHeader, apiKeyPrefix = "", headers, body, outputFile } = exampleRequest(base, modelID, operation, protocol, t);
  const payload = JSON.stringify({ ...body, ...parameters }, null, 2);
  const fixedHeaders = Object.entries({ "Content-Type": "application/json", ...headers });

  if (language === "curl") {
    return curlExample(endpoint, [
      `${apiKeyHeader}: ${apiKeyPrefix}$TOKENHUB_API_KEY`,
      ...fixedHeaders.map(([name, value]) => `${name}: ${value}`),
    ], [
      ...(protocol === "elevenlabs" && outputFile ? [`  --fail --output ${outputFile}`] : []),
      `  -d ${shellQuote(payload)}`,
    ]);
  }

  const authValue = `${apiKeyPrefix ? `${JSON.stringify(apiKeyPrefix)} + ` : ""}os.environ["TOKENHUB_API_KEY"]`;
  const headerLines = [
    `        "${apiKeyHeader}": ${authValue},`,
    ...fixedHeaders.map(([name, value]) => `        "${name}": "${value}",`),
    '        "Idempotency-Key": str(uuid.uuid4()),',
  ];
  const output = outputFile ? `with open("${outputFile}", "wb") as output:\n        output.write(response.read())` : "print(json.load(response))";
  return `${outputFile ? "" : "import json\n"}import os
import uuid
from urllib.request import Request, urlopen

body = r"""${payload}"""
request = Request(
    ${JSON.stringify(endpoint)},
    data=body.encode("utf-8"),
    headers={
${headerLines.join("\n")}
    },
)
with urlopen(request) as response:
    ${output}`;
}
