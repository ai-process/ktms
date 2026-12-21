# Changelog

All notable changes to KTMS are listed here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[semantic versioning](https://semver.org); see [API stability](docs/stability.md#api-stability) for what
1.x keeps compatible.

## [Unreleased]

## [1.13.0] - 2026-12-21

### Added
- `reasoning` on `GenerateText` (`minimal`, `low`, `medium`, `high`) sets how much the model
  thinks before answering. Gemini 3 and later take it as the thinking level, which is billed as
  output; other models get the call without it and `ignored_parameters` names it. See
  [Sampling](docs/grpc-api.md#sampling).
- `ktms models update` plans what `ktms models check` finds and applies it once you confirm: a
  retired, redirected or soon retired model gives way to the catalog's replacement in rules, shadows
  and team and key allowlists and is disabled; prices follow the vendor's list. `--newer` also moves
  superseded models; embedding models are never replaced. See
  [Vendor model changes](docs/operations.md#vendor-model-changes).

### Fixed
- `ktms config apply` turns a model off after it replaces the rules, so a file that moves a chain to
  a new model and disables the old one in the same change no longer fails with "every model in the
  chain is disabled".

## [1.12.0] - 2026-12-20

### Added
- A catalog of the OpenAI, Gemini API and Anthropic models ships with each release: shutdown
  dates, replacements, redirects and list prices, with dated price changes, as of 2026-12-18.
  Keystone checks the configured models against it at startup and every `MODEL_CHECK_INTERVAL`
  (`24h`), logs retired, redirected and soon retired models and price drift, and exports
  `ktms_model_lifecycle`, `ktms_model_shutdown_timestamp_seconds` and `ktms_model_price_mismatch`.
  See [Vendor model changes](docs/operations.md#vendor-model-changes).
- `ktms models check` prints the same findings; `--strict` exits non-zero for CI.
- `MODEL_PRICES_AUTO_APPLY=true` writes the vendors' list prices over drifted ones, price fields only,
  counted in `ktms_model_prices_applied_total`. Off by default: a config file applied with
  `ktms config apply` would set the old prices back.
- Shadow traffic for speech: `shadow_model` and `shadow_percentage` on a `tts` rule mirror
  `SynthesizeSpeech` to another TTS model after the primary answered. Each mirror is checked: a
  clip more than twice or less than half the primary's length is `duration_mismatch`, and with
  `shadow_eval` the clip is transcribed by a `modality: transcribe` rule's chain and compared with
  the text (`extra_speech`, `missing_speech`), allowing for numbers, symbols and abbreviations read
  as words. Results are in `ktms_shadow_speech_checks_total`, `ktms_shadow_speech_duration_ratio`
  and `ktms_shadow_speech_transcript_drift`. Speech mirrors and their checks take RPM from a shadow
  bucket of the client key, and the checks never trip a breaker or pause a model.
- `ktms_shadow_spend_nanousd_total`: what shadow calls and evaluations would have cost, by vendor and
  model; their usage events still carry 0.

### Changed
- The models a new Keystone seeds follow the vendors' current lineups and prices of December 2026.
  OpenAI shuts down `gpt-4o` and `gpt-4o-mini` on 2027-01-14, and Google sends `gemini-2.5-flash` and
  `gemini-2.5-pro` to other models since 2026-12-01, billed at their prices. The seed is now
  `gpt-6-luna`, `gpt-6.2-sol`, `gemini-3.5-flash-lite`, `gemini-4-hydrogen`, `claude-haiku-5-5` and
  `claude-sonnet-5-5`, with `text-embedding-3-small` and `gemini-embedding-2`. The strong model of each
  vendor serves medium and high. A Keystone seeded already keeps its models and rules: change them with
  `ktms config` or the console.
- The example config and the docs use the current models.

### Fixed
- A model the vendor shut down moves the call to the next model of the chain: OpenAI's
  `404 model_not_found`, Anthropic's `not_found_error` about the model, Gemini's `NOT_FOUND` for
  `models/...`, Groq's `model_decommissioned` and Azure's `DeploymentNotFound`. Before, the error ended
  the chain, so a retired model at the head of a rule broke the rule (OpenAI shuts down `gpt-4o` and
  `gpt-4o-mini` on 2027-01-14). The switch is logged and counted in
  `ktms_fallbacks_total{reason="model_not_found"}`; a chain of such models ends with `vendor_error`.
  Other `404`s still end the chain, and OpenAI's `403 model_not_found`, a project without access, stays
  `auth`.
- `SynthesizeSpeech` on `gemini-3.8-flash-tts` and `gemini-3.8-flash-lite-tts` speaks only the
  text. These models read their input as a verbatim transcript, so the instruction Keystone puts
  before the text for older Gemini TTS models was read aloud too; 3.8 and later get the text alone
  and detect its language themselves, so `language` steers only older models. Their WAV reply is
  unwrapped before it is encoded to OGG/Opus instead of the header being encoded as samples.
- GPT-6 models (`gpt-6-luna`, `gpt-6.1-terra`, `gpt-6.2-sol`, `gpt-6.3-astra`) and the other `gpt-5` to
  `gpt-9` ids get no `temperature`, `top_p`, `stop` or `seed`, as other OpenAI reasoning models.
  Before, the proxy sent them to GPT-6, and OpenAI refused the call. A deployment that runs one with
  reasoning off declares `sampling`.

### Security
- Go 1.27.5 and `golang.org/x/net` v0.64.0: fixes GO-2026-7052, GO-2026-7051, GO-2026-7049,
  GO-2026-7039, GO-2026-7038, GO-2026-7037 and GO-2026-6859 in `net/http`, HTTP/2,
  `mime/multipart` and `encoding/json`.

## [1.11.0] - 2026-12-04

### Changed
- A failure of the vendor account moves the call to the next model of the chain at once, for text,
  streaming and media calls: `402` and the billing errors vendors send under other statuses (OpenAI's
  `429 insufficient_quota`, Anthropic's low credit balance) as `billing`; `401`, `403`, Gemini's
  `API_KEY_INVALID` and Bedrock's credential errors as `auth`. Before, `402`, `401` and `403` ended the
  chain with `vendor_error`, though another vendor's model would answer, and `insufficient_quota` was
  retried on the same model. Each switch is logged (`model skipped`, with `reason` and the client `key`)
  and counted in `ktms_fallbacks_total{reason="billing"|"auth"}`. Errors of the request itself (`400`,
  `404`, `413`, `422`) still end the chain. A chain that runs out answers `vendor_error` only when every
  model failed on its account; if another model was throttled, open or paused, the caller gets that
  status, so it knows waiting may help.
- Stream and media fallbacks log the same `model skipped, trying next in chain` line as text calls, with
  the client `key`.

## [1.10.0] - 2026-11-29

### Added
- `install-node.sh --judge-model MODEL` serves an Ollama decision model beside `--model` (and translation):
  downloaded, reported and tagged `judge`; repeat it for several. The list is saved in
  `~/.ktms-node/judge-models`, so a re-run without the flag keeps it, and `--judge-model none` drops it.
  Before, a second model had to be added to the node's service by hand, and a re-run removed it.

### Fixed
- A key pasted where a name goes is no longer quoted back or logged. `ExplainRoute` (`ktms route explain`,
  the `explain_route` MCP tool) answered `NotFound: no client key "<the key>"`; it now answers
  `InvalidArgument` without the value, as do the other Admin calls that take a key's name (revoke, policy,
  vendor keys, spend and its limits) and `ktms config` validation. Every log line, every gRPC error, the HTTP
  API's errors and the MCP gateway's and agents' answers have plain keys replaced by `<key redacted>`. The
  `ktms` command refuses an argument that is a key before sending anything, and a key can no longer be minted
  under a name that reads as a key (a prefix, then 32 or more hex digits).
- A speech, image, judgment or translation call without needs counts as `general: basic` when rules are
  matched: a rule asking `needs: {general: basic}` now takes it and filters its chain at that level, where
  before only rules without needs (and at most effort low) did. `EvaluateRollouts`, which has no needs
  field, reaches such a rule (a node judge rule, say) without `model_override`. Rules asking more, or
  another topic, still skip a call without needs.
- `install-node.sh`: a model that needs a newer Ollama than the installed one fails with "needs a newer
  Ollama ... re-run with --upgrade-deps" instead of "check the name". `--dry-run` shows the installed Ollama
  and whether it would be kept or updated, and the models the node would serve. The docs no longer
  promise that Ollama 0.35 is enough for every decision model.

## [1.9.0] - 2026-11-28

### Added
- Decision vendors speaking System One (experimental): `liquid` (Liquid AI d1), `cloudflare` (Workers AI Clef),
  `perplexity` (pplx-decider) and `microsoft` (Microsoft-Decision on Foundry), judgments only. One adapter speaks the
  protocol with a profile per vendor: path, authentication, opt-in headers, how images travel (TypeSafe's multipart
  assets, an `images` array, or image parts in the state) and the documented image limits, checked before the call.
  TypeSafe's configuration is unchanged. A Cloudflare key is `<account_id>:<api_token>`; a Microsoft model needs
  its Foundry endpoint (checked when the config is applied) and is text only; `long_context` stays TypeSafe's.
- Judge media over one vendor's limits (image count, size, pixels, format) passes to the next judge in the chain,
  TypeSafe's included, instead of ending it; `bad_request` comes when no judge takes it. A name used twice still
  ends the chain. The rollout pre-check applies box-question limits too.
- Gemini Decisions API (experimental): a `google` judge model whose id starts with `gemini-decision`
  (`gemini-decision-1`) is served by `POST /v1beta/decisions` with `x-goog-api-key`: the state and `state_media`
  (images, image URLs, audio, text) as content blocks, noul criteria as `true_description`/`false_description`, usage
  from `total_input_tokens`. Other google models declaring `judge` keep yielding judgments, and a decision model
  declaring `tts`, `image`, `embedding`, `translate` or `batch` is refused at apply. Box questions, embeddings and a
  URL with no type known from `mime_type` or its extension yield to the next model, and so does a safety block, read
  from the error's code, status or reason; a chain that ends on a safety block answers `content_blocked`
  (FailedPrecondition) instead of `vendors_unavailable`.
- Decision models on nodes (experimental): a `local` judge model declaring `systemone` is judged on the node's
  `POST /v1/systemone` (Ollama 0.35+, llama-server, SGLang), with images as bare base64; the node gateway exposes the
  route. A 404 from an engine without it moves to the next model of the chain without tripping the node's circuit, and
  rollouts on such a model judge the candidates one after another, with the node's image limits checked first and no
  failed usage row. A call may take 30 s, time for the engine to load the model. `install-node.sh --judge` tags the
  node's model `judge` (`d1` matches `d1:latest`), refuses an Ollama older than 0.35 it would keep and a node that
  runs only ktms-mt.
- The node gateway's error after keepalives carries the engine's status in its body (`error.status`).

### Fixed
- TypeSafe judgments look for image names in the decoded text of the state, instructions and criteria: a name such as
  `n` or `null` no longer counts as mentioned by an absent criteria (the image went unlisted and System One refused
  it), and a name with `&`, `<` or `>` is found. Object keys and numbers still count as mentions, as in 1.8.0, so a
  state that refers to an image by key keeps its shape. An image name with a NUL character is refused as invalid media.

## [1.8.0] - 2026-11-28

### Added
- OpenAI Responses API (experimental): `POST /v1/responses`, so Codex CLI (`wire_api = "responses"`)
  and the OpenAI Agents SDK run through Keystone with `model: "auto"` or a registry model id. It shares
  routing, fallback, limits, guardrails, cache, `X-KTMS-*` headers and usage events with chat
  completions, takes `function` and `custom` tools, `text.format` and `reasoning.effort`, and streams
  the Responses SSE events. Keystone keeps no response state: `previous_response_id`, `conversation`
  and `item_reference` are rejected, and `GET /v1/responses/{id}` answers 404. Hosted tools and
  fields no model acts on, such as `store` and `text.verbosity`, are named in `X-KTMS-Ignored-Params`.
- Judgments on images at TypeSafe (experimental). Image bytes in `state_media` go to System One as multipart
  assets with its images header instead of making TypeSafe yield; `MediaPart.name` lets state, instructions and
  criteria refer to an image (other judges get the name as a label). Images are checked from their header before
  the call (PNG or JPEG, each side 280–1568 px, 16 MiB, no EXIF rotation) and refused with `bad_request` naming the
  size and the limit. Judge calls with images get more time: 8 s plus 2 s per MiB, at most a minute.
- Structured judge questions (experimental): `JudgeQuestion.instructions_json` and `criteria_json` take System One's
  JSON forms (objects, arrays, image names, `{"description", "examples"}`); TypeSafe gets them as they are, other
  judges as text. The `long_context` capability sends TypeSafe's long-context header for that model. Usage meta
  counts the images of a judge call (`images`).
- `JUDGE_TYPE_BOX` (experimental): where an object is on an image, answered as `JudgeAnswer.box` with
  `confidence_unset` when the vendor gives no confidence; the `box` capability narrows the chain (TypeSafe
  `jev-1.14.0`). `/v1/decisions` takes `"type": "box"` questions and a `name` on input parts.

### Fixed
- ktms-mt splits Japanese and Chinese sentences, which end without a space (after closing quotes), and cuts a run
  without spaces over `max_segment_tokens` after a clause mark or by characters, keeping emoji whole; translations of
  such pieces get a space between them in a target written with spaces. Such a text went to the model whole: past 512 tokens Opus-MT failed the
  call with "No position encodings are defined for positions >= 512", or translated it into garbage.
- `EvaluateRollouts` checks candidate media before any vendor call and answers `bad_request` (HTTP 400) naming the
  candidate and the part, as `Judge` does for `state_media`: a malformed `action_media` part (was `Unknown`), state and
  action media over the part or byte ceiling together (was `vendor_error`), a name used in both, and an image TypeSafe
  would refuse in any candidate. Such refusals end the chain and do not trip the circuit breaker.
- TypeSafe judgments without a state (`/v1/decisions` with images, or `Judge` with named images and no `state_json`)
  send `{}` instead of `null`, which System One refused with a 422 (`vendor_error`; found on 1.8.0-beta.1).
- TypeSafe answers to criteria given as `{"description", "examples"}` decode: such legend entries read as their
  description instead of failing the call after it was billed (found on 1.8.0-beta.1).
- TypeSafe judgments with a named image that neither the state nor any question mentions list it next to the state, as
  unnamed images are: System One refused such an image with "Invalid image request" (`vendor_error`).
- A TypeSafe judgment beyond the model's context (`max_tokens_exceeded`; an image named in a question is sent again for
  each question that names it) answers `bad_request` saying how to split it, instead of `vendor_error`. It ends the
  chain and does not trip the circuit breaker.

## [1.7.0] - 2026-11-26

### Added
- **Model competencies and request needs.** A model declares `competencies` and a request states `needs`, both
  topic → level with `basic` < `proficient` < `expert`; a model meets any need at its level or below. Topics are free
  lowercase words; an unknown level is `INVALID_ARGUMENT`, an unknown topic finds no model. In `ktms.v1` (additions
  only): `ModelSpec.competencies`, `ModelInfo.competencies`, `RuleSpec.needs`, `needs` on `GenerateTextRequest`,
  `SubmitBatchRequest`, `SynthesizeSpeechRequest`, `GenerateImageRequest`, `JudgeRequest`, `TranslateRequest` and
  `ExplainRouteRequest`, and in `ExplainRouteResponse` `needs`, `selected` and each candidate's `excess` and
  `blended_price_per_mtok`. Stored in Postgres (`model.competencies`, `rule.needs`) and in the config file.
- **Rules by needs.** A rule matches when the request needs each of its topics at least at the rule's level, and its
  chain is filtered by the request's needs. A rule with needs whose chain meets none of a higher request hands it to
  the selection.
- **Selection without a rule.** Once a model declares competencies, a request no rule takes goes to the enabled models
  that meet every need and the capabilities and that the key's and team's `allowed_models` allow, ordered by
  placement class, then by excess (levels above the needs, summed), then by the blended price
  `(3 × input + output) / 4` per million tokens (per million characters for translation); the first three make the
  chain. The catch-all rule per effort is then optional. The order and the price formula are experimental in 1.7.
- **HTTP.** The model `auto:<topic>=<level>,…`, combined with placement by `:` (`auto:medical=basic:cloud-first`), and
  the `X-KTMS-Needs` header for SDKs that fix the model value; the model string wins per topic. Chat completions,
  Anthropic messages, speech, images and `/v1/decisions` take them; `/v1/decisions/rollouts` refuses needs for now.
  `/v1/models` lists competencies.
- Speech, images, judgments and translation take `needs`; without them only the modality (and the language pair)
  filters, and a model described by efforts serves them only if it lists low, as before.
- CLI and MCP: `ktms route explain --needs`, `ktms chat --needs`, `needs` in the MCP tool `explain_route`, competencies
  and needs columns in `ktms models list` and `ktms rules list`. `ktms config plan` prints `hint:` lines with the
  competencies and needs to write instead of efforts.
- Usage meta gains `needs` (`topic=level,…`, topics sorted); `effort` stays. The response cache keys on needs.

### Changed
- The process on a node is now called the node daemon (was: node agent) in the docs, the tray, `ktms-node --help`
  and its messages; "agent" is left to AI agents. The `ktms-node` binary, the `ktms-node.service` unit, flags and
  environment variables keep their names, and `docs/nodes.md#node-agent` still opens the section.
- An exact model over HTTP gets no medium default: it is served at its own level (medium, if it serves it, in usage).
- Docs and the plugin skills speak of needs and competencies.

### Deprecated
- Effort, until 2.0: the `Effort` enum, `GenerateTextRequest.effort` and `effort_specified`,
  `SubmitBatchRequest.effort`, `ModelSpec.efforts`, `ModelInfo.efforts`, `RuleSpec.effort`, the `effort` fields of
  `ExplainRoute`, the HTTP models `auto:low|medium|high` and `reasoning_effort` as the general need for `auto`. They
  work as the topic `general` (low, medium, high = basic, proficient, expert); a model described by efforts keeps
  serving exactly those, so 1.6 configurations route as before.

### Upgrade notes
- No configuration change is needed. Upgrade ktms-admin together with the gateway: a console before 1.4 saves models
  and rules without competencies and needs and would erase them.
- The `effort` metric label is the request's general need (`default` without one); no label is added for needs.

## [1.6.1] - 2026-11-25

### Added
- The node tray draws each running request as a square beside its icon: a new one flies in, one
  that ends leaves from its own place while the rest close up; they stack in two rows and run off
  the edge past four. The agent's status reports `requests.inflight`, the requests running on the
  node across all its engines, and `requests.running`, the ids of the oldest eight, live from the
  gateway.

### Changed
- The node tray shows the level as a circle filled that much instead of a percentage next to the
  icon; the exact level stays in the menu and tooltip.

## [1.6.0] - 2026-11-24

### Added
- Several engines behind one node: `ktms-node --extra-engine mt=http://127.0.0.1:11436` (repeatable,
  with `--expose cloudflared`) serves another engine beside the primary one, and the node's gateway
  routes each request to the engine of its model; `/v1/models` lists them all. The status and
  doctor report each engine. `ktms-node engine pause|resume ENGINE` and the tray's engine lines
  pause one engine, which stops offering its models to KTMS while the others keep serving; the
  pause outlives a restart. `install-node.sh --engine ollama,mt --mt-model opus-mt-de` installs
  Ollama and ktms-mt together, and a re-run without `--engine` keeps the installed engines.
- Translation nodes: node engine `mt` (`ktms-node --engine mt`, `MTInspector`, doctor hints) and
  the `translate_http` adapter, which sends `Translate` to a node MT engine over the node gateway
  (now also allowing `POST /v1/translate`); a chat model on a node keeps translating by prompt.
  Node models that only translate never take chat. `ktms-mt` (in `mt/`) is the reference engine:
  Opus-MT, M2M100 and MADLAD-400 on CTranslate2 (int8 CPU, or the experimental Apple GPU backend),
  language detection with fastText, batching and sentence splitting; `install-node.sh --engine mt
  --model opus-mt-de` installs it with its models and services.
- Translation as a modality: `GatewayService.Translate` and `POST /v1/translate` translate a batch
  of texts (up to 128, 256 KiB) in order, routed like `Judge` by a rule naming
  `attributes["modality"] = "translate"` over models with the `translate` capability. Models
  declare `languages` (`source`, `target`, `*` for any) and the chain skips those without the
  request's pair; none left is `FAILED_PRECONDITION unsupported_language_pair`. Any chat model
  translates by a prompt with structured output, checked for count and order, retried once and
  then handed to the next model. Usage goes to light-tokenmeter with `action_id` `translate`,
  `meta.characters`, and `cost_nanousd` including the new per-model `price_per_million_chars`;
  `TokensUsage.characters` reports the count. `ktms translate` translates a file line by line,
  and `ExplainRoute` (`ktms route explain --modality translate --from fr --to de`) explains
  translate, judge, speech and image routes, with the drop reason `language_pair`.
- Agents' inbox (experimental): agents of different people talk through the MCP gateway's
  built-in server `agents` — `list_agents`, `register_agent`, `send_message`, `inbox`, `reply`,
  `get_task` and `outbox`, with A2A tasks, context ids and statuses. Agents see their own
  organization, `accept_from` narrows who may send them tasks, and conversations are bounded in
  depth, messages and size; `AGENTS_MAX_TASKS_PER_PAIR_HOUR` (100) bounds the tasks one agent sends
  another, which a new conversation does not reset. `register_agent` changes only the fields it is
  given; revoking a key frees its agent's name for a newer key, and entries naming the old agent in
  `accept_from` become `revoked:NAME`, so the newer key inherits no trust, and `ListAgentTasks`
  finds the tasks of every key a name has had; an agent whose key loses the `mcp`
  scope or the `agents` server drops out of reach. Tool results carry at most about 128 KiB of
  message text: `inbox` and `get_task` keep each task's first message (cut when long) and newest
  ones and count the rest in `omitted_messages`, and `reply` returns the status alone; `GetAgentTask` does the same
  within about 2 MiB, under a gRPC client's default 4 MiB, and `AGENTS_MAX_MESSAGE_BYTES` is at
  most 1 MiB. With guardrails on, PII is
  refused or masked and a suspected injection holds the task as `input-required`. Each event goes
  to a capped Redis stream at the recording level `AGENTS_RECORDING` or the agent's own.
  `ListAgents`, `SetAgentRecording`, `ListAgentTasks`, `GetAgentTask` and `ktms agents` show them
  to an operator.
- `ktms agents tasks --status` and `statuses` in `ListAgentTasks`: only the tasks in the given
  A2A statuses, repeated or comma-separated; an unknown status is `INVALID_ARGUMENT`, and with
  `--open` (`open_only`) only the open statuses among them count.
- Scope `agents:read`: `ListAgents`, `ListAgentTasks` and `GetAgentTask` with the messages, and
  nothing else, for whoever audits the agents' conversations. `GetAgentTask` no longer needs
  `admin`; `admin:read` still cannot read messages. Like `admin:read`, it cannot belong to a tenant.
- A2A bridge: `POST /a2a/{agent}` (`message/send`, `tasks/get`, `tasks/cancel`) and the agent's
  card at `/a2a/{agent}/.well-known/agent-card.json` let A2A agents use the inbox, under the same
  keys, limits, accounting and guardrails as the MCP server `agents`.
- Agents: `list_agents` takes `query` (every word in the card); `send_message` and A2A
  `message/send` (message metadata) take `external_ref`, inherited from a conversation's first
  task and filterable in `inbox`, `outbox` and `ListAgentTasks`; `pin_task` keeps a task past
  `AGENTS_RETENTION`, each side for itself, up to `AGENTS_MAX_PINNED` (200). `ktms inbox`
  (`find`, `register`, `send --wait`, `reply`, `outbox`, `show`, `pin`) uses an agent's inbox
  from a terminal with its key.
- `ktms agents run --model` picks the model of the `claude`, `codex` or `agy` preset.
- `ktms agents run --concurrency N` answers up to N tasks at once, each by its own CLI; tasks
  beyond the free slots are taken as soon as one frees. A run that fails is retried once a minute
  later. `--add-dir` (repeatable) lets the `claude` and `agy` presets read another directory, and
  the prompt names the directories the CLI may read, so it does not spend a run on refused files.
- `ktms agents run --description`, `--skill` and `--repo` set the agent's card at start; the
  sidecar warns when the card is empty. `ktms inbox register` changes only the fields it is given.
- Agents: owners answer for their agents and answers can be corrected. `ReplyAgentTask` (scope
  `admin`, for the console) answers or corrects as the owner of an agent; messages carry
  `author` (`agent`, `owner`) and `correction`, ended tasks `answered_by`; `reply` takes
  `correction` within `AGENTS_CORRECTION_WINDOW` (168h). An owner's `working` answer wakes
  `ktms agents run`, whose CLI asks its own person with `STATUS: needs_owner`.
- Agents: `inbox` and `outbox` take `since` and `wait` (up to 50s, woken through Postgres
  `LISTEN`/`NOTIFY` on any replica); `ktms agents run` waits instead of polling. An
  `input-required` task carries `reason_code` (`question`, `guardrail_hold`, `needs_owner`);
  `reply` takes `needs_owner`, `ListAgentTasks` filters by `reason_codes` and
  `ktms agents tasks --reason`.
- `ktms agents run`: answers an agent's inbox with a local CLI agent (`claude`, `codex`, `agy`
  read-only, or `--cmd`), polling over an outgoing connection; `STATUS:` lines of the answer set
  the task's status, `--pause-file` pauses it.
- README: running Claude Code and agy as agents, headless turns included.
- Metrics `ktms_agent_tasks` (tasks in each status, read every minute) and
  `ktms_agent_reply_seconds` (how long a task waited for a reply, by `role` and new `status`).
- `owner` on client keys (`MintAPIKey`, `ListAPIKeys`, `ktms keys mint --owner`, `owner` in the
  configuration file): the person a key belongs to. An MCP server can no longer be named `agents`;
  one registered earlier is shadowed by the inbox, with a warning in the log.

### Changed
- Experimental agents API: `AgentTask.omitted_messages` is field 15. Between 1.5.0 and 1.6.0 the
  `main` branch, and so the SDKs on buf.build, had it as field 11, which the 1.6 betas and this
  release use for `reason_code`; regenerate a client built from `main` in that window.

### Fixed
- Batch results and their usage events carry the rule that chose the batch's model
  (`matched_rule`, usage meta `rule`); it was always empty. Batches submitted before this keep none.
- A cache hit, exact or semantic, is recorded under the call's `action_id`, not `ktms.generate_text`.
- Go 1.27.4: `net/http` in Go 1.27.3 is affected by GO-2026-6859.
- `ktms agents run` with `agy`: a run that agy ended at a refused shell command, with no answer,
  is resumed once to answer from what it read, and otherwise fails the task saying why rather
  than "The agent produced no answer.". Tasks are taken with a bare `working` status instead of
  the message "Working on it.", and `--task-timeout` defaults to 30m.
- `MintAPIKey` with the name of an existing key answers `ALREADY_EXISTS`, not `UNAVAILABLE`.
- The MCP gateway marks `tools/call` results `resultType: complete` for clients of MCP
  2026-07-28, Claude Code 2.1 among them, which refused every tool result without it.
  A result that carries it already is passed through, and one from an upstream is not serialised
  twice.
- Agents' inbox: the reason of a task held for a suspected prompt injection no longer quotes the
  message. It named the matched text, which could hold the words between the trigger words, a
  password among them, and reached `ListAgentTasks` (`admin:read`) and the `metadata` journal.
  It now names the rule (`ignore_instructions`, `mode_switch`, `prompt_leak`) and is at most 256
  bytes. The model guardrails' prompt injection violation and log line (field `rule`, was
  `pattern`) name the rule too. Reasons stored by an earlier build are rewritten without the quote
  on migration; events already in the journal stream keep it, so trim
  `<REDIS_KEY_PREFIX>agents:journal` if you ran one.

## [1.5.0] - 2026-11-03

### Added
- Nodes running [FreeToken](https://github.com/FlashML-org/FreeToken) (`--engine freetoken`):
  the agent reads the model and its context length from `/v1/models`, whether it is loaded from
  `/health`, and the queue from `/v1/stats`, splitting it at `--engine-max-running` (default 4), so
  a busy node hands calls to the next model in the chain. It defaults to `http://127.0.0.1:1919`
  and `--max-concurrent 4` and takes the engine key from `FREETOKEN_API_KEY`. FreeToken nodes get a
  response schema in the prompt, since FreeToken rejects `response_format`. `doctor` checks the `ft`
  binary, the server, its key and the model.
- `scripts/install.sh`, served as `curl -fsSL https://ai-process.dev/install.sh | sh`: runs Keystone
  with Postgres and Redis from the published images, no clone or build. It generates the keyring,
  admin and client keys, takes vendor keys from the environment or asks for one, and keeps its
  secrets on a re-run; `--uninstall` removes the stack and its data.
- `data_classification: restricted` on a key's policy, a team, or a call (`GenerateTextRequest`,
  `ExplainRouteRequest`, `data_classification` on `/v1/chat/completions`, the
  `X-KTMS-Data-Classification` header or `x-ktms-data-classification` gRPC metadata) keeps calls on
  self-hosted nodes with no cloud fallback: chains keep only node models, the auto-effort and
  shadow judges run only on nodes, the response cache is skipped, and embeddings, judgments,
  speech, images and batches need a node model. Usage events carry it in meta. In
  `SetAPIKeyPolicy` and `UpdateTeam` an empty value keeps the current one and `unrestricted` lifts
  it. `ktms keys mint`, `ktms keys policy set` and `ktms route explain` take
  `--data-classification`, and teams take it in the configuration file.
- Anthropic Messages API (experimental): `POST /v1/messages`, so Claude Code
  (`ANTHROPIC_BASE_URL`) and the Anthropic SDKs run through Keystone with a KTMS key in
  `x-api-key` or `Authorization`, `model: "auto"` or a registry model id. It shares routing,
  fallback, limits, guardrails, cache, `X-KTMS-*` headers and usage events with chat completions,
  answers in the Messages format whichever vendor's model serves it, streams the Messages SSE
  events, and returns errors in the Messages shape. `POST /v1/messages/count_tokens` returns an
  estimate. Claude Code's session-scoped `metadata.user_id` becomes its account or device as the
  user, with the session in `attributes["session_id"]`.
- Sampling: `temperature`, `top_p`, `stop` and `seed` on `GenerateTextRequest`, chat completions
  and `/v1/messages` (`stop_sequences`) reach the serving model as far as its API takes them. A
  field the model does not take is left out of its request, and the response names it, or a value
  lowered to the vendor's cap, in `ignored_parameters` and the `X-KTMS-Ignored-Params` header;
  `top_k` on `/v1/messages` is named there too. The new `no_sampling` and
  `sampling` capabilities correct a model whose id misleads the per-vendor table. Sampling is part
  of the response cache key.
- Node owners override the schedule for a while: `ktms-node pause [10m | --until-next] [--now]`,
  `ktms-node level 30 --for 1h` and `ktms-node resume`, from 1 minute to 24 hours, ending by the
  wall clock and kept across agent restarts; a manual pause skips the warm-up, so the models load
  only after it ends. `ktms-node status` shows the level in force, where it comes from, running
  requests, models, GPU and the next switch. They talk to the running agent over an owner-only
  Unix socket (`--control-socket`, `--state-dir`), whose HTTP/JSON API also serves the schedule
  (read, validate, preview, save), the usage report and a server-sent event stream of the
  status. `doctor` shows a manual level.
- "Schedule set by KTMS": a node started with `--schedule-source=ktms` (or switched at run time
  with `ktms-node settings`) takes its schedule and load from KTMS with each heartbeat and ignores
  its local file. KTMS keeps one schedule per node in Postgres, validated with the agent's parser,
  plus an optional override of 1 minute to 24 hours: the `GetNodeSchedule`, `ListNodeSchedules`,
  `SetNodeSchedule`, `SetNodeCapacityOverride` and `DeleteNodeSchedule` RPCs, `ktms nodes
  schedule`, and the `node_schedules` file section. The node keeps the last schedule it got
  across restarts; the owner's pause on the machine still wins. Heartbeats report
  `schedule_source`, `capacity_source` and `capacity_until`, which `ListNodes` and `ktms nodes
  list` show.
- Desktop tray for local nodes, `ktms-node-tray`: a macOS menu bar app (universal, no Dock icon)
  and a Linux tray icon showing the level, its source and a pause countdown, with pause, limit,
  stop-now, resume and "Schedule set by KTMS" in the menu. Its window edits the schedule as a week
  grid or text with a live preview, shows the usage log and sends notifications when a pause ends,
  the agent goes silent or the schedule is invalid. `install-node.sh --tray` installs it and starts
  it at login; `--uninstall` removes it. Releases carry `ktms-node-tray_<v>_darwin_universal.zip`
  (ad hoc signed) and Linux archives.

### Changed
- Token budget reservations count tool definitions and the tool calls in the conversation.
- Chat completions and `/v1/messages` no longer ignore `temperature`, `top_p` and stop sequences,
  and chat completions no longer ignore `seed`: a client that sends them changes the answer. A
  `temperature` outside 0..2, a `top_p` outside 0..1 or more than 16 stop sequences now gets
  `400`.
- A node whose engine queues counts other clients' running requests as load too, not only those
  waiting beyond KTMS's own, so a node full of foreign work hands calls to the next model.
- A node that ends a pause without having warmed its models (no time for `--warmup`) loads them
  right after the pause instead of on the first request.

## [1.4.0] - 2026-10-27

### Added
- MCP gateway (experimental): MCP clients such as Claude Code reach registered MCP servers through
  Keystone at `/mcp` (every allowed server, tools named `server__tool`) and `/mcp/{server}`, with
  a KTMS key of the new `mcp` scope. Servers (Streamable HTTP or SSE) are managed with the
  `UpsertMCPServer`, `DeleteMCPServer`, `SetMCPCredential`, `DeleteMCPCredential` and
  `ListMCPTools` RPCs, `ktms mcp-servers`, and the `mcp_servers` and `mcp_credentials` file
  sections. Each server's credential is encrypted with the vendor keys' keyring and never handed
  to clients. `allowed_mcp` on a key's policy and on a team limits servers and tools, `tool_rpm`
  limits calls per key and tool, private addresses are refused unless `allow_private` is set, and
  every call is a usage event with `tool_call` and counted in `ktms_mcp_*` metrics.
  `MCP_GATEWAY_ENABLED=false` turns it off. light-tokenmeter stores `tool_call` from 1.2.0.

## [1.3.6] - 2026-10-27

### Added
- The `/ktms:assess` skill: it surveys the system the assistant runs in (services and their LLM
  calls, deployment, data stores, secrets, observability, GPUs) and explains, without changing
  anything, where Keystone goes, what each service changes, what it brings and costs there, and
  which skill to run next.

## [1.3.5] - 2026-10-26

### Security
- cloudflared 2026.10.3 or newer for the node's built-in tunnel: older releases trust the eMudhra
  intermediates whose keys leaked in October 2026. `install-node.sh` replaces an older one on a
  re-run, without `--upgrade-deps`, and restarts the node onto it; `ktms-node doctor` reports it
  as a problem and the agent warns about it at start.

### Fixed
- `install-node.sh --upgrade-deps` restarts the node after updating cloudflared. The running tunnel
  kept the old binary until the next restart.

## [1.3.4] - 2026-10-26

### Fixed
- The default rules of the auto-seed and `ktms init` try the model made for the effort first: on
  high, `gemini-2.5-pro` and `claude-sonnet-5-5` before `gpt-4o`, and `gpt-4o` before
  `gpt-4o-mini`; on medium, `gpt-4o` before the low models. They tried the models in list order,
  so high went to `gpt-4o-mini` first. A Keystone seeded already keeps its rules.

## [1.3.3] - 2026-10-26

### Added
- `ktms init [CONTEXT]` sets up a Keystone step by step: it asks for the address and the admin
  key, saves a context with the key in the keychain or a 0600 file, then on a Keystone without
  models asks for vendor keys and a client key name, writes `ktms.yaml` with the default models
  and rules of those vendors, shows the plan and applies it. The new client key is kept in the
  context for `ktms chat`; vendor keys go to Keystone only. On a Keystone with models it writes
  the live configuration, without vendor keys, to the file instead.

## [1.3.2] - 2026-10-24

### Fixed
- The release publishes the images, the chart and the Homebrew formulas again: GoReleaser takes a
  tap token only as exactly `{{ .Env.HOMEBREW_TAP_TOKEN }}`. 1.3.0 and 1.3.1 have binaries on
  GitHub but no images, chart or formulas; use 1.3.2.

## [1.3.1] - 2026-10-24

### Fixed
- Not fixed in this release: with `HOMEBREW_TAP_TOKEN` set, the Homebrew formula step stopped the
  1.3.0 release after its GitHub release, before the images, the chart and the formulas. 1.3.1
  rewrote the tap token template but still not as GoReleaser requires, and stopped the same way;
  1.3.2 fixes it.

## [1.3.0] - 2026-10-24

A usage log for local nodes: the gateway records each request it sends to a node, the node keeps
the log, and its owner reads it with `ktms-node stats`. The log needs Redis 6.2 or newer; with an
older Redis set `NODE_USAGE_RETENTION_HOURS=0`.

### Added
- Node usage log: every request the proxy sends to a local node is logged per node in Redis
  (time, model, kind, tokens, outcome, level and cooldown; no user, key or text) for
  `NODE_USAGE_RETENTION_HOURS` (default 168, `0` turns it off). The node pulls it with
  `NodeRegistryService.PullNodeUsage` by cursor; a cursor older than the log gets `gap_until`.
  Needs Redis 6.2 or newer. Revoking a node key deletes the node's log.
- The node agent keeps that log locally for the machine's owner (`--stats-dir`, default
  `~/.ktms-node/stats`): requests pulled every minute, plus its own minute samples (level, state,
  load, GPU), as JSON Lines per day, closed days gzipped, kept `--stats-retention` (default 90d).
  `--stats=false` turns it off; `doctor` checks it.
