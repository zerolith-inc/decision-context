# `decision-context` Canonical Specification

This document defines the canonical cross-language behavior for `decision-context` across Go (`go/`), TypeScript (`ts/`), Python (`py/`), and Rust (`rust/`). Every language implementation MUST pass 100% of `spec/conformance/*.json`.

## Scope & Principles
- Focused, standalone OSS library for feeding structured context into System One decision models and routing on calibrated probabilities.
- Built-in providers: `inline` only, plus 1-function custom provider APIs (`defineProvider` / `NewProvider` / `@provider` / `fn_provider`). External I/O (HTTP/HTML, GitHub, databases, files, search) belongs in userland providers backed by idiomatic SDKs, not hand-rolled in core.
- Built-in model adapters: `system-one` (generic `POST {base}/v1/systemone`) + thin gateway presets (`typesafe`, `vercel`, `openrouter`, `orcarouter`) + `cloudflare` (Workers AI), plus `defineAdapter` for custom models or uncalibrated fallbacks (`calibrated: false`).
- Idiomatic runtime libraries per language rather than artificial zero-dependency plumbing:
  - Go: `github.com/cenkalti/backoff/v5`, `golang.org/x/sync` (`errgroup`)
  - TypeScript: `ky`, `zod` (pure Web Standard / ESM, no `node:*` imports)
  - Python: `httpx`, `pydantic`, `tenacity`
  - Rust: `reqwest`, `serde`, `tokio`, `sha2`, `thiserror`, `time`, `httpdate`, `backon` (+ optional `axum` feature)

---

## 1. Core Domain Types & Validation Invariants

### 1.1 Question Primitives (Shared-State Batching)
A request contains `questions: map<string, Question>`. Validation MUST fail before any model call if violated (HTTP `422`):
- Batch size: `1 <= len(questions) <= 100`.
- Every question key name must be non-empty (`len(name) > 0`).
- Three typed primitives:
  1. `noul`: Yes/No probability in `[0.0, 1.0]`.
     - Fields: `type: "noul"`, `instructions?: string | null`, `criteria?: { "true"?: string | null, "false"?: string | null } | null`, `thresholds?: ThresholdsOverride`.
     - Validation: at least one of `trim(instructions)`, `trim(criteria.true)`, or `trim(criteria.false)` must be non-empty. Standard helper `noul(instructions, opts?)` requires non-empty trimmed `instructions`.
  2. `choice`: 2 to 255 named options.
     - Fields: `type: "choice"`, `criteria: map<string, string | null>`, `instructions?: string | null`, `thresholds?: ThresholdsOverride`.
     - Validation: `2 <= len(criteria) <= 255`, and every option key is non-empty (`len(key) > 0`). Empty string criteria values in typed maps (e.g. Go `map[string]string`) serialize as `null` on the wire.
  3. `score`: 2 to 10 ordered levels (**lowest first**, index `0` lowest to `L-1` highest).
     - Fields: `type: "score"`, `criteria: string[]`, `instructions?: string | null`, `thresholds?: ThresholdsOverride`.
     - Validation: `2 <= len(criteria) <= 10`, and every level string is non-empty after trimming.
- Local `thresholds` on a question MUST be stripped before sending wire JSON to any model adapter.

### 1.2 Raw & Routed Answers
Model adapters return `RawAnswer`, discriminated by `type`:
- `noul`: `{ "type": "noul", "noul": number }` (`0.0..1.0`)
- `choice`: `{ "type": "choice", "choice": string, "probabilities": Record<string, number>, "confidence": number }`
- `score`: `{ "type": "score", "score": number, "probabilities": Record<string, number>, "confidence": number }` (probability keys MUST be 0-based index strings `"0" .. "{L-1}"`)
- `refusal`: `{ "type": "refusal", "reason"?: string }` (NEVER coerced to `false` or `0.0`)

After routing, each question produces a `RoutedAnswer`:
```json
{
  "status": "accepted | rejected | uncertain | refusal",
  "thresholds": { "accept": 0.8, "reject": 0.2 },
  "answer": { "...RawAnswer..." }
}
```

