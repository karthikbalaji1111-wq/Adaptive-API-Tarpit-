package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/state"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/telemetry"
)

// A traced request carries the decision on its span, and its trace
// continues to the upstream.
func TestTracingCarriesDecisionAndContext(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	prevTP, prevProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
	})

	h := newHarness(t, state.NewMemory(), true)
	h.proxy.forward.Transport = otelhttp.NewTransport(NewTransport(0))
	srv := telemetry.TraceHandler(h.proxy, "proxy")

	req := httptest.NewRequest(http.MethodGet, "/items", nil)
	req.RemoteAddr = "203.0.113.9:5555"
	req.Header.Set("User-Agent", "Mozilla/5.0")
	srv.ServeHTTP(httptest.NewRecorder(), req)

	if got := (<-h.seen).Get("Traceparent"); got == "" {
		t.Fatal("upstream did not receive a traceparent header")
	}
	var server sdktrace.ReadOnlySpan
	for _, s := range rec.Ended() {
		if s.Name() == "proxy GET" {
			server = s
		}
	}
	if server == nil {
		t.Fatalf("no server span among %d spans", len(rec.Ended()))
	}
	attrs := map[attribute.Key]attribute.Value{}
	for _, kv := range server.Attributes() {
		attrs[kv.Key] = kv.Value
	}
	if attrs["tarpit.action"].AsString() != "allow" || attrs["tarpit.tenant"].AsString() != "default" {
		t.Fatalf("span attributes = %v", attrs)
	}
}
