# Decisions – Multi-Provider for CLIProxyAPI

Use **OpenRouter**, **DecisionsAPI.pro** or an **OpenAI Decisions-compatible** endpoint at `POST /v1/decisions`. Ask `predicate`, `choice` or `score` questions, not Chat Completions. CLIProxyAPI handles client authentication and usage. Multiple providers require v1.1.0 or later. The plugin ID remains `openrouter-decisions` so existing installations keep working.

## Restrict an OpenRouter key

1. [Create a dedicated API key](https://openrouter.ai/settings/keys) in your workspace. Set a spending cap if needed.
2. In [Guardrails](https://openrouter.ai/workspaces/default/guardrails) → **New Guardrail** → **Model allowlist**, choose only **Jev Latest** (`~typesafe/jev-latest`), or select every model you want this key to use. An empty list allows all models.
3. Save, then **assign the key** under **API Keys**. [Check eligibility](https://openrouter.ai/docs/guides/features/guardrails) before use. For another selection, create a separate key and guardrail.

## Install

Use plugin-enabled CLIProxyAPI 8.1.39 or later on Linux (glibc amd64/arm64) or Windows (amd64). Install **Decisions – Multi-Provider** from the store if listed, or check your [release ZIP](https://github.com/ZepiGit/cpa-decisions-plugin/releases/latest) against `checksums.txt` and extract the library into `plugins.dir`. Set a client key in `access.api-keys` and merge this into `config.yaml`:

```yaml
plugins:
  enabled: true
  dir: plugins
  configs:
    openrouter-decisions: { enabled: true }
```

## Configure providers

Create one JSON file per key in `oauth.auth-dir` (default `~/.cli-proxy-api`, owner-only permissions). Use distinct model IDs across providers to avoid CPA rotating between them.

**[OpenRouter](https://openrouter.ai/api/v1/models?output_modalities=decisions)** (default):

```json
{"type":"openrouter-decisions","api_key":"YOUR_OPENROUTER_KEY","models":["~typesafe/jev-latest"]}
```

**[DecisionsAPI.pro](https://decisionsapi.pro/docs)** ([get a key](https://decisionsapi.pro/api-keys)):

```json
{"type":"openrouter-decisions","base_url":"https://decisionsapi.pro/api/v1/decisions","api_key":"YOUR_DECISIONSAPI_KEY","models":["gpt-6-luna"],"model_aliases":[{"name":"gpt-6-luna","alias":"decisions-luna","fork":false}]}
```

The alias keeps Luna separate from chat models named `gpt-6-luna`. Both services register only listed IDs available in the key's Decisions catalog. No wildcards or model fallbacks. Latest aliases can change and incur charges. Keep `:free` for free variants.

**Other OpenAI Decisions-compatible services** (HTTPS API root or full `/decisions` URL, Bearer auth, `input` + `questions` array → `answers` array):

```json
{"type":"openrouter-decisions","base_url":"https://judge.example/v1","api_key":"YOUR_KEY","models":["your-decision-model"],"image_models":["your-decision-model"]}
```

For custom URLs, verify model access yourself: the plugin trusts your explicit `models` list, not a mixed chat catalog. Omit `image_models` for text only. Never put a provider URL or key in client requests. Restart CLIProxyAPI and check `/v1/models`.

## Use

Send your **CLIProxyAPI client key**, never the upstream key. Substitute `decisions-luna` to use DecisionsAPI.pro:

```sh
curl http://127.0.0.1:8317/v1/decisions \
  -H "Authorization: Bearer $CPA_KEY" -H 'Content-Type: application/json' \
  -d '{"model":"~typesafe/jev-latest","input":"The build passed.","questions":[{"name":"passed","type":"predicate","instructions":"Did the build pass?"}]}'
```

Read `answers[0].probability`. Use up to 32 questions. For images put inline `input_image` parts directly in the `input` array (PNG/JPEG; WebP outside Jev). DecisionsAPI.pro accepts up to four images, 50 choices or 10 score levels. The plugin uses `HTTPS_PROXY`, not CPA proxy settings.

**OpenAI format subset:** Text or user messages with `input_text` and inline `input_image` parts (`auto`, `low`, `high`), text instructions only. No hosted URLs, tool items, `input_json` or other roles. Only `model`, `input` and `questions` are forwarded, not safety identifiers or cache settings.

**[Raven](https://docs.langchain.com/langsmith/trajectory-model-openrouter):** Add `langchain/raven-1:free` to the guardrail and credential `models`. Send a trajectory as `input` (messages including tool calls and results), not a string. Use 1–10 questions and no images. Evidence stays on each answer. The free endpoint currently limits prompts to 16,000 tokens; the announced free period ends 2027-01-01 00:00 UTC.

**Optional System One:** Run `systemone` from the ZIP beside CLIProxyAPI (defaults: Jev Latest only, `-proxy http://127.0.0.1:8317`; use `-models '~typesafe/jev-latest,decisions-luna'` for both). Point OMP or DeskDive at `http://127.0.0.1:8318/v1/systemone` with the same client key. Send `state` and a named `questions` object, e.g. `{"passed":{"type":"noul","instructions":"Did the build pass?"}}`. Jev accepts inline PNG/JPEG screenshots and [assets](https://openrouter.ai/docs/guides/community/multimodal-decisions). OpenAI-compatible endpoints translate `noul`, `choice` and `score` with text instructions; structured state is encoded as JSON text and image assets are labeled inline. Keep the adapter on loopback.
