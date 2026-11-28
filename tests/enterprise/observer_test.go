package enterprise_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
	"github.com/qdxiao/pi-go/observability"
)

func TestObserverRedactsExportAndKeepsModelProtocol(t *testing.T) {
	var buffer bytes.Buffer
	observer := &observability.Observer{Logger: slog.New(slog.NewJSONHandler(&buffer, nil)), Redact: func(o observability.Observation) observability.Observation { o.Scope = pi.Scope{}; return o }}
	cfg := pi.Config{Store: memory.New(), Model: observer.Model(toolModel(1)), Executor: observer.Executor(executorFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) {
		return pi.ToolResult{Content: "secret result"}, nil
	})), DurableEvents: observer}
	s, e := runtime(t, cfg).Run(context.Background(), request())
	if e != nil || s.Status != pi.RunCompleted {
		t.Fatalf("%s %v", s.Status, e)
	}
	text := buffer.String()
	if strings.Contains(text, "secret") || strings.Contains(text, `"tenant":"tenant"`) {
		t.Fatal("sensitive log content", text)
	}
	if !strings.Contains(text, `"operation":"model"`) || !strings.Contains(text, `"operation":"tool"`) {
		t.Fatal("missing instrumentation", text)
	}
}
