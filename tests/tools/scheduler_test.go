package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
)

type modelFunc func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error)

func (f modelFunc) Generate(c context.Context, r pi.ModelRequest, e func(string)) (pi.Message, error) {
	return f(c, r, e)
}

type executorFunc func(context.Context, pi.ToolContext) (pi.ToolResult, error)

func (f executorFunc) Execute(c context.Context, t pi.ToolContext) (pi.ToolResult, error) {
	return f(c, t)
}

type validatorFunc func(context.Context, pi.ToolContext) error

func (f validatorFunc) Validate(c context.Context, t pi.ToolContext) error { return f(c, t) }
func request() pi.Request {
	return pi.Request{ID: "tools", Scope: pi.Scope{TenantID: "t"}, Messages: []pi.Message{{Role: pi.RoleUser, Content: "go"}}, Tools: []pi.Tool{{Name: "f", Version: "v1", Parameters: json.RawMessage(`{"type":"object"}`)}}}
}
func model(n int) modelFunc {
	return func(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
		if r.Messages[len(r.Messages)-1].Role == pi.RoleTool {
			var ids []string
			for _, m := range r.Messages {
				if m.Role == pi.RoleTool {
					ids = append(ids, m.ToolCallID)
				}
			}
			for i, id := range ids {
				if id != string(rune('a'+i)) {
					return pi.Message{}, errors.New("unstable source order")
				}
			}
			return pi.Message{Role: pi.RoleAssistant, Content: "done"}, nil
		}
		var calls []pi.ToolCall
		for i := 0; i < n; i++ {
			calls = append(calls, pi.ToolCall{ID: string(rune('a' + i)), Name: "f", Arguments: json.RawMessage(`{}`)})
		}
		return pi.Message{Role: pi.RoleAssistant, ToolCalls: calls}, nil
	}
}
func runtime(t *testing.T, c pi.Config) *pi.Runtime {
	t.Helper()
	r, e := pi.New(c)
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func TestBoundedParallelStableOrder(t *testing.T) {
	var active, max atomic.Int32
	started := make(chan string, 3)
	release := make(chan struct{})
	var ends []string
	cfg := pi.Config{Store: memory.New(), Model: model(3), MaxParallelTools: 2, Events: func(e pi.Event) {
		if e.Type == pi.EventToolEnd {
			ends = append(ends, e.CallID)
		}
	}, Executor: executorFunc(func(_ context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
		n := active.Add(1)
		for n > max.Load() {
			max.CompareAndSwap(max.Load(), n)
		}
		defer active.Add(-1)
		started <- tc.Call.ID
		if tc.Call.ID == "a" {
			<-release
		}
		return pi.ToolResult{Content: tc.Call.ID}, nil
	})}
	done := make(chan error, 1)
	go func() {
		s, e := runtime(t, cfg).Run(context.Background(), request())
		if e == nil && s.Status != pi.RunCompleted {
			e = errors.New("not completed")
		}
		done <- e
	}()
	first := <-started
	second := <-started
	third := <-started
	close(release)
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	if max.Load() != 2 || first == second || third != "c" || reflect.DeepEqual(ends, []string{"a", "b", "c"}) {
		t.Fatalf("parallel=%d starts=%s%s%s ends=%v", max.Load(), first, second, third, ends)
	}
}
func TestSavedOutOfOrderResultNotReexecuted(t *testing.T) {
	store := memory.New()
	bDone := make(chan struct{})
	var bCalls atomic.Int32
	cfg := pi.Config{Store: store, Model: model(2), MaxParallelTools: 2, Executor: executorFunc(func(_ context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
		if tc.Call.ID == "a" {
			<-bDone
			return pi.ToolResult{}, errors.New("remote connection lost")
		}
		bCalls.Add(1)
		close(bDone)
		return pi.ToolResult{Content: "b"}, nil
	})}
	s, e := runtime(t, cfg).Run(context.Background(), request())
	if e == nil || s.Calls[0].Status != pi.ToolRunning || s.Calls[1].Status != pi.ToolReady {
		t.Fatalf("%+v %v", s.Calls, e)
	}
	changed := s.Clone()
	changed.Calls[1].Result.Content = "changed"
	if pi.ValidateTransition(s, changed) == nil {
		t.Fatal("changed saved result accepted")
	}
	cfg.Recovery = pi.Retry
	cfg.Executor = executorFunc(func(_ context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
		if tc.Call.ID == "b" {
			bCalls.Add(1)
		}
		return pi.ToolResult{Content: "a"}, nil
	})
	s, e = runtime(t, cfg).Resume(context.Background(), s.Scope, s.ID)
	if e != nil || s.Status != pi.RunCompleted || bCalls.Load() != 1 {
		t.Fatalf("status=%s bCalls=%d err=%v", s.Status, bCalls.Load(), e)
	}
}
func TestKnownRejectionNoExecution(t *testing.T) {
	for _, parallel := range []int{1, 3} {
		var executions atomic.Int32
		cfg := pi.Config{Store: memory.New(), Model: model(2), MaxParallelTools: parallel, Validator: validatorFunc(func(context.Context, pi.ToolContext) error { return pi.ErrInvalidInput }), Executor: executorFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) {
			executions.Add(1)
			return pi.ToolResult{}, nil
		})}
		s, e := runtime(t, cfg).Run(context.Background(), request())
		if e != nil || executions.Load() != 0 || !s.Messages[2].IsError {
			t.Fatalf("%+v executions=%d %v", s, executions.Load(), e)
		}
	}
}
func TestTimeoutUnknownAndToolRecoveryOverride(t *testing.T) {
	req := request()
	req.Tools[0].Timeout = 5 * time.Millisecond
	req.Tools[0].Recovery = pi.Retry
	cfg := pi.Config{Store: memory.New(), Model: model(1), Executor: executorFunc(func(ctx context.Context, _ pi.ToolContext) (pi.ToolResult, error) {
		<-ctx.Done()
		return pi.ToolResult{}, ctx.Err()
	})}
	s, e := runtime(t, cfg).Run(context.Background(), req)
	if !errors.Is(e, context.DeadlineExceeded) || s.Calls[0].Status != pi.ToolRunning {
		t.Fatalf("%s %v", s.Calls[0].Status, e)
	}
	cfg.Executor = executorFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) {
		return pi.ToolResult{Content: "known"}, nil
	})
	s, e = runtime(t, cfg).Resume(context.Background(), req.Scope, req.ID)
	if e != nil || s.Status != pi.RunCompleted {
		t.Fatalf("%s %v", s.Status, e)
	}
}
func TestSequentialOverrideAndResultLimit(t *testing.T) {
	req := request()
	req.Tools[0].ExecutionMode = pi.ToolExecutionSequential
	req.Tools[0].MaxResultBytes = 4
	var order []string
	cfg := pi.Config{Store: memory.New(), Model: model(3), MaxParallelTools: 3, Executor: executorFunc(func(_ context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
		order = append(order, tc.Call.ID)
		return pi.ToolResult{Content: "too long"}, nil
	})}
	s, e := runtime(t, cfg).Run(context.Background(), req)
	if e != nil || !reflect.DeepEqual(order, []string{"a", "b", "c"}) || !s.Messages[2].IsError {
		t.Fatalf("order=%v err=%v", order, e)
	}
}
func TestStrictJSONAndRegistryPinning(t *testing.T) {
	for _, raw := range []string{`{"a":1,"a":2}`, `{"x":{"a":1,"a":2}}`, `{} true`, `[1,]`} {
		if pi.ValidateJSON(json.RawMessage(raw)) == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	if e := pi.ValidateJSON(json.RawMessage(`{"n":1234567890123456789}`)); e != nil {
		t.Fatal(e)
	}
	var executed bool
	definition := request().Tools[0]
	reg, e := pi.NewToolRegistry([]pi.ToolBinding{{Definition: definition, Executor: executorFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) {
		executed = true
		return pi.ToolResult{}, nil
	})}})
	if e != nil {
		t.Fatal(e)
	}
	definition.Version = "v2"
	result, e := reg.Execute(context.Background(), pi.ToolContext{Call: pi.ToolCall{Name: "f"}, Definition: definition})
	if e != nil || !result.IsError || executed {
		t.Fatal("version drift executed")
	}
}