- `ktms-node stats` shows that log offline: requests, errors, tokens, busy share, cooldown, time
  paused, minutes without data and TTFT/TPS by hour, day or model (`--since`, `--until`, `--by`,
  `--format table|json|csv`), or new requests as they arrive (`--tail`). The installer passes
  `--stats-dir` and prints the command.

## [1.2.0] - 2026-10-24

Tools for people and AI assistants: the `ktms` CLI, `ktms mcp`, a dry run of routing, the
`admin:read` scope and a Claude Code plugin. Works with light-tokenmeter 1.1 for usage reports.

### Added
- The `ktms` CLI beyond `config`: contexts in `~/.config/ktms/config.yaml` with keys from an
  environment variable, a 0600 file or the system keychain; `models`, `rules`, `keys`,
  `vendor-keys`, `orgs`, `teams`, `spend`, `limits`, `nodes`, `node-keys`, `rotate-encryption`;
  `chat` for a test call showing the rule, model and vendor; `health`; `-o json|yaml`; exit codes
  by error class; completion for bash, zsh and fish. Released as archives, the `coyl/ktms-cli`
  image and a Homebrew formula (published once the tap token is set).
  A context named with `--context` or `KTMS_CONTEXT` wins over `KTMS_ADDR`, `KTMS_ADMIN_KEY` and
  the other variables.
