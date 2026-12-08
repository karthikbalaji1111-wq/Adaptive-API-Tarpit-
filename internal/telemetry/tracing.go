package telemetry

import (
	"context"
	"errors"
	"net/http"
	"os"
	"runtime/debug"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
)

// SetupTracing turns on OpenTelemetry tracing when an OTLP endpoint is
// configured through the standard OTEL_EXPORTER_OTLP_ENDPOINT or
// OTEL_EXPORTER_OTLP_TRACES_ENDPOINT variables. Otherwise it does nothing
// and tracing costs close to nothing.
//
// Sampling also follows the standard variables. Without them, a request
// is traced when its caller's trace was sampled, and one in a hundred new
// traces is sampled; at proxy volumes tracing everything is never wanted.
//
// The returned function flushes pending spans and should run on shutdown.
func SetupTracing(ctx context.Context, service, version string) (func(context.Context) error, error) {
	// W3C trace context is always passed along, so traces that start in
	// front of the proxy continue through it to the upstream.
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))

	if !TracingEnabled() {
		return func(context.Context) error { return nil }, nil
	}
	exp, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, err
	}
	res, err := resource.Merge(resource.Default(), resource.NewWithAttributes(semconv.SchemaURL,
		semconv.ServiceName(service),
		semconv.ServiceVersion(version),
	))
	if err != nil && !errors.Is(err, resource.ErrSchemaURLConflict) {
		return nil, err
	}
	opts := []sdktrace.TracerProviderOption{sdktrace.WithBatcher(exp), sdktrace.WithResource(res)}
	if os.Getenv("OTEL_TRACES_SAMPLER") == "" {
		opts = append(opts, sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(0.01))))
	}
	tp := sdktrace.NewTracerProvider(opts...)
	otel.SetTracerProvider(tp)
	return tp.Shutdown, nil
}

// TracingEnabled reports whether an OTLP endpoint is configured, so spans
// are really exported. Busy services can skip the tracing wrappers when it
// is false, because they cost a few percent of CPU even with nothing to
// export.
func TracingEnabled() bool {
	return os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != ""
}

// TraceHandler wraps an HTTP handler so each request gets a server span.
// Span names carry only the method, never the path, to keep the number of
// distinct names small.
func TraceHandler(h http.Handler, name string) http.Handler {
	return otelhttp.NewHandler(h, name, otelhttp.WithSpanNameFormatter(func(op string, r *http.Request) string {
		return op + " " + r.Method
	}))
}

// version is stamped in at release time with
// -ldflags "-X <module>/internal/telemetry.version=v0.1.0".
var version string

// Version is the release the binary was built as. Without one it falls
// back to the git commit, and then to "dev".
func Version() string {
	if version != "" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" && len(s.Value) >= 12 {
			return s.Value[:12]
		}
	}
	return "dev"
}
