package gormstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	pi "github.com/qdxiao/pi-go"
)

func TestRawJSONFormattingSurvivesSQLCheckpoints(t *testing.T) {
	for _, approval := range []bool{false, true} {
		t.Run(map[bool]string{false: "tool", true: "approval"}[approval], func(t *testing.T) {
			store := factory("sqlite", "")(t)
			ctx := context.Background()
			scope := pi.Scope{TenantID: "json-format"}
			model := pi.ModelFunc(func(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
				if r.Messages[len(r.Messages)-1].Role == pi.RoleTool {
					return pi.Message{Role: pi.RoleAssistant, Content: "done"}, nil
				}
				return pi.Message{Version: 2, Role: pi.RoleAssistant, ToolCalls: []pi.ToolCall{{ID: "raw-call", Name: "echo", Arguments: json.RawMessage("{\n  \"query\": \"a<b&c\"\n}")}}, ProviderData: map[string]json.RawMessage{"raw": json.RawMessage(`{ "html": "<tag>&" }`)}}, nil
			})
			registry, e := pi.NewToolRegistry([]pi.ToolBinding{{Definition: pi.Tool{Name: "echo", Version: "1", Parameters: json.RawMessage("{\n \"type\": \"object\", \"properties\": {\"query\":{\"type\":\"string\"}}\n}")}, Executor: pi.ToolExecutorFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) { return pi.ToolResult{Content: "ok"}, nil })}})
			if e != nil {
				t.Fatal(e)
			}
			cfg := pi.Config{Store: store, Model: model, Executor: registry}
			if approval {
				cfg.Policy = pi.PolicyFunc(func(context.Context, pi.ToolContext) error { return pi.ErrApprovalRequired })
			}
			agent, e := pi.New(cfg)
			if e != nil {
				t.Fatal(e)
			}
			s, e := agent.Run(ctx, pi.Request{ID: "raw", Scope: scope, Tools: registry.Tools(), Messages: []pi.Message{{Role: pi.RoleUser, Content: "start"}}})
			if approval {
				if !errors.Is(e, pi.ErrApprovalRequired) || len(s.Approvals) != 1 {
					t.Fatalf("waiting %s %v", s.Status, e)
				}
				s, e = agent.DecideApproval(ctx, scope, s.ID, s.Approvals[0].ID, "reviewer", "ok", true)
				if e != nil {
					t.Fatal(e)
				}
				s, e = agent.Resume(ctx, scope, s.ID)
			}
			if e != nil || s.Status != pi.RunCompleted {
				t.Fatalf("status=%s err=%v", s.Status, e)
			}
			loaded, e := store.Load(ctx, scope, s.ID)
			if e != nil || loaded.Status != pi.RunCompleted {
				t.Fatal(e)
			}
		})
	}
}
