package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
)

// The host supplies the model adapter. This deterministic example needs no keys.
type demoModel struct{}

func (demoModel) Generate(_ context.Context, req pi.ModelRequest, emit func(string)) (pi.Message, error) {
	if req.Messages[len(req.Messages)-1].Role == "tool" {
		emit("订单查询完成")
		return pi.Message{Role: "assistant", Content: "订单状态为已付款。"}, nil
	}
	return pi.Message{Role: "assistant", ToolCalls: []pi.ToolCall{{ID: "lookup-1", Name: "lookup_order", Arguments: json.RawMessage(`{"order_id":"123"}`)}}}, nil
}

type hostTools struct{}

func (hostTools) Execute(_ context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
	// Replace with your authenticated remote HTTP/RPC/MCP client.
	fmt.Printf("tenant=%s tool=%s call=%s\n", tc.Scope.TenantID, tc.Call.Name, tc.Call.ID)
	return pi.ToolResult{Content: `{"status":"paid"}`}, nil
}
func main() {
	runtime, err := pi.New(pi.Config{Model: demoModel{}, Store: memory.New(), Executor: hostTools{}})
	if err != nil {
		log.Fatal(err)
	}
	result, err := runtime.Run(context.Background(), pi.Request{
		ID: "example-1", Scope: pi.Scope{TenantID: "demo"},
		Messages: []pi.Message{{Role: "user", Content: "查询订单 123"}},
		Tools:    []pi.Tool{{Name: "lookup_order", Description: "查询订单", Parameters: json.RawMessage(`{"type":"object","properties":{"order_id":{"type":"string"}},"required":["order_id"]}`)}},
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(result.Messages[len(result.Messages)-1].Content)
}
