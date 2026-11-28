package runtime_test

import (
	"context"
	"errors"
	"testing"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
)

type decideFunc func(context.Context, pi.ToolContext) (pi.Recovery, error)

func (f decideFunc) DecideRecovery(ctx context.Context, t pi.ToolContext) (pi.Recovery, error) {
	return f(ctx, t)
}

type resolveFunc func(context.Context, pi.ToolContext) (pi.ToolResult, error)

func (f resolveFunc) Resolve(ctx context.Context, t pi.ToolContext) (pi.ToolResult, error) {
	return f(ctx, t)
}
func TestPerCallRecoveryAndOwnershipFence(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	attempts := 0
	var firstFence uint64
	executor := executorFunc(func(_ context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
		attempts++
		firstFence = tc.Fence
		return pi.ToolResult{}, errors.New("transport unknown")
	})
	r := newRuntime(t, pi.Config{Store: store, Model: modelFunc(toolModel), Executor: executor})
	_, err := r.Run(ctx, toolRequest())
	if !errors.Is(err, pi.ErrTool) || firstFence == 0 {
		t.Fatal(err, firstFence)
	}
	decisions := 0
	r = newRuntime(t, pi.Config{Store: store, Model: modelFunc(toolModel), Executor: executor,
		RecoveryDecider: decideFunc(func(_ context.Context, tc pi.ToolContext) (pi.Recovery, error) {
			decisions++
			if tc.Call.ID != "stable" || tc.Fence <= firstFence {
				t.Fatal(tc)
			}
			return pi.Resolve, nil
		}),
		Resolver: resolveFunc(func(_ context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
			return pi.ToolResult{Content: "resolved remotely"}, nil
		}),
	})
	s, err := r.Resume(ctx, req().Scope, req().ID)
	if err != nil || s.Status != pi.RunCompleted || decisions != 1 || attempts != 1 || s.Messages[2].Content != "resolved remotely" {
		t.Fatalf("%+v %v decisions=%d attempts=%d", s, err, decisions, attempts)
	}
}
