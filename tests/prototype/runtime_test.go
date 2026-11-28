package pi_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
)

type modelFunc func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error)

func (f modelFunc) Generate(c context.Context, r pi.ModelRequest, e func(string)) (pi.Message, error) {
	return f(c, r, e)
}

type toolFunc func(context.Context, pi.ToolContext) (pi.ToolResult, error)

func (f toolFunc) Execute(c context.Context, t pi.ToolContext) (pi.ToolResult, error) { return f(c, t) }

type resourceFunc func(context.Context, pi.Scope, pi.ResourceRef) (pi.Resource, error)

func (f resourceFunc) Resolve(c context.Context, s pi.Scope, r pi.ResourceRef) (pi.Resource, error) {
	return f(c, s, r)
}

type resolveFunc func(context.Context, pi.ToolContext) (pi.ToolResult, error)

func (f resolveFunc) Resolve(c context.Context, t pi.ToolContext) (pi.ToolResult, error) {
	return f(c, t)
}

type policyFunc func(context.Context, pi.ToolContext) error

func (f policyFunc) Authorize(c context.Context, t pi.ToolContext) error { return f(c, t) }

func request() pi.Request {
	return pi.Request{ID: "run", Scope: pi.Scope{TenantID: "a"}, Messages: []pi.Message{{Role: "user", Content: "order"}}, Tools: []pi.Tool{{Name: "order", Parameters: json.RawMessage(`{"type":"object"}`)}}}
}
func orderModel(_ context.Context, r pi.ModelRequest, emit func(string)) (pi.Message, error) {
	if r.Messages[len(r.Messages)-1].Role == "tool" {
		emit("done")
		return pi.Message{Role: "assistant", Content: "done"}, nil
	}
	return pi.Message{Role: "assistant", ToolCalls: []pi.ToolCall{{ID: "stable-id", Name: "order", Arguments: json.RawMessage(`{}`)}}}, nil
}
func runtime(t *testing.T, cfg pi.Config) *pi.Runtime {
	t.Helper()
	r, err := pi.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func TestToolLoopAndTerminal(t *testing.T) {
	store := memory.New()
	executions := 0
	var events []pi.Event
	r := runtime(t, pi.Config{Store: store, Model: modelFunc(orderModel), Executor: toolFunc(func(_ context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
		executions++
		if tc.Scope.TenantID != "a" || tc.Call.ID != "stable-id" {
			t.Fatal(tc)
		}
		return pi.ToolResult{Content: "created"}, nil
	}), Events: func(e pi.Event) { events = append(events, e) }})
	s, err := r.Run(context.Background(), request())
	if err != nil || s.Status != "completed" || s.Turns != 2 || executions != 1 || len(s.Messages) != 4 {
		t.Fatalf("snapshot=%+v executions=%d err=%v", s, executions, err)
	}
	if len(events) != 5 {
		t.Fatalf("events: %+v", events)
	}
	s.Messages[0].Content = "mutated"
	stored, _ := store.Load(context.Background(), request().Scope, "run")
	if stored.Messages[0].Content != "order" {
		t.Fatal("snapshot alias")
	}
	if _, err := r.Resume(context.Background(), request().Scope, "run"); !errors.Is(err, pi.ErrTerminal) {
		t.Fatal(err)
	}
}

var diskError = errors.New("storage unavailable")

type failingStore struct {
	pi.StateStore
	fail bool
}

func (s *failingStore) Save(ctx context.Context, v pi.Snapshot, rev uint64, lease string) error {
	if s.fail && len(v.Calls) > 0 && v.Calls[0].Status == "done" {
		s.fail = false
		return diskError
	}
	return s.StateStore.Save(ctx, v, rev, lease)
}
func TestSaveFailureSuspendAndRetry(t *testing.T) {
	store := &failingStore{StateStore: memory.New(), fail: true}
	var ids []string
	exec := toolFunc(func(_ context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
		ids = append(ids, tc.Call.ID)
		return pi.ToolResult{Content: "created"}, nil
	})
	cfg := pi.Config{Store: store, Model: modelFunc(orderModel), Executor: exec}
	r := runtime(t, cfg)
	s, err := r.Run(context.Background(), request())
	if !errors.Is(err, diskError) || s.Calls[0].Status != "running" {
		t.Fatalf("%+v %v", s, err)
	}
	s, err = r.Resume(context.Background(), request().Scope, "run")
	if !errors.Is(err, pi.ErrSuspended) || s.Status != "suspended" || len(ids) != 1 {
		t.Fatalf("%+v %v %v", s, err, ids)
	}
	cfg.Recovery = pi.Retry
	s, err = runtime(t, cfg).Resume(context.Background(), request().Scope, "run")
	if err != nil || s.Status != "completed" || len(ids) != 2 || ids[0] != ids[1] {
		t.Fatalf("%+v %v %v", s, err, ids)
	}
}

func TestResolveUnknownWithoutReexecution(t *testing.T) {
	store := &failingStore{StateStore: memory.New(), fail: true}
	count := 0
	cfg := pi.Config{Store: store, Model: modelFunc(orderModel), Executor: toolFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) {
		count++
		return pi.ToolResult{Content: "created"}, nil
	})}
	_, _ = runtime(t, cfg).Run(context.Background(), request())
	cfg.Recovery = pi.Resolve
	cfg.Resolver = resolveFunc(func(_ context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
		if tc.Call.ID != "stable-id" {
			t.Fatal(tc)
		}
		return pi.ToolResult{Content: "queried"}, nil
	})
	s, err := runtime(t, cfg).Resume(context.Background(), request().Scope, "run")
	if err != nil || count != 1 || s.Messages[2].Content != "queried" {
		t.Fatalf("%+v %v count=%d", s, err, count)
	}
}

