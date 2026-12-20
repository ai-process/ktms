# Operations

**The problem.** A gateway in front of every LLM call must not become the outage. Its dependencies
fail, its counters drift, and a lost encryption key loses every vendor key.

**The approach.** Keystone keeps serving when a dependency fails: limits and accounting fail open,
known keys keep working, and routing serves from the last good snapshot. What fails open is counted
in metrics, so you alert on it instead of finding out from the bill.

<p align="center"><img src="img/operations-dependencies.svg" alt="Keystone keeps serving when Postgres is down (known keys keep working, config from the last snapshot), when Redis is down (limits fail open, caches miss, node models skipped), when light-tokenmeter is down (events queued and retried) and when a vendor is down (retry, breaker, next model); every dependency failure counts in ktms_dependency_errors_total" width="860"></p>

**Contents:** [Glossary](#glossary) · [Daily operations](#daily-operations) ·
[Backups](#backups-and-the-encryption-keyring) · [When a dependency fails](#when-a-dependency-fails) ·
[Metrics and alerts](#metrics-and-alerts) · [Sizing](#sizing)

## Glossary

| Term | Meaning |
| --- | --- |
| **Fail open** | A dependency is down and the call goes through anyway, unmetered. |
| **Fail closed** | A dependency is down and the call is refused. Only spend limits can be set to this. |
| **Snapshot** | The validated configuration each replica routes from, reloaded every `ROUTING_RELOAD_SECONDS`. |
| **Keyring** | `KTMS_ENCRYPTION_KEYS`; it is not in the database and must be backed up apart. |

## Daily operations

| Topic | How |
| --- | --- |
| Health | `GET :8080/healthz` (process up, with its `version`) and `GET :8080/readyz` (database reachable). |
| Logs | Structured JSON (zerolog). Vendor keys, client keys and the keyring are never logged. |
| Config changes | All replicas pick them up within `ROUTING_RELOAD_SECONDS`; the replica that handled the admin call at once. |
| Upgrades | Migrations run at startup under a database advisory lock, so rolling deploys are safe. Roll forward with a newer image tag; see [Upgrading](stability.md#upgrading). |
| Shutdown | On SIGTERM, calls in flight get `SHUTDOWN_TIMEOUT` to finish. |
| Vendor model changes | `ktms models check`, and the daily check in the logs and metrics; see [Vendor model changes](#vendor-model-changes). |

## Vendor model changes

Vendors shut models down, send one model's id to another and change prices. Each release of
Keystone carries a catalog of the OpenAI, Gemini API and Anthropic models, with the shutdown dates,
replacements, redirects and list prices their docs state on the catalog date. Keystone checks the
configured models against it at startup and every `MODEL_CHECK_INTERVAL` (a day).

| Finding | Severity | What to do |
| --- | --- | --- |
| `retired` | error | The vendor shut the model down, and calls to it fail. Replace it in its rules. |
| `redirected` | warning | The vendor answers with another model, billed at that model's prices. Switch to the target, or at least take its prices. |
| `shutdown_soon` | warning | The shutdown is within `MODEL_SHUTDOWN_WARN_DAYS` (90). Replace the model before then. |
| `price_mismatch` | warning | Prices differ from the vendor's list, so spend limits and usage reports are off. |
| `price_change` | info | The vendor announced new prices within `MODEL_SHUTDOWN_WARN_DAYS`. |
| `deprecated`, `superseded`, `unknown` | info | A later shutdown, a newer model, or an id the catalog does not list (fine for fine-tuned and custom models). |

- `ktms models check` prints the findings; `--strict` exits non-zero on errors and warnings, for CI.
  The command checks against the catalog of its own version.
- `ktms models update` plans the fixes and applies them once you confirm, as `ktms config apply`
  does. A retired, redirected or soon retired model gives way to the catalog's replacement in every
  rule chain and shadow, and in team and key allowlists, and is then disabled. A replacement not
  configured yet is added with the old model's settings and its own list prices. Prices of the other
  models follow the vendor's list. `--newer` also moves `superseded` models, `--days` sets how soon
  a shutdown must be, `--dry-run` only prints the plan. It never replaces an embedding model, since
  the new model's vectors need a re-embedding, and leaves per-model user rate limits to you. If you
  keep the configuration in a file, `ktms config export` afterwards brings it up to date.
- The server logs errors and warnings once per check and exports `ktms_model_lifecycle`,
  `ktms_model_shutdown_timestamp_seconds` and `ktms_model_price_mismatch`.
- With `MODEL_PRICES_AUTO_APPLY=true` the check writes the vendor's list prices over drifted ones,
  logs each change and counts it in `ktms_model_prices_applied_total`. It touches only the price
  fields the vendor states. Leave it off when you keep prices in a file applied with
  `ktms config apply`, or have negotiated prices: the file would set the old prices back.
- Prices by prompt length (OpenAI over 272K tokens, Claude Haiku 5.5 over 100K) are not modelled.
- Not checked: disabled models, models with their own `endpoint` (a gateway or proxy with its own
  prices), and models served through Azure, Bedrock, Vertex AI or a local node, which keep their own
  schedules.
- The check runs again a minute past midnight UTC on the day a price change or a shutdown takes
  effect. During a rolling upgrade, two versions with different catalogs may each write their
  prices until the old replicas are gone.

## Backups and the encryption keyring

| What | Holds | Back up? |
| --- | --- | --- |
| **Postgres** | Client keys (as hashes), vendor keys (encrypted), models, rules, limits, tenants, node keys, batches. | Yes: `pg_dump` or your provider's snapshots. Test a restore. |
| **The keyring** | The keys that decrypt the vendor keys. | Yes, **apart from the dumps**, in a secret manager. A dump plus the keyring is every vendor key in plaintext. |
| **Redis** | Rate, token and spend counters, response and semantic caches, the node pool (registrations with encrypted node tokens, heartbeats, slot leases, the node breaker, drain flags). | No. |

- **If the keyring is lost, every stored vendor key is lost** and must be set again with
  `SetVendorKey`; client keys, config and limits survive.
- **Keep old key versions as long as the backups that need them.** A dump taken before a rotation
  can only be read with the versions it was written with.
- **Losing Redis** resets the current day's and month's counters (spend limits then allow up to one
  more full cap in the period), empties the caches, drops every node from routing until its next
  heartbeat re-registers it, and clears drain flags, so drained nodes take traffic again.

**Restore:**

1. Stop every replica.
2. Restore the dump.
3. **Flush the gateway's Redis keys** (the `REDIS_KEY_PREFIX` namespace). Cached responses are keyed
   by the config version, which the restore rolls back, so later changes would reuse version numbers
   whose cache entries belong to another config.
4. Start a release at least as new as the one that took the dump. An older release could run on the
   restored schema but would ignore what was added after it.

## When a dependency fails

- Failed calls to Redis, Postgres and the usage collector count in
  `ktms_dependency_errors_total{dependency,operation}`; alert on it.
- Nothing below needs a restart: the Redis pool, the Postgres pool and the collector connection
  reconnect by themselves.
- After 3 Redis transport failures in a row, Redis calls fail fast without network IO for 2s, then
  are tried again, so a hung Redis costs a request about one `REDIS_TIMEOUT`, not one per command.

| Dependency | What breaks | Behaviour | Why |
| --- | --- | --- | --- |
| Redis | RPM limits, daily token budgets | **Fail open**: calls proceed unmetered. | A metering outage should not become a service outage. |
| Redis | Spend limits | `SPEND_LIMITS_FAIL_MODE`: `open` (default) proceeds unmetered; `closed` refuses calls under a limit with `UNAVAILABLE throttled:spend_unavailable`. | Money: the operator chooses. |
| Redis | Settling reservations | The counter keeps the reserved estimate instead of the actual usage until its window resets: a key can hit its limit early, or late when a call used more than was reserved. | Reported, not repaired: the window reset clears it. |
| Redis | Response and semantic cache | **Fail open**: treated as a miss; storing is skipped. | A cache is an optimisation. |
| Redis | Local node pool | The pool's state is unknown, so pool models are **skipped** and the chain falls back (e.g. to cloud models); the vendor circuit breaker is not tripped. A node whose state cannot be read is left out, never assumed idle. Node registration returns `UNAVAILABLE` (the daemon retries); the sweep never evicts a node on a read error. | Never overbook a node; keep serving from the rest of the chain. |
| Usage collector (light-tokenmeter) | Usage events | Queued in memory (10,000 events) and sent in batches; while the collector is down they are held and retried, then delivered exactly once (event IDs deduplicate). Events the collector refuses are dropped one by one, not with their batch. Drops are counted in `ktms_usage_events_dropped_total{reason}` (`queue_full`, `rejected`, `shutdown`, `closed`). Shutdown flushes for up to 5s. Requests never wait on it. | Accounting must not slow down or lose traffic. |
| Postgres | API key and node key checks | Keys that verified within `AUTH_STALE_IF_ERROR` (5m) keep working; any other key is refused with `UNAVAILABLE auth_unavailable`. Each check is bounded by `DB_TIMEOUT` (3s). Routing, limits and vendor keys serve from the last snapshot, so traffic of known keys continues. `/readyz` stays 200 with `"status":"degraded"` until `AUTH_STALE_IF_ERROR` has passed since Postgres last answered, then reports 503 (every cached key has expired); with `AUTH_STALE_IF_ERROR=0` it reports 503 at once and every call is refused. | Availability for known keys. Revocation still applies on the next request whenever Postgres answers; only one made just before an outage can lag, by at most the window. |
| Postgres | Routing config reload | The last good snapshot keeps serving; each poll or rebuild is bounded to 30s and retried every `ROUTING_RELOAD_SECONDS`. | |
| Postgres | Admin RPCs, batches | `UNAVAILABLE storage_unavailable` (cause logged). A batch whose idempotency check fails is refused rather than submitted, so it is never paid for twice. | |
| Postgres | Startup | Migrations and the first config load must succeed (the first load within 30s); otherwise the process exits and the orchestrator restarts it. | Nothing to serve without a first snapshot. |

## Metrics and alerts

Prometheus metrics are served on `METRICS_ADDR` (`:9091`) at `/metrics`; the Helm chart can add a
`ServiceMonitor`. KTMS's own metrics start with `ktms_`; the standard Go runtime and process
metrics are served next to them.

| Metric | Labels | What it tells you |
| --- | --- | --- |
| `ktms_requests_total` | `vendor`, `model`, `effort`, `status` (`success`, `error`, `canceled`) | Upstream calls and their outcome; `canceled` is a caller that went away. `effort` is the request's `general` need as `low`, `medium` or `high`, `default` without one. |
| `ktms_request_duration_seconds` | `vendor`, `model`, `effort` | Upstream call duration, histogram; for a stream, the whole stream. |
| `ktms_time_to_first_token_seconds` | `vendor`, `model` | Time to the first streamed chunk, histogram. |
| `ktms_tokens_total` | `vendor`, `model`, `type` (`input`, `output`) | Tokens consumed. |
| `ktms_cache_tokens_total` | `vendor`, `model`, `type` (`read`, `write`) | The part of input read from or written to the prompt cache. |
| `ktms_active_requests` | `vendor`, `model` | Upstream calls in flight. |
| `ktms_throttled_total` | `reason` (`rpm`, `key_rpm`, `key_tpm`, `mcp_tool_rpm`, `budget_key`, `budget_user`, `spend_key_daily`, `spend_key_monthly`, `spend_user_daily`, `spend_user_monthly`, `spend_team_monthly`, `spend_unavailable`) | Calls refused by a limit; `spend_unavailable` is Redis down with `SPEND_LIMITS_FAIL_MODE=closed`. |
| `ktms_fallbacks_total` | `from_model`, `to_model`, `reason` (`cooldown`, `circuit_broken`, `upstream_timeout`, `content_filter`, `capacity_exhausted`, `schema_failure`, `billing`, `auth`, `model_not_found`) | Moves down a fallback chain. `billing` is a vendor's `402` or another billing error, `auth` its `401`/`403` or an invalid vendor key. |
| `ktms_circuit_breaker_state` | `vendor`, `model` | `0` closed, `1` open, `2` half-open. |
| `ktms_circuit_breaker_transitions_total`, `ktms_circuit_breaker_rejections_total` | `vendor`, `model` (+ `from`, `to`) | Breaker flaps and the calls it refused. |
| `ktms_vendor_cooldowns_total` | `vendor`, `model` | Pauses started from a vendor `Retry-After`. |
| `ktms_model_lifecycle` | `model`, `vendor`, `status` (`active`, `deprecated`, `redirected`, `retired`) | 1 for each configured model the [catalog](#vendor-model-changes) knows. |
| `ktms_model_shutdown_timestamp_seconds` | `model` | The vendor's announced shutdown time. |
| `ktms_model_price_mismatch` | `model` | 1 while the model's prices differ from the vendor's list. |
| `ktms_model_prices_applied_total` | `model` | Price updates written by `MODEL_PRICES_AUTO_APPLY`. |
| `ktms_dependency_errors_total` | `dependency` (`redis`, `postgres`, `usage_collector`, `keyring`, `mcp`), `operation` | Failed calls to a dependency; `keyring` is a stored vendor key that no keyring version decrypts. |
| `ktms_usage_events_dropped_total` | `reason` (`queue_full`, `rejected`, `shutdown`, `closed`) | Usage events that never reached light-tokenmeter. |
| `ktms_batch_jobs_total`, `ktms_batch_items_total` | `vendor`, `state` | Batch progress. |
| `ktms_batch_poll_duration_seconds` | `vendor` | Vendor batch polling, histogram. |
| `ktms_shadow_requests_total`, `ktms_shadow_judge_evaluations_total`, `ktms_shadow_judge_scores` | | Shadow traffic and its judged quality. |
| `ktms_shadow_speech_checks_total` | `primary_model`, `shadow_model`, `result` (`pass`, `extra_speech`, `missing_speech`, `duration_mismatch`, `no_transcriber`, `transcribe_failed`) | [Mirrored speech](configuration.md#4-rules) checked against its text and the primary's duration. |
| `ktms_shadow_spend_nanousd_total` | `vendor`, `model` | What shadow calls and their evaluations would have cost; their usage events carry 0. |
| `ktms_shadow_speech_duration_ratio`, `ktms_shadow_speech_transcript_drift` | `shadow_model` | Mirrored speech duration over the primary's, and the share of words its transcript drops plus adds, histograms. |
| `ktms_legacy_headers_requests_total` | `header` | Clients still sending `X-LLM-Proxy-*` headers. |
| `ktms_mcp_tool_calls_total` | `server`, `tool`, `status` (`success`, `tool_error`, `denied`, `throttled`, `timeout`, `too_large`, `upstream_error`, `cancelled`) | Tool calls through the [MCP gateway](mcp.md#mcp-gateway). |
| `ktms_mcp_tool_call_duration_seconds` | `server` | Tool call duration, histogram. |
| `ktms_mcp_response_bytes` | `server` | Tool result size, histogram. |
| `ktms_agent_messages_total` | `outcome` (`sent`, `replied`, `held`, `denied_<reason>`) | Messages between [agents](mcp.md#agents); `held` is a task a guardrail holds for a person. |
| `ktms_agent_tasks` | `status` | [Agent](mcp.md#agents) tasks in each status, read from Postgres every minute; every replica reports the same total, so aggregate with `max`. |
| `ktms_agent_reply_seconds` | `role` (`agent` — the recipient, `user` — the sender), `status` | How long a task waited for a reply since its last change. |
| `ktms_agent_journal_events_total` | `result` (`written`, `error`) | Writes to the agents' journal. |

The `throttled` and `usage_events_dropped` reasons are exported at 0 from startup, so `increase()`
catches the first event after a restart. Suggested alerts (tune thresholds to your traffic; `job`
is your scrape job, with the chart's `ServiceMonitor` the Service name, e.g. `prod-ktms`):

```yaml
groups:
  - name: ktms
    rules:
      - alert: KTMSUpstreamErrorRate
        expr: sum by (vendor, model) (rate(ktms_requests_total{status="error"}[5m]))
          / sum by (vendor, model) (rate(ktms_requests_total{status!="canceled"}[5m])) > 0.05
        for: 10m
      - alert: KTMSTimeToFirstTokenP99
        expr: histogram_quantile(0.99, sum by (le, vendor, model) (rate(ktms_time_to_first_token_seconds_bucket[5m]))) > 10
        for: 15m
      - alert: KTMSCircuitOpen
        expr: max by (vendor, model) (ktms_circuit_breaker_state) == 1
        for: 5m
      - alert: KTMSDependencyErrors
        expr: sum by (dependency) (rate(ktms_dependency_errors_total[5m])) > 0
        for: 5m
      - alert: KTMSUsageEventsDropped
        expr: sum by (reason) (increase(ktms_usage_events_dropped_total[15m])) > 0
      - alert: KTMSSpendLimitReached
        expr: sum by (reason) (increase(ktms_throttled_total{reason=~"spend_(key|user|team)_.+"}[15m])) > 0
      - alert: KTMSModelRetiredOrRedirected
        expr: max by (model, status) (ktms_model_lifecycle{status=~"retired|redirected"}) == 1
      - alert: KTMSModelShutdownSoon
        expr: 0 < min by (model) (ktms_model_shutdown_timestamp_seconds) - time() < 30 * 86400
      - alert: KTMSDown
        expr: up{job="ktms"} == 0
        for: 2m
```

`KTMSDependencyErrors` and `KTMSUsageEventsDropped` matter most: Redis and the collector fail
open, so the calls keep succeeding and only these metrics show that limits or accounting stopped.
A long stream is not slow, so latency alerts use the time to the first token. Also probe
`/readyz`: it turns `degraded`, then 503, during a Postgres outage.

## Sizing

From the [benchmark](install.md#resource-footprint): about 0.65 s of CPU per 1,000 requests, under
50 MiB of memory at 4,000 RPS, no drift at a steady load. Upstream time costs no CPU, so size by
request rate, not by how long vendors take to answer.

| Resource | Plan | Notes |
| --- | --- | --- |
| CPU | 1 vCPU per 1,000 RPS | Leaves headroom for TLS, logging and streaming. Guardrails, the semantic cache and the latent encoder add CPU per call; measure them with `go test -bench` (see [Semantic cache and latent guardrails](concepts.md#semantic-cache-and-latent-guardrails)). |
| Memory | The chart's default: 256 MiB request, 512 MiB limit | Memory follows the bodies in flight, not RPS. The default covers thousands of short concurrent calls; raise it for large prompts, images or audio (`GRPC_MAX_RECV_MSG_SIZE` is 16 MiB per message). |
| Replicas | At least two behind a load balancer | They share nothing but Postgres and Redis. Each keeps its own circuit breakers and vendor pauses. |
| Postgres | replicas × `DB_MAX_CONNS` (25) under `max_connections` | Leave room for migrations and other services. Routing serves from a snapshot, so the hot path is one indexed key lookup per call; size Postgres for that rate. |
| Redis | One small instance for all replicas, in the same zone | A few commands per call when limits, caches or the node pool are on, each bounded by `REDIS_TIMEOUT`. |
