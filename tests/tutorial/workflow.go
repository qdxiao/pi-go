package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	pi "github.com/qdxiao/pi-go"
)

// RunOrderWorkflow illustrates one host-controlled execution, not a durable
// workflow engine. A production host must persist stage state and resume the
// existing stage Run rather than call this whole function again with the same ID.
func RunOrderWorkflow(ctx context.Context, extractor, explainer *pi.Runtime, repo OrderRepository, scope pi.Scope, workflowID, userText string) (pi.Snapshot, error) {
	if workflowID == "" {
		return pi.Snapshot{}, pi.ErrInvalidInput
	}
	candidate, err := extractor.Run(ctx, pi.Request{
		ID: workflowID + "-extract", Scope: scope,
		Instructions: "从输入提取订单号。只返回 JSON 对象，唯一字段 order_id。不要执行订单操作。",
		Messages:     []pi.Message{{Role: pi.RoleUser, Content: userText}},
		Metadata:     map[string]string{"workflow_id": workflowID, "stage": "extract"}, MaxTurns: 2,
	})
	if err != nil {
		return candidate, err
	}
	text, err := finalText(candidate)
	if err != nil {
		return candidate, err
	}
	var parsed struct {
		OrderID string `json:"order_id"`
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&parsed); err != nil {
		return candidate, fmt.Errorf("%w: candidate JSON: %v", pi.ErrInvalidInput, err)
	}
	var extra any
	if err = decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return candidate, fmt.Errorf("%w: trailing candidate content", pi.ErrInvalidInput)
	}
	if parsed.OrderID == "" || len(parsed.OrderID) > 64 {
		return candidate, fmt.Errorf("%w: order_id", pi.ErrInvalidInput)
	}
	// This authoritative lookup uses the original authenticated Scope. Even a
	// perfectly formatted model response cannot grant access to another user's order.
	order, err := repo.Find(ctx, scope, parsed.OrderID)
	if err != nil {
		return candidate, err
	}
	body, err := json.Marshal(order)
	if err != nil {
		return candidate, err
	}
	return explainer.Run(ctx, pi.Request{
		ID: workflowID + "-explain", ParentRunID: candidate.ID, Scope: scope,
		Instructions: "根据宿主查询的订单事实解释状态。不要改写金额或执行业务操作。",
		Messages:     []pi.Message{{Role: pi.RoleUser, Content: string(body)}},
		Metadata:     map[string]string{"workflow_id": workflowID, "stage": "explain"}, MaxTurns: 2,
	})
}

func finalText(snapshot pi.Snapshot) (string, error) {
	if snapshot.Status != pi.RunCompleted {
		return "", pi.ErrInvalidState
	}
	for i := len(snapshot.Messages) - 1; i >= 0; i-- {
		message := snapshot.Messages[i]
		if message.Role == pi.RoleAssistant && len(message.ToolCalls) == 0 {
			text := message.Content
			for _, block := range message.Blocks {
				if block.Type != pi.ContentText {
					return "", pi.ErrUnsupported
				}
				text += block.Text
			}
			if text != "" {
				return text, nil
			}
			break
		}
	}
	return "", pi.ErrInvalidState
}