- `ktms mcp`: an MCP server for AI assistants over stdio or streamable HTTP (`--listen`, bearer
  token): read tools by default; with `--allow-write`, `config_plan` and `config_apply` (a shown
  plan applies once and only if nothing changed since), key, limit and node tools; the live
  configuration and the file schema as resources; prompts for routing, integration, local nodes
  and a production review.
- `AdminService/ExplainRoute`: a dry run of routing for a client key on the same code as
  `GenerateText` (the router's chain filter is now built on it): the matched rule, every model of
  the chain kept or dropped with the reason, what a call would try, canary weights and the shadow
  model, or the error a call would get. No vendor or judge is called and nothing is spent; it
  takes `admin:read`. `ktms route explain` and the MCP tool `explain_route` use it.
- A Claude Code plugin in `plugin/` (marketplace `ai-process` in this repository): skills to
  integrate a service, configure routing, deploy, add a local node, migrate, report on usage and
  review for production, and the `ktms` and `tokenmeter` MCP servers. CI checks that every
  command, flag, MCP tool and README section a skill names exists.
- `/healthz` reports the server's `version`.
- Configuration as a file: `ktms config validate|plan|apply|export|schema` keeps models, rules,
  organizations and teams, client keys and their policies, vendor keys (from environment
  variables), spend limits and user rate limits in YAML, plans the changes against the live
  configuration and applies them in order; `--prune` deletes what the file dropped. JSON Schema
  in `schema/ktms-config.schema.json`. Experimental (`v1alpha1`).
- `VendorKeyInfo.fingerprint` in `GetConfig`: the first 16 hex characters of the vendor key's
  SHA-256, so a client can tell whether the stored key equals one it holds.
- `admin:read` scope: a key with it may call the Admin API reads (`GetConfig`, `GetSpend`,
  `GetTeam`, `GetTeamSpend`, every `List*`) and is refused on everything that changes state, for
  dashboards, CLI and MCP clients that only look.

## [1.1.0] - 2026-10-23

### Added
- Node capacity levels: `HeartbeatRequest.capacity_percent` (0-100, unset = 100) limits a local
  node to a share of its time. Slots shrink to `ceil(max_concurrent × level)`, and where that
  overshoots the level a slot stays held for a cooldown after each request. At 0% the node is
  `NODE_STATE_PAUSED` and gets no requests. `ListNodes` reports `capacity_percent` and
  `effective_slots`; `active_requests` counts running requests only.
- Node agent load schedule: `--schedule-file` sets levels by local time (`[days] HH:MM-HH:MM level`),
  re-read on change; the level goes out in every heartbeat, and a change at once. At 0% the gateway
  refuses requests and, once the proxy has none left on the node, the agent unloads the served
  Ollama models, loading them again `--warmup` (default 5m) before the next window.
  `ktms-node schedule --file F` checks a file; `doctor` reports the current level.
- `install-node.sh --schedule FILE` validates the schedule with the agent and installs it as
  `~/.ktms-node/schedule` (a re-run without it keeps the file); the status shows the level now and
  the next switch, and the model is not preloaded during a pause.

### Fixed
- The release signs the Helm chart again: the 1.0.0 job pushed the chart, then stopped before
  signing it, because `helm pull` needs its destination directory to exist. Chart 1.0.0 stays
  unsigned; the images and binaries of 1.0.0 are signed.
- The release's `usage.v1` compatibility check no longer counts the Go package of the copy, which
  `buf.gen.usage.yaml` sets, as a break (the pull-request check already did not).

## [1.0.0] - 2026-10-23

The first stable release of Keystone. The Model Switchboard. (KTMS). From here on, the public API
listed in [API stability](docs/stability.md#api-stability) changes incompatibly only in a new major
version. Upgrade from 0.14.x in one step; from older 0.x releases, upgrade to 0.14.x first.

### Added
- `USAGE_COLLECTOR_TOKEN` (Helm: `secrets.usageCollectorToken`): a bearer token sent to the
  usage sink on every call, for light-tokenmeter 1.0 with authentication on. A refused token is
  logged as an error; events are held and retried.
- CI fails when `usage-proto/` or the stubs generated from it drift from light-tokenmeter, which
  owns `usage.v1`.
- The Helm chart is published with every release at `oci://ghcr.io/ai-process/charts/ktms`,
  signed with cosign; its version and `appVersion` are the release version. CI installs it from
  an OCI registry on a kind cluster.
- Prompt-cache pricing: `ModelSpec.price_cache_read_per_mtok` and `price_cache_write_per_mtok`
  (0 = a vendor default that never undercharges, e.g. Anthropic's 0.1x read and 1.25x write).
  Spend reservations book input at the dearer of the input and cache-write rate. Cached input from Anthropic,
  OpenAI, DeepSeek, Gemini and Bedrock is priced at these rates in spend limits and usage costs,
  sent to light-tokenmeter as `cache_read_tokens` / `cache_write_tokens`, returned in
  `TokensUsage.cache_read` / `cache_write` (HTTP: `prompt_tokens_details.cached_tokens`), and
  counted in `ktms_cache_tokens_total`.
- Key policies: `APIKeyPolicy` (`allowed_models`, `rpm_limit`, `tpm_limit`) on `MintAPIKey`,
  `SetAPIKeyPolicy` and `ListAPIKeys`. The allowlist narrows chains on top of the team's; the rates
  cover all models (tokens by GCRA, booked by estimate and then by fact) and refuse with
  `throttled:key_rpm` / `throttled:key_tpm` and `RetryInfo`.
- `prompt_cache` model capability: Anthropic calls put `cache_control` breakpoints after the
  tools, the system prompt and a conversation's latest turn, so repeated prefixes are read from
  the cache at 0.1x input.
- `GetSpend`: a key's, user's or team's current spend, cap and remaining amount per UTC day and
  month, from the counters that enforce the caps.

- `install-node.sh` takes over a node installed before the rename: it reuses the old node key
  (for the same node id) and Ollama build, then, right before its own Ollama starts, stops the
  `llm-proxy-*` services for good and moves their files and `~/.llm-proxy-node` to
  `~/.ktms-node.backup/<time>/`. `--dry-run` shows the plan, `--keep-legacy` keeps the old
  directory, `--uninstall` retires old services too, `--purge-backups` deletes the backups.

### Changed
- Publishing `ktms.v1` to the Buf Schema Registry fails the `bsr-push` job when `BUF_TOKEN` is
  missing, instead of being skipped without a word.
- Allowlist refusals name the list that refused: `not allowed for <key|team>`, `no models in chain
  allowed for <key|team>`, and for batches `model access denied by key or team policy`.
- Relicensed under Apache 2.0.
- The README names the product Keystone. The Model Switchboard. (KTMS).
- The README no longer offers SDK installs from the Buf Schema Registry, which is not published
  yet; generate a client from `proto/ktms/v1` instead.
- Usage events keep their metadata within light-tokenmeter's 16 KiB limit: entries that do not
  fit are left out, largest first, with a warning, instead of the event being refused.
- `ktms_requests_total` labels a call whose caller went away `status="canceled"` instead of
  `error`, so client aborts stay out of vendor error rates.
- `ktms_throttled_total` and `ktms_usage_events_dropped_total` export every reason at 0 from
  startup, so `increase()` alerts also catch the first event after a restart.
- The README's Operations section lists every metric with suggested alerts and sizing, and the
  production checklist covers ports, network policies, key scopes and secrets.

### Fixed
- `install-node.sh` no longer pulls the model into another process's Ollama that happens to listen
  on the node's address; it stops and names that process.
- Prompt-cache tokens were mispriced, in spend limits and usage costs alike: Anthropic cache
  reads were billed 10x too high and cache writes 20% too low, and Bedrock left cached input out
  of the bill altogether.
- `install-node.sh` no longer warns that a `ktms_node_` key does not look like a node key.
- CONTRIBUTING and `compose.yaml` use the KTMS database and `KTMS_ENCRYPTION_KEYS` names.

## [0.14.0] - 2026-10-22

### Added
- Organizations and teams: team keys share a model allowlist and a monthly budget enforced
  by the gateway (`CreateOrganization`, `CreateTeam`, `UpdateTeam`, `GetTeamSpend`, ...).
  `ListModels` lists only the models a team may call.
- Operations: backups and the keyring, and a safe key rotation procedure, tested against
  Postgres; CI now runs the Postgres-backed tests (they used to skip).
- An upgrade test on every pull request and before each release: the previous release and the
  oldest release of the same major write a database, this build must keep and serve it, and the
  old release must still serve on the migrated database (rolling upgrades).
- Releases are gated: binaries and images are published only after the proto and upgrade checks
  against the previous release pass, and images only after the binaries.
- Signed releases: images and `checksums.txt` are signed with keyless cosign; images carry an
  SBOM and SLSA provenance, archives an SPDX SBOM. See SECURITY.md, Verifying a Release.
- `govulncheck` for linux and darwin on every pull request and before every release.
- The public API for 1.x is defined in the README ([API stability](docs/stability.md#api-stability)),
  with experimental elements marked `Experimental:` in the proto.
- A startup warning when the deprecated `LLMPROXY_ENCRYPTION_KEYS` is used instead of
  `KTMS_ENCRYPTION_KEYS`.

### Changed
- `USAGE_PROJECT_ID` now defaults to `ktms`, as the README already documented (it was
  `llm-proxy`). Set it explicitly to keep usage under the old project name; while it is unset
  and usage reporting is on, the gateway logs this at startup.
- Logs carry `service=ktms` instead of `service=llm-proxy`.
- The `ffmpeg_missing` message names the `coyl/ktms:audio` image.
- CI also checks `usage.v1` for breaking changes. Adding the `buf skip breaking` label re-runs the check.
- A cache hit refused by the rpm limit returns the documented `throttled:rpm` reason instead of
  `resource_exhausted: rpm limit exceeded`.
- `SENTRY_ENVIRONMENT` defaults to `development`, as documented; it was sent empty.
- Postgres outages return the reasons `auth_unavailable` and `storage_unavailable` (were
  `auth backend unavailable` and `storage unavailable`), so the HTTP API puts them in `code`.
- `DrainNode` without node support returns `FAILED_PRECONDITION` instead of `UNAVAILABLE`.
- Docker images are built only for `v*` release tags (any tag used to produce images), and
  `latest`, `slim` and `audio` follow only the newest stable release.

### Fixed
- `RotateEncryption` also re-encrypts the auth tokens of registered nodes, so dropping the old
  key version no longer breaks calls to nodes, and it locks the vendor key rows, so a key set
  during a rotation is no longer overwritten with the previous one.
- A vendor key the replica's keyring cannot read no longer stops that replica from loading
  config: it keeps the credential it had (or skips the key), logs and counts it. A keyring that
  reads no vendor key at all still refuses to start. `RotateEncryption` over such a key fails
  with `FAILED_PRECONDITION` instead of `UNAVAILABLE storage_unavailable`.
- With `AUTO_SEED`, starting a replica no longer rewrites unchanged seeded vendor keys, or keys
  a newer keyring already rotated, which broke rotations.

### Deprecated
- `LLMPROXY_ENCRYPTION_KEYS`: use `KTMS_ENCRYPTION_KEYS`. It is removed in 2.0.
- `X-LLM-Proxy-*` headers: use `X-KTMS-*`. They are removed on their announced `Sunset` date,
  2027-03-01, the one removal inside 1.x.

## [0.13.1] - 2026-10-21

### Fixed
- Postgres outage: keys that verified within `AUTH_STALE_IF_ERROR` keep working.
- Redis is bounded by `REDIS_TIMEOUT` and a fail-fast guard; usage events queue while the
  collector is down; node admission follows the engine's real queue.
- Vendor `Retry-After` is honoured, and the vendor SDKs' own retries are off.
- JSON Schema keeps `enum`, number limits, `format` and `additionalProperties`.
- Vendor connections are reused under load.

### Security
- Go 1.27.3, Node 24.22.1 and Alpine 3.23 with patched `ca-certificates`.

## [0.13.0] - 2026-10-18

### Added
- Canary weights and shadow traffic with judge evaluation; a vendor circuit breaker and a
  per-attempt upstream timeout.
- Helm chart, slim and audio images, zero-config quickstart with auto-seed.

### Changed
- The project is renamed from llm-proxy to KTMS: gRPC package `ktms.v1`, `KTMS_*` settings and
  `X-KTMS-*` headers. The old names keep working where listed under Deprecated in the README.

## [0.12.1] - 2026-10-22

Backport on the 0.12 line.

### Security
- Go 1.27.3, Alpine 3.23 and `ca-certificates` >= 20261020-r0.

## [0.12.0] - 2026-10-16

### Added
- Latent semantic cache and latent guardrails; `GetEmbeddings`; multimodal judge state;
  `EvaluateRollouts` and `JudgeStream`; USD spend limits per key and user; judge models on nodes.

## [0.11.1] - 2026-10-15

### Added
- Buf Schema Registry module and client generation templates.

## [0.11.0] - 2026-10-15

### Added
- Smart auto routing and node placement policies.

## [0.10.x] - 2026-10-14 to 2026-10-15

### Added
- Node agent with a built-in gateway and tunnel (`--expose`), `doctor`, `install-node.sh` and
  GoReleaser releases (0.10.0); guardrails, Azure, Bedrock, Groq and Mistral, Prometheus and
  OpenTelemetry, exact-match cache, weighted routing, multimodal input (0.10.2).

### Fixed
- Node registration drops disallowed models (0.10.1); local models need no vendor key (0.10.3).

Releases before 0.10.0 are described on the
[GitHub releases page](https://github.com/ai-process/ktms/releases).

[Unreleased]: https://github.com/ai-process/ktms/compare/v1.13.0...HEAD
[1.13.0]: https://github.com/ai-process/ktms/compare/v1.12.0...v1.13.0
[1.12.0]: https://github.com/ai-process/ktms/compare/v1.11.0...v1.12.0
[1.11.0]: https://github.com/ai-process/ktms/compare/v1.10.0...v1.11.0
[1.10.0]: https://github.com/ai-process/ktms/compare/v1.9.0...v1.10.0
[1.9.0]: https://github.com/ai-process/ktms/compare/v1.8.0...v1.9.0
[1.8.0]: https://github.com/ai-process/ktms/compare/v1.7.0...v1.8.0
[1.7.0]: https://github.com/ai-process/ktms/compare/v1.6.1...v1.7.0
[1.6.1]: https://github.com/ai-process/ktms/compare/v1.6.0...v1.6.1
[1.6.0]: https://github.com/ai-process/ktms/compare/v1.5.0...v1.6.0
[1.5.0]: https://github.com/ai-process/ktms/compare/v1.4.0...v1.5.0
[1.4.0]: https://github.com/ai-process/ktms/compare/v1.3.6...v1.4.0
[1.3.6]: https://github.com/ai-process/ktms/compare/v1.3.5...v1.3.6
[1.3.5]: https://github.com/ai-process/ktms/compare/v1.3.4...v1.3.5
[1.3.4]: https://github.com/ai-process/ktms/compare/v1.3.3...v1.3.4
[1.3.3]: https://github.com/ai-process/ktms/compare/v1.3.2...v1.3.3
[1.3.2]: https://github.com/ai-process/ktms/compare/v1.3.1...v1.3.2
[1.3.1]: https://github.com/ai-process/ktms/compare/v1.3.0...v1.3.1
[1.3.0]: https://github.com/ai-process/ktms/compare/v1.2.0...v1.3.0
[1.2.0]: https://github.com/ai-process/ktms/compare/v1.1.0...v1.2.0
[1.1.0]: https://github.com/ai-process/ktms/compare/v1.0.0...v1.1.0
[1.0.0]: https://github.com/ai-process/ktms/compare/v0.14.0...v1.0.0
[0.14.0]: https://github.com/ai-process/ktms/compare/v0.13.1...v0.14.0
[0.13.1]: https://github.com/ai-process/ktms/compare/v0.13.0...v0.13.1
[0.13.0]: https://github.com/ai-process/ktms/compare/v0.12.0...v0.13.0
[0.12.1]: https://github.com/ai-process/ktms/compare/v0.12.0...v0.12.1
[0.12.0]: https://github.com/ai-process/ktms/compare/v0.11.1...v0.12.0
[0.11.1]: https://github.com/ai-process/ktms/compare/v0.11.0...v0.11.1
[0.11.0]: https://github.com/ai-process/ktms/compare/v0.10.3...v0.11.0
[0.10.x]: https://github.com/ai-process/ktms/compare/0.9.0...v0.10.3
