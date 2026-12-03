import { expect, it } from "vitest";
import { apiExample, sdkBaseURL } from "./customer-api-example";

const examples = [
  {
    protocol: "anthropic",
    operation: "responses",
    path: "/v1/messages",
    apiKeyHeader: "x-api-key",
    body: { model: "owner/model", max_tokens: 1024, messages: [{ role: "user", content: "你好" }] },
  },
  {
    protocol: "gemini",
    operation: "chat",
    path: "/v1beta/models/owner%2Fmodel:generateContent",
    apiKeyHeader: "x-goog-api-key",
    body: { contents: [{ role: "user", parts: [{ text: "你好" }] }] },
  },
  {
    protocol: "elevenlabs",
    operation: "speech",
    path: "/v1/text-to-speech/JBFqnCBsd6RMkjVDRZzb",
    apiKeyHeader: "xi-api-key",
    body: { model_id: "owner/model", text: "你好" },
  },
] as const;

it.each(examples)("generates $protocol requests in cURL and Python", ({ protocol, operation, path, apiKeyHeader, body }) => {
  const baseURL = "https://brand.example.test/edge/v1/";
  expect(sdkBaseURL(baseURL, protocol)).toBe("https://brand.example.test/edge");
  const curl = apiExample(baseURL, "owner/model", operation, "curl", "zh", {}, protocol);
  const python = apiExample(baseURL, "owner/model", operation, "python", "zh", {}, protocol);
  for (const code of [curl, python]) {
    expect(code).toContain("https://brand.example.test/edge" + path);
    expect(code).toContain("Idempotency-Key");
  }
  expect(curl).toContain(`-H "${apiKeyHeader}: $TOKENHUB_API_KEY"`);
  expect(curl).toContain("REQUEST_ID=$(uuidgen)");
  expect(curl).toContain('-H "Idempotency-Key: $REQUEST_ID"');
  expect(python).toContain(`"${apiKeyHeader}": os.environ["TOKENHUB_API_KEY"]`);
  expect(JSON.parse(curl.match(/-d '(.*)'$/s)![1])).toEqual(body);
  expect(JSON.parse(python.match(/body = r"""(.*?)"""/s)![1])).toEqual(body);

  if (protocol === "anthropic") {
    expect(curl).toContain("anthropic-version: 2023-06-01");
    expect(python).toContain('"anthropic-version": "2023-06-01"');
  }
  if (protocol === "elevenlabs") {
    expect(curl).toContain("--output audio.mp3");
    expect(python).toContain('with open("audio.mp3", "wb")');
  }
});
