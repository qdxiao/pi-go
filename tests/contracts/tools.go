package contracts

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	pi "github.com/qdxiao/pi-go"
)

type toolModel struct{}

func (toolModel) Generate(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
	if r.Messages[len(r.Messages)-1].Role == pi.RoleTool {
		return pi.Message{Role: pi.RoleAssistant, Content: "done"}, nil
	}
	return pi.Message{Role: pi.RoleAssistant, ToolCalls: []pi.ToolCall{{ID: "first", Name: "f", Arguments: json.RawMessage(`{}`)}, {ID: "second", Name: "f", Arguments: json.RawMessage(`{}`)}}}, nil
}

type toolExecutor func(context.Context, pi.ToolContext) (pi.ToolResult, error)

func (f toolExecutor) Execute(c context.Context, t pi.ToolContext) (pi.ToolResult, error) {
	return f(c, t)
}

// ToolResults verifies durable out-of-order completion and ordered publication.
// It must run against the same backend semantics as normal StateStore commits.
func ToolResults(t *testing.T, factory func(*testing.T) pi.StateStore) {
	t.Helper()
	store := factory(t)
	ctx := context.Background()
	finished := make(chan struct{})
	var secondCalls atomic.Int32
	cfg := pi.Config{Store: store, Model: toolModel{}, MaxParallelTools: 2, Executor: toolExecutor(func(_ context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
		if tc.Call.ID == "first" {
			<-finished
			return pi.ToolResult{}, errors.New("unknown external result")
		}
		secondCalls.Add(1)
		close(finished)
		return pi.ToolResult{Content: "second"}, nil
	})}
	r, e := pi.New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	scope := pi.Scope{TenantID: "tool-results"}
	s, e := r.Run(ctx, pi.Request{ID: "parallel", Scope: scope, Messages: []pi.Message{{Role: pi.RoleUser, Content: "start"}}, Tools: []pi.Tool{{Name: "f", Version: "1", Parameters: json.RawMessage(`{"type":"object"}`)}}})
	if e == nil {
		t.Fatal("expected interruption")
	}
	loaded, e := store.Load(ctx, scope, s.ID)
	if e != nil || loaded.Calls[1].Status != pi.ToolReady || loaded.Calls[1].Result.Content != "second" {
		t.Fatalf("%+v %v", loaded.Calls, e)
	}
	cfg.Recovery = pi.Retry
	cfg.Executor = toolExecutor(func(_ context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
		if tc.Call.ID == "second" {
			secondCalls.Add(1)
		}
		return pi.ToolResult{Content: "first"}, nil
	})
	r, e = pi.New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	s, e = r.Resume(ctx, scope, s.ID)
	if e != nil || s.Status != pi.RunCompleted || secondCalls.Load() != 1 || s.Messages[2].ToolCallID != "first" || s.Messages[3].ToolCallID != "second" {
		t.Fatalf("status=%s secondCalls=%d err=%v", s.Status, secondCalls.Load(), e)
	}
}
