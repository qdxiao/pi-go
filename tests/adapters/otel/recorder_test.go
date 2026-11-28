package otel_test

import (
	"context"
	"errors"
	"testing"
	"time"

	pi "github.com/qdxiao/pi-go"
	adapter "github.com/qdxiao/pi-go/adapters/otel"
	"github.com/qdxiao/pi-go/observability"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	metrics "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	trace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestMetricsAndTraceWithHostProviders(t *testing.T) {
	ctx := context.Background()
	reader := metrics.NewManualReader()
	meter := metrics.NewMeterProvider(metrics.WithReader(reader))
	defer meter.Shutdown(ctx)
	exporter := tracetest.NewInMemoryExporter()
	tracer := trace.NewTracerProvider(trace.WithSyncer(exporter))
	defer tracer.Shutdown(ctx)
	recorder, e := adapter.New(meter.Meter("test"), tracer.Tracer("test"))
	if e != nil {
		t.Fatal(e)
	}
	input := observability.Observation{Operation: "tool", Scope: pi.Scope{TenantID: "tenant"}, RunID: "run", CallID: "call", Duration: time.Millisecond}
	spanCtx, end := recorder.Start(ctx, input)
	if e = recorder.Record(spanCtx, input); e != nil {
		t.Fatal(e)
	}
	end(errors.New("secret error body"))
	spans := exporter.GetSpans()
	if len(spans) != 1 || spans[0].Name != "pi-go.tool" || spans[0].Status.Code != codes.Error {
		t.Fatalf("spans=%+v", spans)
	}
	for _, event := range spans[0].Events {
		if event.Name == "exception" {
			t.Fatal("raw error body exported")
		}
	}
	var data metricdata.ResourceMetrics
	if e = reader.Collect(ctx, &data); e != nil {
		t.Fatal(e)
	}
	count := 0
	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			count++
			switch v := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, point := range v.DataPoints {
					if _, ok := point.Attributes.Value(attribute.Key("tenant.id")); ok {
						t.Fatal("high cardinality metric")
					}
				}
			}
		}
	}
	if count != 2 {
		t.Fatalf("metrics=%d", count)
	}
}