### 1.3 `ContextChunk`, `ProviderConfig`, Stats & Warnings
- `ContextChunk`: `{ id: string, content: string, metadata?: Record<string, string>, priority?: int32 | null }`. Empty/whitespace-only `id` is a provider error.
- `ProviderConfig`: `{ name: string (non-empty), priority: int32 (default 0), timeoutMs: uint64 (default 5000), required: bool (default false) }`.
- `ProviderStat`: `{ name, stage: 1 | 2, status: "ok" | "timeout" | "error", chunkCount: int, latencyMs: int (>= 0), error?: string | null }`.
- `ProviderWarning` (appended to `metadata.warnings` when a non-required provider fails or times out): `{ provider, stage: 1 | 2, code: "timeout" | "error", message }`.
- If a provider with `required: true` fails or times out, abort the run immediately with a required-provider error (HTTP `504` on timeout, `502` on other error).
- Parallel execution invariant: providers within a stage execute concurrently, but outputs and `providerStats` MUST preserve registration order (`0 .. N-1`).

---

## 2. Deterministic `state` Packer (`spec/conformance/state_packing.json`)

### 2.1 Character Length Unit
All length calculations and slices (`maxChars`, default `24000`, `< 1` is validation error `invalid_budget`) operate on **Unicode scalar values (code points)**:
- Go: `[]rune(s)` (normalize invalid UTF-8 with `strings.ToValidUTF8(s, "\uFFFD")`)
- TypeScript: `Array.from(s)`
- Python: `len(s)` / `s[:keep]`
- Rust: `s.chars().count()` / `s.chars().take(keep).collect::<String>()`

### 2.2 Deduplication & Deterministic Sort
Given providers in registration order (`providerIndex = 0, 1, ...`) and each provider's chunks (`chunkIndex = 0, 1, ...`):
1. `effectivePriority = chunk.priority ?? provider.priority` (provider priority defaults to `0`).
2. Deduplicate by `chunk.id`:
   - Keep the chunk with strictly higher `effectivePriority`.
   - On tie (`effectivePriority` equal), keep the earlier chunk by `(providerIndex ASC, chunkIndex ASC)`.
   - Discarded duplicates are NOT recorded in `includedChunks`, `truncatedChunks`, or `droppedChunks`.
3. Sort unique chunks by strict total order:
   `(effectivePriority DESC, providerIndex ASC, chunkIndex ASC)`.

### 2.3 Envelope Format & Line-Ending Normalization
1. `sanitizeHeader(s)`: replace `\r\n`, `\r`, and `\n` with a single space `' '`.
2. `normalizeBody(s)`: replace `\r\n` with `\n`, then standalone `\r` with `\n`.
3. `formatHeader(providerName, chunk)`:
   - First line: `"### [" + sanitizeHeader(providerName) + "] " + sanitizeHeader(chunk.id) + "\n"`
   - Metadata lines (only if `chunk.metadata` is non-empty): sort keys by Unicode code-point / UTF-8 byte ascending order, and append `sanitizeHeader(k) + ": " + sanitizeHeader(v) + "\n"` for each pair.
4. Chunk separator: `sep = (currentLen == 0) ? "" : "\n\n"`.

### 2.4 Exact Packing, Truncation, and Dropping Algorithm
Constant `TRUNCATION_SUFFIX = "\n...[truncated]"` (15 code points).
Initialize `state = ""`, `currentLen = 0`, `includedChunks = []`, `truncatedChunks = []`, `droppedChunks = []`.
For each sorted unique chunk:
1. `sep = "" if currentLen == 0 else "\n\n"`
2. `header = formatHeader(chunk.providerName, chunk)`
3. `body = normalizeBody(chunk.content)`
4. `avail = maxChars - currentLen`
5. `fullLen = cpLen(sep) + cpLen(header) + cpLen(body)`
6. If `fullLen <= avail`:
   - `state += sep + header + body`
   - `currentLen += fullLen`
   - `includedChunks.push(chunk.id)`
7. Else if `avail >= cpLen(sep) + cpLen(header) + 1 + 15`:
   - `keep = avail - cpLen(sep) - cpLen(header) - 15`
   - `state += sep + header + cpSlice(body, 0, keep) + "\n...[truncated]"`
   - `currentLen = maxChars`
   - `truncatedChunks.push(chunk.id)`
