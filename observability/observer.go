// Package observability supplies optional structured logging and instrumentation.
// It never logs model text, tool arguments/results or credential metadata.
package observability

import (
	"context"
	"errors"
	"log/slog"
	"time"

	pi "github.com/qdxiao/pi-go"
)

type Observation struct {
	Operation, RunID, CallID, EventID, ErrorKind string
	Scope                                        pi.Scope
	Duration                                     time.Duration
	Usage                                        *pi.Usage
}
type Recorder interface {
	Record(context.Context, Observation) error
}
type Tracer interface {
	Start(context.Context, Observation) (context.Context, func(error))
}
type Observer struct {
	Logger   *slog.Logger
	Recorder Recorder
	Tracer   Tracer
	// Redact can hash/remove identity fields before export. Message bodies are
	// not available to this adapter in the first place.
	Redact  func(Observation) Observation
	OnError func(error)
}

func (o *Observer) record(ctx context.Context, v Observation) error {
	if v.Usage != nil {
		u := *v.Usage
		v.Usage = &u
	}
	if o.Redact != nil {
		v = o.Redact(v)
	}
	if o.Logger != nil {
		o.Logger.LogAttrs(ctx, slog.LevelInfo, "pi-go", slog.String("operation", v.Operation), slog.String("tenant", v.Scope.TenantID), slog.String("run_id", v.RunID), slog.String("call_id", v.CallID), slog.String("event_id", v.EventID), slog.String("error_kind", v.ErrorKind), slog.Duration("duration", v.Duration))
	}
	if o.Recorder != nil {
		return o.Recorder.Record(ctx, v)
	}
	return nil
}
func (o *Observer) start(ctx context.Context, v Observation) (context.Context, func(error)) {
	started := time.Now()
	finish := func(error) {}
	if o.Tracer != nil {
		safe := v
		if o.Redact != nil {
			safe = o.Redact(safe)
		}
		ctx, finish = o.Tracer.Start(ctx, safe)
	}
	return ctx, func(e error) {
		v.Duration = time.Since(started)
		v.ErrorKind = errorKind(e)
		if err := o.record(ctx, v); err != nil && o.OnError != nil {
			o.OnError(err)
		}
		finish(e)
	}
}
func errorKind(e error) string {
	if e == nil {
		return ""
	}
	var runtime *pi.RuntimeError
	if errors.As(e, &runtime) {
		return string(runtime.Kind)
	}
	if errors.Is(e, context.Canceled) || errors.Is(e, context.DeadlineExceeded) {
		return "canceled"
	}
	return "error"
}
func (o *Observer) Deliver(ctx context.Context, e pi.DurableEvent) error {
	return o.record(ctx, Observation{Operation: "event." + string(e.Type), Scope: e.Scope, RunID: e.RunID, CallID: e.CallID, EventID: e.ID})
}
func (o *Observer) Model(base pi.Model) pi.Model { return &model{base: base, observer: o} }

type model struct {
	base     pi.Model
	observer *Observer
}

func (m *model) Info() pi.ModelInfo {
	if described, ok := m.base.(pi.ModelDescriber); ok {
		return described.Info()
	}
	return pi.ModelInfo{}
}
func (m *model) Generate(ctx context.Context, r pi.ModelRequest, emit func(string)) (pi.Message, error) {
	return m.GenerateDetailed(ctx, r, func(d pi.ModelDelta) {
		if emit != nil && d.Kind == pi.DeltaText {
			emit(d.Text)
		}
	})
}
func (m *model) GenerateDetailed(ctx context.Context, r pi.ModelRequest, emit func(pi.ModelDelta)) (message pi.Message, err error) {
	ctx, finish := m.observer.start(ctx, Observation{Operation: "model", Scope: r.Scope, RunID: r.RunID})
	defer func() { finish(err) }()
	if detailed, ok := m.base.(pi.DetailedModel); ok {
		return detailed.GenerateDetailed(ctx, r.Clone(), emit)
	}
	return m.base.Generate(ctx, r.Clone(), func(text string) {
		if emit != nil {
			emit(pi.ModelDelta{Kind: pi.DeltaText, Text: text})
		}
	})
}
func (o *Observer) Executor(base pi.ToolExecutor) pi.ToolExecutor {
	return &executor{base: base, observer: o}
}

type executor struct {
	base     pi.ToolExecutor
	observer *Observer
}

func (e *executor) Execute(ctx context.Context, tc pi.ToolContext) (result pi.ToolResult, err error) {
	ctx, finish := e.observer.start(ctx, Observation{Operation: "tool", Scope: tc.Scope, RunID: tc.RunID, CallID: tc.Call.ID})
	defer func() { finish(err) }()
	return e.base.Execute(ctx, tc.Clone())
}
