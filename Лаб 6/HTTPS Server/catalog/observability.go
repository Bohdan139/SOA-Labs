package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"
)

var (
	httpRequests  = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "http_requests_total", Help: "Total HTTP requests."}, []string{"service", "method", "route", "status"})
	httpDuration  = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "http_request_duration_seconds", Help: "HTTP request duration in seconds.", Buckets: prometheus.DefBuckets}, []string{"service", "route"})
	httpInFlight  = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "http_inflight_requests", Help: "Current HTTP requests being processed."}, []string{"service"})
	sagaEvents    = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "saga_events_total", Help: "Business events for SAGA processing."}, []string{"service", "state"})
	outboxPending = prometheus.NewGauge(prometheus.GaugeOpts{Name: "catalog_outbox_pending", Help: "Catalog outbox rows currently ready for publication."})
)

func init() {
	prometheus.MustRegister(httpRequests, httpDuration, httpInFlight, sagaEvents, outboxPending)
}

func initObservability(ctx context.Context, service string) (func(context.Context) error, error) {
	endpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	if endpoint == "" {
		endpoint = "otel-collector:4317"
	}
	exporter, err := otlptracegrpc.New(ctx, otlptracegrpc.WithEndpoint(endpoint), otlptracegrpc.WithInsecure())
	if err != nil {
		return func(context.Context) error { return nil }, err
	}
	res, err := resource.New(ctx, resource.WithAttributes(semconv.ServiceName(service)))
	if err != nil {
		return func(context.Context) error { return nil }, err
	}
	provider := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter), sdktrace.WithResource(res))
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	return provider.Shutdown, nil
}

func observedHandler(service string, next http.Handler) http.Handler {
	return otelhttp.NewHandler(next, service)
}

func observeHTTP(service string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		requestID := r.Header.Get("X-Request-ID")
		if requestID == "" {
			requestID = fmt.Sprintf("%x", time.Now().UnixNano())
		}
		w.Header().Set("X-Request-ID", requestID)
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		httpInFlight.WithLabelValues(service).Inc()
		defer httpInFlight.WithLabelValues(service).Dec()
		next.ServeHTTP(rec, r)

		route := r.Pattern
		if route == "" {
			route = r.URL.Path
		}
		status := strconv.Itoa(rec.status)
		httpRequests.WithLabelValues(service, r.Method, route, status).Inc()
		httpDuration.WithLabelValues(service, route).Observe(time.Since(start).Seconds())
		traceID := trace.SpanContextFromContext(r.Context()).TraceID().String()
		fmt.Fprintf(os.Stdout, `{"timestamp":%q,"level":"info","service":%q,"request_id":%q,"trace_id":%q,"method":%q,"route":%q,"status":%d,"duration_ms":%d}`+"\n",
			time.Now().UTC().Format(time.RFC3339Nano), service, requestID, traceID, r.Method, route, rec.status, time.Since(start).Milliseconds())
	})
}

func metricsHandler(w http.ResponseWriter, r *http.Request) {
	promhttp.Handler().ServeHTTP(w, r)
}