8. Else:
   - `droppedChunks.push(chunk.id)`
   - Continue loop (a later smaller chunk may still fit completely in remaining `avail`).

---

## 3. Confidence Router & 2-Stage Escalation (`routing.json`, `escalation.json`)

### 3.1 Thresholds
- Engine default: `{ accept: 0.8, reject: 0.2 }`.
- Resolution order per question:
  - `resolved.accept = question.thresholds?.accept ?? request.thresholds?.accept ?? engine.thresholds.accept`
  - `resolved.reject = question.thresholds?.reject ?? request.thresholds?.reject ?? engine.thresholds.reject`
- Validation (`invalid_thresholds`): `accept` and `reject` must be finite, `0.0 <= reject <= 1.0`, `0.0 <= accept <= 1.0`, and `reject <= accept`.

### 3.2 Routing Rules
- If `answer.type == "refusal"` -> `"refusal"` (always, regardless of thresholds).
- Otherwise extract scalar `v`:
  - `noul` -> `answer.noul`
  - `choice` -> `answer.confidence`
  - `score` -> `answer.confidence`
- Evaluate in order:
  1. If `v >= accept` -> `"accepted"`
  2. Else if `v <= reject` -> `"rejected"`
  3. Else -> `"uncertain"`

### 3.3 2-Stage Escalation
Config:
- `escalateProviders`: `Provider[]` (default `[]`)
- `escalateOn`: `DecisionStatus[]` (default `["uncertain", "refusal"]`)
- `reEvaluate`: `"unresolved" | "all"` (default `"unresolved"`)

Execution:
1. **Stage 1**: run `providers` concurrently (preserving order `0..N1-1`), pack `stage1State`, call `adapter.decide` with all questions, route all answers, record `stage1LatencyMs`.
2. **Trigger check**: `unresolvedNames = [q for q in questions if stage1Answers[q].status in escalateOn]`. If `len(escalateProviders) == 0` or `len(unresolvedNames) == 0`, return with `escalated = false`, `stage2LatencyMs = null`, final `stateStats = stage1StateStats`.
3. **Stage 2** (runs at most once):
   - Run `escalateProviders` concurrently (`stage: 2`), append stats/warnings in registration order.
   - Concatenate Stage 1 provider outputs (`0..N1-1`) + Stage 2 provider outputs (`N1..N1+N2-1`), re-pack with the same `maxChars` to obtain `stage2State` and final `stateStats`.
   - Select `stage2Questions`: `unresolvedNames` if `reEvaluate == "unresolved"`, or all questions if `reEvaluate == "all"`.
   - Call `adapter.decide` with `stage2State` and `stage2Questions`, route returned answers, and overwrite those keys in a copy of `stage1Answers`.
   - Aggregate `calibrated`: if all final answers come from Stage 2 (`reEvaluate == "all"` or `len(unresolvedNames) == len(questions)`), `calibrated = stage2.calibrated`; otherwise `calibrated = stage1.calibrated && stage2.calibrated`.
   - Record `escalated = true` and `stage2LatencyMs` (`>= 0`).

---

## 4. Offline `replay()` & `DecisionTrace` (`spec/conformance/replay.json`)

### 4.1 Canonical `inputHash` (SHA-256 Lowercase Hex)
Build canonical object:
```json
{
  "questions": {
    "<sorted questionName>": {
      "criteria": "...",
      "instructions": "... or null",
      "type": "noul | choice | score"
    }
  },
  "state": "<finalPackedState>"
}
```
Normalization rules per question type:
- `noul`: `{"criteria": {"false": string|null, "true": string|null} | null, "instructions": string|null, "type": "noul"}` (`criteria` is `null` if omitted/empty; if present, both `"false"` and `"true"` keys are included with `string | null`).
- `choice`: `{"criteria": {<codepoint-sorted option>: string|null}, "instructions": string|null, "type": "choice"}` (empty string normalized to `null`).
- `score`: `{"criteria": [string, ...], "instructions": string|null, "type": "score"}`.

