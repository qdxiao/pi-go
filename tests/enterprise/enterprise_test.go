package enterprise_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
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

type policyFunc func(context.Context, pi.ToolContext) error

func (f policyFunc) Authorize(c context.Context, t pi.ToolContext) error { return f(c, t) }

type sinkFunc func(context.Context, pi.DurableEvent) error

func (f sinkFunc) Deliver(c context.Context, e pi.DurableEvent) error { return f(c, e) }

type estimatorFunc func(context.Context, pi.ModelRequest) (pi.Usage, error)

func (f estimatorFunc) EstimateUsage(c context.Context, r pi.ModelRequest) (pi.Usage, error) {
	return f(c, r)
}

type costFunc func(context.Context, pi.Scope, pi.ModelInfo, pi.Usage) (pi.Money, error)

func (f costFunc) Quote(c context.Context, s pi.Scope, m pi.ModelInfo, u pi.Usage) (pi.Money, error) {
	return f(c, s, m, u)
}
func runtime(t *testing.T, c pi.Config) *pi.Runtime {
	t.Helper()
	r, e := pi.New(c)
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func request() pi.Request {
	return pi.Request{ID: "enterprise", Scope: pi.Scope{TenantID: "tenant", UserID: "user"}, Messages: []pi.Message{{Role: pi.RoleUser, Content: "secret source body"}}, Tools: []pi.Tool{{Name: "order", Version: "v1", Parameters: json.RawMessage(`{"type":"object"}`)}}}
}
func toolModel(n int) modelFunc {
	return func(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
		if r.Messages[len(r.Messages)-1].Role == pi.RoleTool {
			return pi.Message{Role: pi.RoleAssistant, Content: "done"}, nil
		}
		var calls []pi.ToolCall
		for i := 0; i < n; i++ {
			calls = append(calls, pi.ToolCall{ID: string(rune('a' + i)), Name: "order", Arguments: json.RawMessage(`{"secret":"argument"}`)})
		}
		return pi.Message{Role: pi.RoleAssistant, ToolCalls: calls}, nil
	}
}
func TestDurableApprovalResumeDenyAndRevocation(t *testing.T) {
	for _, mode := range []string{"approve", "deny", "revoke"} {
		t.Run(mode, func(t *testing.T) {
			store := memory.New()
			var executions int
			revoked := false
			cfg := pi.Config{Store: store, Model: toolModel(1), Policy: policyFunc(func(context.Context, pi.ToolContext) error {
				if revoked {
					return pi.ErrPermission
				}
				return pi.ErrApprovalRequired
			}), Executor: executorFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) {
				executions++
				return pi.ToolResult{Content: "created"}, nil
			})}
			r := runtime(t, cfg)
			req := request()
			s, e := r.Run(context.Background(), req)
			if !errors.Is(e, pi.ErrApprovalRequired) || s.Status != pi.RunWaiting || len(s.Approvals) != 1 || executions != 0 {
				t.Fatalf("status=%s requests=%d exec=%d %v", s.Status, len(s.Approvals), executions, e)
			}
			if _, e = r.DecideApproval(context.Background(), pi.Scope{TenantID: "other"}, req.ID, s.Approvals[0].ID, "reviewer", "", true); !errors.Is(e, pi.ErrNotFound) {
				t.Fatalf("cross tenant decision: %v", e)
			}
			withoutPolicy := cfg
			withoutPolicy.Policy = nil
			if waiting, e := runtime(t, withoutPolicy).Resume(context.Background(), req.Scope, req.ID); !errors.Is(e, pi.ErrApprovalRequired) || waiting.Status != pi.RunWaiting || executions != 0 {
				t.Fatal("missing Policy bypassed persisted approval", e)
			}
			s, e = r.DecideApproval(context.Background(), req.Scope, req.ID, s.Approvals[0].ID, "reviewer", "checked", mode != "deny")
			if e != nil {
				t.Fatal(e)
			}
			if _, e = r.DecideApproval(context.Background(), req.Scope, req.ID, s.Approvals[0].ID, "reviewer", "again", true); !errors.Is(e, pi.ErrConflict) {
				t.Fatal(e)
			}
			revoked = mode == "revoke"
			s, e = runtime(t, cfg).Resume(context.Background(), req.Scope, req.ID)
			if mode == "approve" {
				if e != nil || s.Status != pi.RunCompleted || executions != 1 {
					t.Fatalf("%s exec=%d %v", s.Status, executions, e)
				}
			} else if !errors.Is(e, pi.ErrPermission) || executions != 0 {
				t.Fatalf("denied exec=%d %v", executions, e)
			}
		})
	}
}
func TestJournalDeliveryFailureReplayAndNoSecretBodies(t *testing.T) {
	store := memory.New()
	executions := 0
	cfg := pi.Config{Store: store, Model: toolModel(1), Executor: executorFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) {
		executions++
		return pi.ToolResult{Content: "secret tool result"}, nil
	}), DurableEvents: sinkFunc(func(_ context.Context, event pi.DurableEvent) error {
		if event.Type == pi.EventToolEnd {
			return errors.New("subscriber unavailable")
		}
		return nil
	})}
	req := request()
	s, e := runtime(t, cfg).Run(context.Background(), req)
	if e == nil || s.Calls[0].Status != pi.ToolDone || executions != 1 {
		t.Fatalf("%+v %v", s.Calls, e)
	}
	journal := pi.Journal{Store: store}
	cursor := uint64(0)
	ids := map[string]bool{}
	foundEnd := false
	for {
		page, e := journal.Replay(context.Background(), req.Scope, req.ID, cursor, 2)
		if e != nil {
			t.Fatal(e)
		}
		for _, event := range page.Events {
			if event.Sequence != cursor+1 || ids[event.ID] || event.Scope != req.Scope {
				t.Fatal("invalid replay envelope")
			}
			cursor = event.Sequence
			ids[event.ID] = true
			if event.Type == pi.EventToolEnd {
				foundEnd = true
			}
			raw, _ := json.Marshal(event)
			if strings.Contains(string(raw), "secret") {
				t.Fatal("body leaked to default audit")
			}
		}
		if !page.HasMore {
			break
		}
	}
	if !foundEnd {
		t.Fatal("committed tool end not replayable")
	}
	if _, e = journal.Replay(context.Background(), pi.Scope{TenantID: "other"}, req.ID, 0, 100); !errors.Is(e, pi.ErrNotFound) {
		t.Fatal(e)
	}
	cfg.DurableEvents = nil
	s, e = runtime(t, cfg).Resume(context.Background(), req.Scope, req.ID)
	if e != nil || executions != 1 || s.Status != pi.RunCompleted {
		t.Fatalf("exec=%d %s %v", executions, s.Status, e)
	}
}
func TestParallelToolBudget(t *testing.T) {
	var executions atomic.Int32
	req := request()
	req.Budget.MaxToolCalls = 1
	cfg := pi.Config{Store: memory.New(), Model: toolModel(3), MaxParallelTools: 3, Executor: executorFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) {
		executions.Add(1)
		return pi.ToolResult{Content: "done"}, nil
	})}
	s, e := runtime(t, cfg).Run(context.Background(), req)
	if !errors.Is(e, pi.ErrBudget) || executions.Load() != 1 || s.ToolAttempts != 1 || s.Calls[1].Status != pi.ToolPending {
		t.Fatalf("exec=%d attempts=%d calls=%+v %v", executions.Load(), s.ToolAttempts, s.Calls, e)
	}
}
func TestForecastReportedUnknownAndQuotes(t *testing.T) {
	for _, mode := range []string{"forecast", "reported", "unknown", "cost"} {
		t.Run(mode, func(t *testing.T) {
			req := request()
			req.Tools = nil
			req.Budget.MaxTokens = 5
			calls := 0
			cfg := pi.Config{Store: memory.New(), Model: modelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
				calls++
				m := pi.Message{Version: 2, Role: pi.RoleAssistant, Content: "answer", Usage: &pi.Usage{InputTokens: 4, OutputTokens: 3}}
				if mode == "unknown" {
					m.Usage = nil
				}
				return m, nil
			})}
			if mode == "forecast" || mode == "cost" {
				cfg.BudgetEstimator = estimatorFunc(func(context.Context, pi.ModelRequest) (pi.Usage, error) {
					return pi.Usage{InputTokens: 4, OutputTokens: 2}, nil
				})
			}
			if mode == "cost" {
				req.Budget.MaxTokens = 0
				req.Budget.MaxCostMicros = 5
				req.Budget.Currency = "CNY"
				cfg.CostEstimator = costFunc(func(context.Context, pi.Scope, pi.ModelInfo, pi.Usage) (pi.Money, error) {
					return pi.Money{Micros: 6, Currency: "CNY"}, nil
				})
			}
			s, e := runtime(t, cfg).Run(context.Background(), req)
			if !errors.Is(e, pi.ErrBudget) {
				t.Fatalf("%s %v", s.Status, e)
			}
			if mode == "forecast" || mode == "cost" {
				if calls != 0 || len(s.Forecasts) != 1 {
					t.Fatalf("forecast made %d model requests", calls)
				}
			} else if calls != 1 || s.Status != pi.RunCompleted || len(s.Messages) != 2 {
				t.Fatal("reported response was lost")
			}
		})
	}
}
func TestDurationCancelsAndStaysDurable(t *testing.T) {
	req := request()
	req.Tools = nil
	req.Budget.MaxDuration = 10 * time.Millisecond
	r := runtime(t, pi.Config{Store: memory.New(), Model: modelFunc(func(ctx context.Context, _ pi.ModelRequest, _ func(string)) (pi.Message, error) {
		<-ctx.Done()
		return pi.Message{}, ctx.Err()
	})})
	s, e := r.Run(context.Background(), req)
	if !errors.Is(e, pi.ErrBudget) || s.Status != pi.RunInterrupted || s.StartedAt.IsZero() {
		t.Fatalf("%s %v", s.Status, e)
	}
}