func TestResourceSnapshotAcrossModelFailure(t *testing.T) {
	store := memory.New()
	loads := 0
	attempts := 0
	transient := errors.New("provider unavailable")
	cfg := pi.Config{Store: store, Resources: resourceFunc(func(_ context.Context, _ pi.Scope, ref pi.ResourceRef) (pi.Resource, error) {
		loads++
		return pi.Resource{Ref: ref, Content: "fixed instructions"}, nil
	}), Model: modelFunc(func(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
		attempts++
		if !strings.Contains(r.Instructions, "fixed instructions") {
			t.Fatal(r.Instructions)
		}
		if attempts == 1 {
			return pi.Message{}, transient
		}
		return pi.Message{Role: "assistant", Content: "ok"}, nil
	})}
	req := pi.Request{ID: "resource", Resources: []pi.ResourceRef{{URI: "s3://bucket/AGENTS.md"}}}
	if _, err := runtime(t, cfg).Run(context.Background(), req); !errors.Is(err, transient) {
		t.Fatal(err)
	}
	cfg.Resources = nil
	s, err := runtime(t, cfg).Resume(context.Background(), req.Scope, req.ID)
	if err != nil || loads != 1 || len(s.Resources) != 1 {
		t.Fatalf("%+v %v loads=%d", s, err, loads)
	}
}

func TestCancellationReleasesLeaseAndKeepsUnknown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	store := memory.New()
	r := runtime(t, pi.Config{Store: store, Model: modelFunc(orderModel), Executor: toolFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) {
		cancel()
		return pi.ToolResult{Content: "possibly created"}, nil
	})})
	s, err := r.Run(ctx, request())
	if !errors.Is(err, context.Canceled) || s.Calls[0].Status != "running" {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err = r.Resume(context.Background(), request().Scope, "run"); !errors.Is(err, pi.ErrSuspended) {
		t.Fatal(err)
	}
}

func TestToolTransportErrorRemainsUnknown(t *testing.T) {
	failure := errors.New("connection reset")
	r := runtime(t, pi.Config{Store: memory.New(), Model: modelFunc(orderModel), Executor: toolFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) { return pi.ToolResult{}, failure })})
	s, err := r.Run(context.Background(), request())
	if !errors.Is(err, failure) || s.Calls[0].Status != "running" {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err = r.Resume(context.Background(), request().Scope, "run"); !errors.Is(err, pi.ErrSuspended) {
		t.Fatal(err)
	}
}

func TestPolicyBeforeExecution(t *testing.T) {
	denied := errors.New("denied")
	calls := 0
	r := runtime(t, pi.Config{Store: memory.New(), Model: modelFunc(orderModel), Policy: policyFunc(func(context.Context, pi.ToolContext) error { return denied }), Executor: toolFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) { calls++; return pi.ToolResult{}, nil })})
	s, err := r.Run(context.Background(), request())
	if !errors.Is(err, denied) || calls != 0 || s.Calls[0].Status != "pending" {
		t.Fatalf("%+v %v calls=%d", s, err, calls)
	}
}