Serialize as compact canonical UTF-8 JSON (no whitespace, all object keys sorted by UTF-8 byte / Unicode code-point order, NO HTML escaping of `<`, `>`, `&`, raw UTF-8 for non-ASCII characters). Hash UTF-8 bytes with SHA-256 -> 64-char lowercase hex.

### 4.2 `DecisionTrace` (ZDR Default)
Fields: `traceVersion` (`"0.1"`), `timestamp` (RFC 3339 UTC), `inputHash`, `model`, `calibrated`, `escalated`, `stateStats`, `providerStats`, `answers` (`map<string, RawAnswer>`), `latencyMs`, `stage1LatencyMs`, `stage2LatencyMs` (`int | null`).
Raw `state` MUST be omitted from JSON by default (`includeRawStateInTrace: false`). Only emit `"state"` when `includeRawStateInTrace: true`.

### 4.3 `replay(traces, thresholds)`
Validate `thresholds` per §3.1. Re-route every `trace.answers[qName]` per §3.2 with zero model calls.
Output `ReplayReport`:
- `thresholds`: `{ accept, reject }`
- `totalTraces`: total number of traces
- `uncalibratedTraces`: count of traces where `calibrated == false`
- `totalAnswers`: total count of routed answers across all traces
- `counts`: `{ accepted, rejected, uncertain, refusal }`
- `rates`: `{ accepted, rejected, uncertain, refusal }` (each `count / totalAnswers`, or `0.0` when `totalAnswers == 0`)
- `byQuestion`: map of `questionName -> { total, counts, rates }`

---

## 5. Model Adapters & Wire Protocols

### 5.1 Sanitization, Usage & Adapter Contract
Before sending text to a model, normalize invalid UTF-8 and replace control chars (`U+0000..U+001F` except `\n`, `\t`, `\r`, plus `U+007F..U+009F`, `U+FDD0..U+FDEF`, `U+FFFE`, `U+FFFF`) with `' '`.
Adapter contract (`defineAdapter`):
- Input: `{ state, questions (wire questions without local thresholds), model? }`
- Output: `{ model, calibrated, answers, usage?: { inputTokens?, outputTokens? } }`
- Usage normalization: normalize upstream `inputTokens ?? input_tokens ?? prompt_tokens` and `outputTokens ?? output_tokens ?? completion_tokens`.
- Missing any requested question key in response `answers` MUST fail with an adapter protocol error.
- Adapters MUST propagate upstream error details cleanly: on non-2xx HTTP responses, read up to `4 KiB` (UTF-8 boundary safe), extract JSON `error.message` / `errors[0].message` / `message` / `detail` (or trimmed plain text), and surface `AdapterError` formatted as `"HTTP {status}: {detail}"` (or `"HTTP {status}"` if empty).

### 5.2 Retry, Backoff + Jitter, `Retry-After`, Timeout & Cancellation
- Retryable: HTTP `408`, `429`, `500..599`, and transient transport/timeout errors (never retry caller cancellation or HTTP `400`, `401`, `403`, `404`, `422`).
- Defaults: `maxRetries = 2` (up to 3 total attempts), `backoffInitialMs = 500`, `backoffMaxMs = 5000`, `backoffJitter = 0.25`, `maxRetryAfterMs = 60000`, per-attempt timeout `10000` ms. All retry/backoff knobs are configurable in all four languages.
- `Retry-After` precedence:
  1. `retry-after-ms` header if finite `0 <= ms <= maxRetryAfterMs`
  2. `Retry-After` header if non-negative seconds (`s * 1000 <= maxRetryAfterMs`) or HTTP-date (`0 <= delta <= maxRetryAfterMs`)
  3. Bounded exponential backoff with jitter.
- Caller cancellation immediately aborts in-flight HTTP calls and backoff sleeps.

