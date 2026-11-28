package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
)

func TestHostWorkflow(t *testing.T) {
	for _, tc := range []struct {
		name, candidate string
		wantOK          bool
	}{
		{"valid", `{"order_id":"SO-1001"}`, true},
		{"injected_identity", `{"order_id":"SO-1001","tenant_id":"another"}`, false},
		{"missing_order", `{"order_id":"SO-9999"}`, false},
		{"trailing_json", `{"order_id":"SO-1001"}{}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := memory.New()
			scope := pi.Scope{TenantID: "acme", UserID: "user-1"}
			explanations := 0
			extractor, err := pi.New(pi.Config{Store: store, Model: pi.ModelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
				return pi.Message{Role: pi.RoleAssistant, Content: tc.candidate}, nil
			})})
			if err != nil {
				t.Fatal(err)
			}
			explainer, err := pi.New(pi.Config{Store: store, Model: pi.ModelFunc(func(_ context.Context, req pi.ModelRequest, _ func(string)) (pi.Message, error) {
				explanations++
				if req.Scope != scope {
					t.Fatalf("scope changed: %+v", req.Scope)
				}
				var order Order
				if err := json.Unmarshal([]byte(req.Messages[0].Content), &order); err != nil {
					t.Fatal(err)
				}
				if order.ID != "SO-1001" || order.Amount != "199.00" {
					t.Fatalf("unverified order: %+v", order)
				}
				return pi.Message{Role: pi.RoleAssistant, Content: "已付款，199.00 CNY。"}, nil
			})})
			if err != nil {
				t.Fatal(err)
			}
			result, err := RunOrderWorkflow(context.Background(), extractor, explainer, demoOrders{}, scope, "workflow-1", "查订单")
			if tc.wantOK {
				if err != nil || explanations != 1 || result.ParentRunID != "workflow-1-extract" {
					t.Fatalf("%+v %v explanations=%d", result, err, explanations)
				}
			} else {
				if err == nil || explanations != 0 {
					t.Fatalf("err=%v explanations=%d", err, explanations)
				}
				if _, err := store.Load(context.Background(), scope, "workflow-1-explain"); !errors.Is(err, pi.ErrNotFound) {
					t.Fatalf("unexpected explanation Run: %v", err)
				}
			}
		})
	}
}
