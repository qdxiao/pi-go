// Package otel exports observations through host-owned OTel providers. It does
// not configure exporters, global providers or background collector processes.
package otel

import (
	"context"
	"time"

	"github.com/qdxiao/pi-go/observability"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

type Recorder struct {
	counter  metric.Int64Counter
	duration metric.Float64Histogram
	tracer   trace.Tracer
}

func New(meter metric.Meter, tracer trace.Tracer) (*Recorder, error) {
	counter, e := meter.Int64Counter("pi_go.operations")
	if e != nil {
		return nil, e
	}
	duration, e := meter.Float64Histogram("pi_go.operation.duration", metric.WithUnit("s"))
	if e != nil {
		return nil, e
	}
	return &Recorder{counter: counter, duration: duration, tracer: tracer}, nil
}
func (r *Recorder) Record(ctx context.Context, o observability.Observation) error {
	// Run/user/tenant IDs stay out of metric labels to avoid unbounded cardinality.
	options := metric.WithAttributes(attribute.String("operation", o.Operation), attribute.String("error.kind", o.ErrorKind))
	r.counter.Add(ctx, 1, options)
	if o.Duration > 0 {
		r.duration.Record(ctx, o.Duration.Seconds(), options)
	}
	return nil
}
func (r *Recorder) Start(ctx context.Context, o observability.Observation) (context.Context, func(error)) {
	ctx, span := r.tracer.Start(ctx, "pi-go."+o.Operation, trace.WithAttributes(attribute.String("pi_go.run_id", o.RunID), attribute.String("pi_go.call_id", o.CallID), attribute.String("tenant.id", o.Scope.TenantID)))
	return ctx, func(e error) {
		if e != nil {
			span.SetStatus(codes.Error, "operation failed")
		}
		span.End(trace.WithTimestamp(time.Now()))
	}
}

var _ observability.Recorder = (*Recorder)(nil)
var _ observability.Tracer = (*Recorder)(nil)
