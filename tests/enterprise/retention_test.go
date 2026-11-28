package enterprise_test

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
)

func TestDeleteRunDeletesJournalAndQuotedCosts(t *testing.T) {
	store := memory.New()
	req := request()
	req.Tools = nil
	req.Budget = pi.BudgetLimits{MaxCostMicros: 100, Currency: "CNY"}
	cfg := pi.Config{Store: store, BudgetEstimator: estimatorFunc(func(context.Context, pi.ModelRequest) (pi.Usage, error) {
		return pi.Usage{InputTokens: 2, OutputTokens: 1}, nil
	}), CostEstimator: costFunc(func(context.Context, pi.Scope, pi.ModelInfo, pi.Usage) (pi.Money, error) {
		return pi.Money{Micros: 4, Currency: "CNY"}, nil
	}), Model: modelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
		return pi.Message{Version: 2, Role: pi.RoleAssistant, Content: "known", Usage: &pi.Usage{InputTokens: 2, OutputTokens: 1}}, nil
	})}
	s, e := runtime(t, cfg).Run(context.Background(), req)
	cost, unknown := s.QuotedCost()
	if e != nil || cost.Micros != 4 || unknown != 0 || s.Costs[0].Source != "reported_usage_quote" {
		t.Fatalf("cost=%+v unknown=%d %v", cost, unknown, e)
	}
	report, e := pi.RetainRuns(context.Background(), store, s.Scope, pi.RetentionPolicy{Before: time.Now().Add(time.Hour), DryRun: true})
	if e != nil || len(report.Candidates) != 1 || len(report.Deleted) != 0 {
		t.Fatal("retention dry run", e)
	}
	report, e = pi.RetainRuns(context.Background(), store, s.Scope, pi.RetentionPolicy{Before: time.Now().Add(time.Hour)})
	if e != nil || len(report.Deleted) != 1 {
		t.Fatal("retention delete", e)
	}
	if _, e = (pi.Journal{Store: store}).Replay(context.Background(), s.Scope, s.ID, 0, 100); !errors.Is(e, pi.ErrNotFound) {
		t.Fatal("deleted journal remains accessible", e)
	}
}
func TestKnownUsageExcludesImportedAndSaturates(t *testing.T) {
	s := pi.Snapshot{Turns: 2, Messages: []pi.Message{{Role: pi.RoleAssistant}, {Role: pi.RoleAssistant, Usage: &pi.Usage{InputTokens: math.MaxInt64}}, {Role: pi.RoleAssistant, Usage: &pi.Usage{InputTokens: 10}}}}
	u, unknown := s.KnownUsage()
	if unknown != 0 || u.Total() != math.MaxInt64 {
		t.Fatalf("usage=%+v unknown=%d", u, unknown)
	}
}
