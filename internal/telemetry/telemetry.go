// Package telemetry holds Streusel's metrics, logger and tracer. Metrics are scraped by
// VictoriaMetrics, logs are JSON on stdout for Alloy to ship to Loki, and traces are
// exported only when OTEL_EXPORTER_OTLP_ENDPOINT is set; without it trace ids still tie
// log lines of one turn together.
package telemetry

import (
	"context"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"
)

var Registry = prometheus.NewRegistry()

func counter(name, help string, labels ...string) *prometheus.CounterVec {
	c := prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: "streusel", Name: name, Help: help}, labels)
	Registry.MustRegister(c)
	return c
}

func histogram(name, help string, labels ...string) *prometheus.HistogramVec {
	h := prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: "streusel", Name: name, Help: help,
		Buckets: []float64{.05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 300}}, labels)
	Registry.MustRegister(h)
	return h
}

// User ids never become labels: cardinality, and privacy.
var (
	AgentTurns      = counter("agent_turns_total", "Agent turns by how they ended.", "provider", "outcome")
	LLMTokens       = counter("llm_tokens_total", "Model tokens.", "provider", "type")
	LLMCost         = counter("llm_cost_micros_total", "Model cost in millionths of a dollar.", "provider")
	LLMDuration     = histogram("llm_request_duration_seconds", "Model call latency.", "provider")
	ToolCalls       = counter("tool_calls_total", "Tool calls.", "tool", "tier", "frontend", "outcome")
	ToolDuration    = histogram("tool_duration_seconds", "Tool latency.", "tool")
	UpstreamCalls   = counter("upstream_requests_total", "Calls to the media apps.", "app", "route", "code")
	UpstreamLatency = histogram("upstream_duration_seconds", "Media app latency.", "app")
	Webhooks        = counter("webhooks_total", "Webhooks received.", "source", "event")
	JobRuns         = counter("job_runs_total", "Background job runs.", "kind", "outcome")
	PermissionDeny  = counter("permission_denied_total", "Refused tool calls.", "tool", "tier")
	BudgetExhausted = counter("budget_exhausted_total", "Turns refused for budget.", "tier")
	RequestsActive  = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: "streusel", Name: "requests_active", Help: "Open requests by stage."}, []string{"stage"})
	GatewayUp       = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: "streusel", Name: "discord_gateway_connected", Help: "1 while connected to Discord."})
)

func init() {
	Registry.MustRegister(RequestsActive, GatewayUp, collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
}

// ObserveUpstream is an httpx.Observer.
func ObserveUpstream(app, method, route string, status int, d time.Duration, err error) {
	code := strconv.Itoa(status)
	if err != nil && status == 0 {
		code = "error"
	}
	UpstreamCalls.WithLabelValues(app, route, code).Inc()
	UpstreamLatency.WithLabelValues(app).Observe(d.Seconds())
}

func Logger(level string) *slog.Logger {
	var l slog.Level
	if err := l.UnmarshalText([]byte(level)); err != nil {
		l = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: l}))
}

var Tracer = otel.Tracer("streusel")

// InitTracing installs the tracer provider. Spans are always created, so trace ids exist for
// logs; they leave the process only when an OTLP endpoint is configured.
func InitTracing(ctx context.Context, version string) (func(context.Context) error, error) {
	res := resource.NewSchemaless(semconv.ServiceName("streusel"), semconv.ServiceVersion(version))
	opts := []sdktrace.TracerProviderOption{sdktrace.WithResource(res)}
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != "" {
		exp, err := otlptracehttp.New(ctx)
		if err != nil {
			return nil, err
		}
		opts = append(opts, sdktrace.WithBatcher(exp))
	}
	tp := sdktrace.NewTracerProvider(opts...)
	otel.SetTracerProvider(tp)
	Tracer = tp.Tracer("streusel")
	return tp.Shutdown, nil
}

// TraceID returns the id of the span in ctx, for log lines and the turn record.
func TraceID(ctx context.Context) string {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.HasTraceID() {
		return ""
	}
	return sc.TraceID().String()
}
