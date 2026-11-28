package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
)

func TestTutorialMemoryAndSQLite(t *testing.T) {
	for _, store := range []string{"memory", "sqlite"} {
		t.Run(store, func(t *testing.T) {
			var output bytes.Buffer
			e := execute(context.Background(), options{Provider: "demo", Store: store, DB: filepath.Join(t.TempDir(), "tutorial.db"), Input: "查询订单 SO-1001"}, &output)
			if e != nil {
				t.Fatal(e)
			}
			if !strings.Contains(output.String(), "199.00 CNY") || !strings.Contains(output.String(), "completed") {
				t.Fatal(output.String())
			}
		})
	}
}

func TestContextTransformsButHooksOnlyObserve(t *testing.T) {
	store := memory.New()
	agent, err := pi.New(pi.Config{
		Store: store, ContextBuilder: referenceBuilder{Base: pi.DefaultContextBuilder{}},
		Model: pi.ModelFunc(func(_ context.Context, req pi.ModelRequest, _ func(string)) (pi.Message, error) {
			if !strings.Contains(req.Instructions, "业务参考规则") || req.Messages[0].Content != "hello" {
				t.Fatalf("unexpected prepared request: %+v", req)
			}
			return pi.Message{Role: pi.RoleAssistant, Content: "ok"}, nil
		}),
		Hooks: pi.Hooks{BeforeModel: func(_ context.Context, req pi.ModelRequest) error {
			req.Messages[0].Content = "ignored mutation"
			return nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := agent.Run(context.Background(), pi.Request{ID: "context-boundary", Messages: []pi.Message{{Role: pi.RoleUser, Content: "hello"}}})
	if err != nil || len(s.ContextHistory) != 1 || len(s.ContextHistory[0].Sources) != 1 {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestApprovalRequiresHostDecisionAndExplicitResume(t *testing.T) {
	ctx := context.Background()
	scope := pi.Scope{TenantID: "acme", UserID: "user-1"}
	store := memory.New()
	registry, err := buildTools(demoOrders{})
	if err != nil {
		t.Fatal(err)
	}
	var executed int
	agent, err := pi.New(pi.Config{Store: store, Model: pi.ModelFunc(demoModel), Policy: pi.PolicyFunc(func(context.Context, pi.ToolContext) error { return pi.ErrApprovalRequired }), Executor: pi.ToolExecutorFunc(func(ctx context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
		executed++
		return registry.Execute(ctx, tc)
	})})
	if err != nil {
		t.Fatal(err)
	}
	s, err := agent.Run(ctx, pi.Request{ID: "approval", Scope: scope, Tools: registry.Tools(), Messages: []pi.Message{{Role: pi.RoleUser, Content: "lookup"}}})
	if !errors.Is(err, pi.ErrApprovalRequired) || s.Status != pi.RunWaiting || executed != 0 {
		t.Fatalf("%+v %v executions=%d", s, err, executed)
	}
	s, err = agent.DecideApproval(ctx, scope, s.ID, s.Approvals[0].ID, "reviewer-1", "tutorial read-only tool", true)
	if err != nil || executed != 0 {
		t.Fatalf("%+v %v executions=%d", s, err, executed)
	}
	s, err = agent.Resume(ctx, scope, s.ID)
	if err != nil || s.Status != pi.RunCompleted || executed != 1 {
		t.Fatalf("%+v %v executions=%d", s, err, executed)
	}
}
func TestBusinessPermissionStaysInHost(t *testing.T) {
	registry, e := buildTools(demoOrders{})
	if e != nil {
		t.Fatal(e)
	}
	result, e := registry.Execute(context.Background(), pi.ToolContext{Scope: pi.Scope{TenantID: "another", UserID: "user-1"}, Definition: registry.Tools()[0], Call: pi.ToolCall{Name: "lookup_order", Arguments: json.RawMessage(`{"order_id":"SO-1001"}`)}})
	if e != nil || !result.IsError || strings.Contains(result.Content, "199.00") {
		t.Fatalf("%+v %v", result, e)
	}
}
