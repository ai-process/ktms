package observability

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	// RequestsTotal counts completed requests partitioned by vendor, model, effort, and status.
	RequestsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "requests_total",
			Help:      "Total number of completed requests by vendor, model, effort, and status.",
		},
		[]string{"vendor", "model", "effort", "status"},
	)

	// RequestDuration measures request latency end-to-end.
	RequestDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: "ktms",
			Name:      "request_duration_seconds",
			Help:      "Latency of requests in seconds.",
			Buckets:   []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120},
		},
		[]string{"vendor", "model", "effort"},
	)

	// TimeToFirstToken tracks latency to first chunk in streaming requests.
	TimeToFirstToken = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: "ktms",
			Name:      "time_to_first_token_seconds",
			Help:      "Latency to the first streaming chunk in seconds.",
			Buckets:   []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 20},
		},
		[]string{"vendor", "model"},
	)

	// AgentMessagesTotal counts messages between agents by outcome: sent |
	// replied | held (a guardrail asked for a person) | denied_<reason>.
	AgentMessagesTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "agent_messages_total",
			Help:      "Messages between agents by outcome.",
		},
		[]string{"outcome"},
	)

	// AgentTasks is the number of tasks in each status, read from Postgres
	// every minute; every replica reports the same total, so aggregate with max.
	AgentTasks = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: "ktms",
			Name:      "agent_tasks",
			Help:      "Agent tasks by status (the same on every replica).",
		},
		[]string{"status"},
	)

	// AgentReplySeconds is how long a task waited for this reply since its last
	// change: role agent is the recipient answering, user the sender.
	AgentReplySeconds = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: "ktms",
			Name:      "agent_reply_seconds",
			Help:      "Time a task waited for a reply, by who replied and the new status.",
			Buckets:   prometheus.ExponentialBuckets(1, 4, 9), // 1s to 18h
		},
		[]string{"role", "status"},
	)

	// AgentJournalEventsTotal counts conversation journal writes: written | error.
	AgentJournalEventsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "agent_journal_events_total",
			Help:      "Conversation journal events by result.",
		},
		[]string{"result"},
	)

	// MCPToolCallsTotal counts tool calls through the MCP gateway by outcome:
	// success | tool_error | denied | throttled | timeout | too_large | upstream_error.
	MCPToolCallsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "mcp_tool_calls_total",
			Help:      "Tool calls through the MCP gateway by server, tool and status.",
		},
		[]string{"server", "tool", "status"},
	)

	// MCPToolCallDuration measures a tool call from the gateway to the server and back.
	MCPToolCallDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: "ktms",
			Name:      "mcp_tool_call_duration_seconds",
			Help:      "Latency of tool calls through the MCP gateway in seconds.",
			Buckets:   []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120},
		},
		[]string{"server"},
	)

	// MCPResponseBytes is the size of tool results, as JSON.
	MCPResponseBytes = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: "ktms",
			Name:      "mcp_response_bytes",
			Help:      "Size of tool results through the MCP gateway in bytes.",
			Buckets:   prometheus.ExponentialBuckets(256, 4, 9),
		},
		[]string{"server"},
	)

	// TokensTotal tracks billed input and output tokens.
	TokensTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "tokens_total",
			Help:      "Total tokens consumed by vendor, model, and direction (input/output).",
		},
		[]string{"vendor", "model", "type"},
	)

	// CacheTokensTotal counts the part of input tokens that hit the prompt
	// cache; apart from TokensTotal so summing that one never counts them twice.
	CacheTokensTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "cache_tokens_total",
			Help:      "Input tokens read from (read) or written to (write) the vendor's prompt cache, by vendor and model.",
		},
		[]string{"vendor", "model", "type"},
	)

	// ActiveRequests gauges current in-flight calls to upstream vendors.
	ActiveRequests = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: "ktms",
			Name:      "active_requests",
			Help:      "Number of currently active upstream requests.",
		},
		[]string{"vendor", "model"},
	)

	// ThrottledTotal counts requests rejected by rate limits or budgets.
	ThrottledTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "throttled_total",
			Help:      "Total number of requests rejected by throttling or budget limits.",
		},
		[]string{"reason"},
	)

	// FallbacksTotal tracks transparent fallback events across models.
	FallbacksTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "fallbacks_total",
			Help:      "Total number of fallback transitions between models.",
		},
		[]string{"from_model", "to_model", "reason"},
	)

	// BatchJobsTotal tracks batch jobs by vendor and lifecycle state.
	BatchJobsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "batch_jobs_total",
			Help:      "Total batch jobs processed by vendor and state.",
		},
		[]string{"vendor", "state"},
	)

	// BatchItemsTotal tracks individual batch item outcomes.
	BatchItemsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "batch_items_total",
			Help:      "Total batch items processed by vendor and state.",
		},
		[]string{"vendor", "state"},
	)

	// BatchPollDuration tracks duration of background batch polling runs.
	BatchPollDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: "ktms",
			Name:      "batch_poll_duration_seconds",
			Help:      "Duration of vendor batch polling operations in seconds.",
			Buckets:   []float64{0.1, 0.5, 1, 2, 5, 10, 30},
		},
		[]string{"vendor"},
	)

	// CircuitBreakerState exports the state machine value (0=Closed, 1=Open, 2=HalfOpen)
	// so monitoring dashboards can alert when upstream vendors trip into outages.
	CircuitBreakerState = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: "ktms",
			Name:      "circuit_breaker_state",
			Help:      "Current upstream circuit breaker state (0=closed, 1=open, 2=half_open).",
		},
		[]string{"vendor", "model"},
	)

	// CircuitBreakerTransitionsTotal tracks tripped and recovered circuits to observe
	// upstream vendor stability trends over time.
	CircuitBreakerTransitionsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "circuit_breaker_transitions_total",
			Help:      "Total number of circuit breaker state transitions.",
		},
		[]string{"vendor", "model", "from", "to"},
	)

	// DependencyErrorsTotal counts failed calls to Redis, Postgres and the usage
	// collector, labelled by what the call was for; each one means a limit was
	// skipped, a feature degraded or a request refused, as docs/operations.md says.
	DependencyErrorsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "dependency_errors_total",
			Help:      "Total number of failed calls to a dependency (redis, postgres, usage_collector) by operation.",
		},
		[]string{"dependency", "operation"},
	)

	// UsageEventsDroppedTotal counts usage events lost for good: the queue was
	// full while the collector was down, or shutdown came before delivery.
	UsageEventsDroppedTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "usage_events_dropped_total",
			Help:      "Total number of usage events dropped before reaching the collector, by reason.",
		},
		[]string{"reason"},
	)

	// ModelLifecycle is 1 per configured model the catalog knows, labelled with
	// its vendor status, so retired or redirected models can be alerted on.
	ModelLifecycle = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: "ktms",
			Name:      "model_lifecycle",
			Help:      "Vendor lifecycle status of each configured model (1 = current status).",
		},
		[]string{"model", "vendor", "status"},
	)

	// ModelShutdownTimestamp is the vendor's announced shutdown time of a configured model.
	ModelShutdownTimestamp = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: "ktms",
			Name:      "model_shutdown_timestamp_seconds",
			Help:      "Announced vendor shutdown time of each configured model, Unix seconds.",
		},
		[]string{"model"},
	)

	// ModelPriceMismatch is 1 while a model's prices differ from the vendor's list.
	ModelPriceMismatch = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: "ktms",
			Name:      "model_price_mismatch",
			Help:      "1 when a model's configured prices differ from the vendor's list prices.",
		},
		[]string{"model"},
	)

	// ModelPricesAppliedTotal counts price updates taken from the catalog.
	ModelPricesAppliedTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "model_prices_applied_total",
			Help:      "Total number of model price updates applied from the model catalog.",
		},
		[]string{"model"},
	)

	// VendorCooldownsTotal counts pauses started because a vendor answered 429
	// or 503 with Retry-After; skipped calls show up as fallbacks with reason "cooldown".
	VendorCooldownsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "vendor_cooldowns_total",
			Help:      "Total number of model pauses started from a vendor Retry-After.",
		},
		[]string{"vendor", "model"},
	)

	// CircuitBreakerRejectionsTotal tracks requests skipped immediately without network
	// latency while a model's upstream circuit is open.
	CircuitBreakerRejectionsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "circuit_breaker_rejections_total",
			Help:      "Total number of requests rejected by an open circuit breaker.",
		},
		[]string{"vendor", "model"},
	)

	// ShadowRequestsTotal tracks mirrored requests sent to shadow models.
	ShadowRequestsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "shadow_requests_total",
			Help:      "Total number of mirrored shadow requests by vendor, model, and status.",
		},
		[]string{"vendor", "model", "status"},
	)

	// ShadowJudgeEvaluationsTotal tracks automated quality evaluations comparing primary vs shadow.
	ShadowJudgeEvaluationsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "shadow_judge_evaluations_total",
			Help:      "Total automated quality evaluations by primary model, shadow model, and preference outcome.",
		},
		[]string{"primary_model", "shadow_model", "preference"},
	)

	// ShadowJudgeScores records quality scores assigned by Judge to candidates.
	ShadowJudgeScores = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: "ktms",
			Name:      "shadow_judge_scores",
			Help:      "Quality scores assigned by Judge to primary and shadow outputs.",
			Buckets:   []float64{0.0, 0.25, 0.5, 0.75, 1.0},
		},
		[]string{"model", "role"},
	)

	// ShadowSpendNanoUSD is what shadow calls and their checks would have cost;
	// their usage events carry 0.
	ShadowSpendNanoUSD = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "shadow_spend_nanousd_total",
			Help:      "Priced cost of shadow calls and their evaluations in nano-USD, by vendor and model; their usage events carry 0.",
		},
		[]string{"vendor", "model"},
	)

	// ShadowSpeechChecksTotal counts checks of mirrored speech against the text
	// it was asked to say and the primary's duration.
	ShadowSpeechChecksTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "shadow_speech_checks_total",
			Help:      "Checks of mirrored speech by primary model, shadow model and result (pass, extra_speech, missing_speech, duration_mismatch, no_transcriber, transcribe_failed).",
		},
		[]string{"primary_model", "shadow_model", "result"},
	)

	// ShadowSpeechDurationRatio is the mirror's duration over the primary's.
	ShadowSpeechDurationRatio = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: "ktms",
			Name:      "shadow_speech_duration_ratio",
			Help:      "Duration of mirrored speech divided by the primary's.",
			Buckets:   []float64{0.25, 0.5, 0.75, 0.9, 1.1, 1.25, 1.5, 2, 3, 5},
		},
		[]string{"shadow_model"},
	)

	// ShadowSpeechTranscriptDrift is the share of words the mirror's transcript
	// drops plus the share it adds, relative to the input text.
	ShadowSpeechTranscriptDrift = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: "ktms",
			Name:      "shadow_speech_transcript_drift",
			Help:      "Words missing from plus words added to the mirrored speech's transcript, as a share of the input's words.",
			Buckets:   []float64{0, 0.1, 0.25, 0.5, 1, 2, 4},
		},
		[]string{"shadow_model"},
	)

	// LegacyHeadersRequestsTotal tracks requests using deprecated X-LLM-Proxy-* headers.
	LegacyHeadersRequestsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "ktms",
			Name:      "legacy_headers_requests_total",
			Help:      "Total requests using deprecated X-LLM-Proxy-* headers.",
		},
		[]string{"header"},
	)
)