### 5.3 Built-in System One Adapters
- **`system-one`** (`calibrated: true`): generic System One adapter posting `{ model, state, questions }` to `POST {base}/v1/systemone`. Requires `apiKey` (`missing_api_key`) for default public endpoints; allows empty `apiKey` (omits `Authorization` header) when an explicit custom `baseUrl` is configured.
- Thin presets over `system-one`:
  - `typesafe`: default base `https://api.typesafe.ai` (env `TYPESAFE_BASE_URL`), env `TYPESAFE_API_KEY`, default model `jev-latest` (env `TYPESAFE_DEFAULT_MODEL`).
  - `vercel`: default base `https://ai-gateway.vercel.sh/typesafe`, env `AI_GATEWAY_API_KEY` / `VERCEL_AI_GATEWAY_API_KEY`, default model `jev-latest`.
  - `openrouter`: default base `https://openrouter.ai/api`, env `OPENROUTER_API_KEY`, default model `typesafe/jev-latest`.
  - `orcarouter`: default base `https://api.orcarouter.ai`, env `ORCAROUTER_API_KEY`, default model `typesafe/jev-latest`.
- **`cloudflare`** (`calibrated: true`): dedicated Cloudflare config holding `accountId` (required: `missing_account_id`, URL-escaped as a single path segment), default base `https://api.cloudflare.com/client/v4`, env `CLOUDFLARE_API_TOKEN` / `CLOUDFLARE_ACCOUNT_ID`, default model `@cf/typesafe/jev`, posting `{ state, questions }` to `POST {base}/accounts/{escapedAccountId}/ai/run/{model}` (preserving `/` in `{model}`). Unwraps `{ success, errors, result }` envelope; when `success == false`, returns an upstream `AdapterError` joining `errors` messages (NOT a protocol error).
- Custom / uncalibrated models: implement via `defineAdapter` (setting `calibrated: false` for uncalibrated LLMs) using the provider's official SDK.

URL normalization: trim trailing `/`; do not duplicate `/v1/systemone` if `baseUrl` already ends with it.
System One response normalization:
- `type == "refusal"` or `refusal == true` or non-empty string `refusal` -> `RefusalAnswer`.
- `noul`: clamp finite float to `[0.0, 1.0]`.
- `choice`: accept `probabilities` or `scores`; if `confidence` omitted/null, fill with `max(probabilities)` clamped to `[0.0, 1.0]`.
- `score`: map label keys matching `criteria[i]` to `"0" .. "{L-1}"` if returned as rubric strings; fill omitted/null `confidence` with `max(probabilities)` clamped to `[0.0, 1.0]`.

---

## 6. Providers (`inline` + Custom Provider API)
- Custom 1-function API:
  - TS: `defineProvider({ name, priority?, timeoutMs?, required?, fetch(input, { signal }) })`
  - Go: `NewProvider(ProviderConfig{Name, Priority, Timeout, Required}, ProviderFunc)`
  - Python: `@provider(name=..., priority=0, timeout_ms=5000, required=False)`
  - Rust: `Provider` trait + `fn_provider(ProviderConfig, closure)`
- Built-in `inline` provider: accepts a chunk array or key->value map (string values kept verbatim, structured values serialized as key-sorted formatted JSON). Default timeout `1000` ms.

---

## 7. HTTP `/v1/decisions` Endpoint Contract
- Helpers: TS `engine.toFetchHandler({ path? })`, Go `engine.Handler(opts...) http.Handler`, Python `engine.to_asgi(path="/v1/decisions")`, Rust `engine.router()` (`axum` feature).
- Default path: `POST /v1/decisions`.
- Unified error status & `error.code` contract (with non-empty descriptive `error.message`, never exposing secrets):
  - `404` -> `not_found`
  - `405` -> `method_not_allowed` (`Allow: POST` header required)
  - `413` -> `body_too_large` (body > 4 MiB)
  - `400` -> `invalid_json`
  - `422` -> `validation_error`
  - `504` -> `timeout`
  - `502` -> `upstream_error`
- Request JSON: `{ questions, chunks?, input?, model?, thresholds?, stateBudget? }`. Non-empty `chunks` are appended as Stage 1 provider `name: "request"`, `priority: 0`.
- Success (`200`): `{ model, calibrated, answers, metadata: { inputHash, escalated, latencyMs, stage1LatencyMs, stage2LatencyMs, stateStats, providerStats, warnings } }`.
- Error: `{ error: { code, message } }`.
