# OpenRouter Decisions for CLIProxyAPI

Use [OpenRouter decision models](https://openrouter.ai/api/v1/models?output_modalities=decisions) at `POST /v1/decisions`, not Chat Completions. Ask `predicate`, `choice` or `score` questions. CLIProxyAPI handles client authentication and usage.

## Restrict an OpenRouter key

1. [Create a dedicated API key](https://openrouter.ai/settings/keys) in your workspace. Set a spending cap if needed.
2. In [Guardrails](https://openrouter.ai/workspaces/default/guardrails) → **New Guardrail** → **Model allowlist**, choose only **Jev Latest** (`~typesafe/jev-latest`), or select every model you want this key to use. An empty list allows all models.
3. Save, then **assign the key** under **API Keys**. [Check eligibility](https://openrouter.ai/docs/guides/features/guardrails) before use. For another selection, create a separate key and guardrail.

## Install

Use plugin-enabled CLIProxyAPI 8.1.39 or later on Linux (glibc amd64/arm64) or Windows (amd64). Install **OpenRouter Decisions** from the store if listed, or check your [release ZIP](https://github.com/ZepiGit/cpa-plugin-openrouter-decisions/releases/latest) against `checksums.txt` and extract the library into `plugins.dir`. Set a client key in `access.api-keys` and merge this into `config.yaml`:

```yaml
plugins:
  enabled: true
  dir: plugins
  configs:
    openrouter-decisions: { enabled: true }
```

Create `openrouter-decisions.json` in `oauth.auth-dir` (default `~/.cli-proxy-api`, owner-only permissions). Use one file per key, with the exact IDs you want to expose:

```json
{"type":"openrouter-decisions","api_key":"YOUR_OPENROUTER_KEY","models":["~typesafe/jev-latest"]}
```

Restart CLIProxyAPI and check `/v1/models`. Only listed IDs in the key's Decisions catalog are registered. No wildcards or fallback models. Latest aliases can change and incur charges. Keep `:free` when selecting a free variant. When migrating from the Jev-only plugin, change the credential `type`, add `models` and disable the old plugin for that ID.

## Use

Send your **CLIProxyAPI client key**, never the OpenRouter key:

```sh
curl http://127.0.0.1:8317/v1/decisions \
  -H "Authorization: Bearer $CPA_KEY" -H 'Content-Type: application/json' \
  -d '{"model":"~typesafe/jev-latest","input":"The build passed.","questions":[{"name":"passed","type":"predicate","instructions":"Did the build pass?"}]}'
```

Read `answers[0].probability`. Use up to 32 questions. For multimodal models, put inline media parts directly in the `input` array. The plugin uses `HTTPS_PROXY`, not CPA proxy settings.

**[Raven](https://docs.langchain.com/langsmith/trajectory-model-openrouter):** Add `langchain/raven-1:free` to the guardrail and credential `models`. Send a trajectory as `input` (messages including tool calls and results), not a string. Use 1–10 questions and no images. Evidence stays on each answer. The free endpoint currently limits prompts to 16,000 tokens; the announced free period ends 2027-01-01 00:00 UTC.

**Optional System One:** Run `systemone` from the ZIP beside CLIProxyAPI (defaults: Jev Latest only, `-proxy http://127.0.0.1:8317`; use `-models id1,id2` to change the list). Point OMP or DeskDive at `http://127.0.0.1:8318/v1/systemone` with the same client key. Send `state` and a named `questions` object, e.g. `{"passed":{"type":"noul","instructions":"Did the build pass?"}}`. Jev accepts inline PNG/JPEG screenshots and [assets](https://openrouter.ai/docs/guides/community/multimodal-decisions). Keep the adapter on loopback; reverse-proxy only that path for remote clients.