func TestBudget(t *testing.T) {
	count := 0
	r := runtime(t, pi.Config{Store: memory.New(), Model: modelFunc(func(ctx context.Context, req pi.ModelRequest, emit func(string)) (pi.Message, error) {
		count++
		return orderModel(ctx, req, emit)
	}), Executor: toolFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) {
		return pi.ToolResult{Content: "created"}, nil
	})})
	req := request()
	req.MaxTurns = 1
	s, err := r.Run(context.Background(), req)
	if !errors.Is(err, pi.ErrBudget) || count != 1 || s.Calls[0].Status != "done" {
		t.Fatalf("%+v %v count=%d", s, err, count)
	}
}

func TestInvalidModelToolCallsCannotExecute(t *testing.T) {
	for _, call := range []pi.ToolCall{{ID: "1", Name: "shell", Arguments: json.RawMessage(`{}`)}, {ID: "1", Name: "order", Arguments: json.RawMessage(`null`)}, {ID: "1", Name: "order", Arguments: json.RawMessage(`[]`)}, {Name: "order", Arguments: json.RawMessage(`{}`)}} {
		t.Run(call.Name+string(call.Arguments)+call.ID, func(t *testing.T) {
			count := 0
			r := runtime(t, pi.Config{Store: memory.New(), Model: modelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
				return pi.Message{Role: "assistant", ToolCalls: []pi.ToolCall{call}}, nil
			}), Executor: toolFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) { count++; return pi.ToolResult{}, nil })})
			if _, err := r.Run(context.Background(), request()); err == nil || count != 0 {
				t.Fatalf("err=%v count=%d", err, count)
			}
		})
	}
}

func TestInvalidInputDoesNotCreateRun(t *testing.T) {
	store := memory.New()
	r := runtime(t, pi.Config{Store: store, Model: modelFunc(orderModel)})
	req := pi.Request{ID: "bad", Messages: []pi.Message{{Role: "assistant", ToolCalls: []pi.ToolCall{{Arguments: json.RawMessage(`broken`)}}}}}
	if _, err := r.Run(context.Background(), req); err == nil {
		t.Fatal("accepted malformed JSON")
	}
	if _, err := store.Load(context.Background(), req.Scope, req.ID); !errors.Is(err, pi.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestTextOnlyAndCanceledModel(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(map[bool]string{false: "text", true: "cancel"}[canceled], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r := runtime(t, pi.Config{Store: memory.New(), Model: modelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
				if canceled {
					cancel()
				}
				return pi.Message{Role: "assistant", Content: "answer"}, nil
			})})
			s, err := r.Run(ctx, pi.Request{ID: "text", Messages: []pi.Message{{Role: "user", Content: "hello"}}})
			if canceled {
				if !errors.Is(err, context.Canceled) || len(s.Messages) != 1 {
					t.Fatalf("%+v %v", s, err)
				}
			} else if err != nil || s.Status != "completed" || s.Turns != 1 || len(s.Messages) != 2 {
				t.Fatalf("%+v %v", s, err)
			}
		})
	}
}

func TestConcurrentRuntimesDoNotDuplicateTools(t *testing.T) {
	store := memory.New()
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	r := runtime(t, pi.Config{Store: store, Model: modelFunc(orderModel), Executor: toolFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) {
		close(entered)
		<-release
		return pi.ToolResult{Content: "created"}, nil
	})})
	go func() { _, err := r.Run(context.Background(), request()); done <- err }()
	<-entered
	_, err := r.Resume(context.Background(), request().Scope, "run")
	close(release)
	if !errors.Is(err, pi.ErrBusy) {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestKnownBusinessFailureContinues(t *testing.T) {
	r := runtime(t, pi.Config{Store: memory.New(), Model: modelFunc(orderModel), Executor: toolFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) {
		return pi.ToolResult{Content: "order rejected", IsError: true}, nil
	})})
	s, err := r.Run(context.Background(), request())
	if err != nil || s.Status != "completed" || !s.Messages[2].IsError {
		t.Fatalf("%+v %v", s, err)
	}
}
