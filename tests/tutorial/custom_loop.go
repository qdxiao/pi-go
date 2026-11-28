package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	pi "github.com/qdxiao/pi-go"
)

// reviewedLoop keeps its cursor in the checkpoint, not in receiver fields.
// Its plain model answer is reviewed by a host step before explicit completion.
type reviewedLoop struct{}

func (reviewedLoop) Info() pi.LoopInfo { return pi.LoopInfo{Name: "orders.reviewed", Version: "1"} }
func (reviewedLoop) Next(ctx context.Context, v pi.LoopView) (pi.Command, error) {
	if e := ctx.Err(); e != nil {
		return pi.Command{}, e
	}
	s := v.Snapshot
	history := s.Loop.History
	if len(history) == 0 {
		return pi.Command{StepID: "preflight", Kind: pi.StepCustom, Name: "business_preflight", Version: "1"}, nil
	}
	last := history[len(history)-1]
	if last.Command.Name == "review_answer" {
		return pi.Command{StepID: "complete", Kind: pi.StepComplete, Output: last.Result.Output}, nil
	}
	if last.Command.Kind == pi.StepModel {
		for _, call := range s.Calls {
			if call.Status != pi.ToolDone {
				return pi.Command{StepID: fmt.Sprintf("tools-%d", s.Turns), Kind: pi.StepTools}, nil
			}
		}
		input, e := json.Marshal(struct {
			Answer string `json:"answer"`
		}{s.Messages[len(s.Messages)-1].Content})
		if e != nil {
			return pi.Command{}, e
		}
		return pi.Command{StepID: "review", Kind: pi.StepCustom, Name: "review_answer", Version: "1", Input: input}, nil
	}
	return pi.Command{StepID: fmt.Sprintf("model-%d", s.Turns+1), Kind: pi.StepModel}, nil
}
func configureLoop(cfg *pi.Config, mode string) error {
	switch mode {
	case "", "default":
		return nil
	case "reviewed":
	default:
		return fmt.Errorf("unsupported loop %q", mode)
	}
	cfg.Loop = reviewedLoop{}
	cfg.Steps = []pi.StepBinding{
		{Name: "business_preflight", Version: "1", Timeout: time.Second, Executor: pi.StepExecutorFunc(func(ctx context.Context, sc pi.StepContext) (pi.StepResult, error) {
			if sc.Scope.TenantID != "acme" || sc.Scope.UserID != "user-1" {
				return pi.StepResult{}, pi.ErrPermission
			}
			return pi.StepResult{Output: json.RawMessage(`{"account":"active","source":"demo-business-service"}`)}, nil
		})},
		{Name: "review_answer", Version: "1", Timeout: time.Second, Executor: pi.StepExecutorFunc(func(ctx context.Context, sc pi.StepContext) (pi.StepResult, error) {
			var input struct {
				Answer string `json:"answer"`
			}
			if e := json.Unmarshal(sc.Command.Input, &input); e != nil {
				return pi.StepResult{}, e
			}
			// Replace with your own deterministic checks or review service. This demo
			// checks only nonempty text; it does not claim semantic/factual certification.
			if input.Answer == "" {
				return pi.StepResult{IsError: true, Output: json.RawMessage(`{"accepted":false}`)}, nil
			}
			output, e := json.Marshal(struct {
				Accepted bool   `json:"accepted"`
				Answer   string `json:"answer"`
			}{true, input.Answer})
			return pi.StepResult{Output: output}, e
		})},
	}
	return nil
}
