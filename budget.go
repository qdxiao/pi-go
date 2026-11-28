package pi

import (
	"context"
	"fmt"
	"math"
	"time"
)

type BudgetLimits struct {
	MaxToolCalls             int
	MaxDuration              time.Duration
	MaxTokens, MaxCostMicros int64
	Currency                 string
}
type Money struct {
	Micros   int64
	Currency string
}
type CostRecord struct {
	Turn   int
	Quote  Money
	Known  bool
	Source string
}
type BudgetForecast struct {
	Turn       int
	Usage      Usage
	UsageKnown bool
	Cost       Money
	CostKnown  bool
}
type BudgetEstimator interface {
	EstimateUsage(context.Context, ModelRequest) (Usage, error)
}

// CostEstimator returns host quotes, never provider invoices. Prices are not
// hard-coded in the core and quoted usage may differ from the final bill.
type CostEstimator interface {
	Quote(context.Context, Scope, ModelInfo, Usage) (Money, error)
}
type BudgetPhase string

const (
	BudgetBeforeStep  BudgetPhase = "before_step"
	BudgetBeforeModel BudgetPhase = "before_model"
	BudgetBeforeTool  BudgetPhase = "before_tool"
	BudgetAfterModel  BudgetPhase = "after_model"
)

type BudgetContext struct {
	Snapshot Snapshot
	Phase    BudgetPhase
	Request  *ModelRequest
	Tool     *ToolContext
}
type BudgetPolicy interface {
	CheckBudget(context.Context, BudgetContext) error
}

func validateBudget(b BudgetLimits) error {
	if b.MaxToolCalls < 0 || b.MaxDuration < 0 || b.MaxTokens < 0 || b.MaxCostMicros < 0 || b.MaxCostMicros > 0 && b.Currency == "" {
		return ErrInvalidInput
	}
	return nil
}
func saturatedAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}
func (s Snapshot) QuotedCost() (Money, int) {
	total := Money{Currency: s.Budget.Currency}
	unknown := 0
	for _, record := range s.Costs {
		if !record.Known {
			unknown++
			continue
		}
		if total.Currency == "" {
			total.Currency = record.Quote.Currency
		}
		if total.Currency != record.Quote.Currency {
			unknown++
			continue
		}
		total.Micros = saturatedAdd(total.Micros, record.Quote.Micros)
	}
	return total, unknown
}
func (r *Runtime) checkBudget(ctx context.Context, s Snapshot, phase BudgetPhase, request *ModelRequest, tool *ToolContext) error {
	if s.Budget.MaxDuration > 0 && !s.StartedAt.IsZero() && time.Since(s.StartedAt) >= s.Budget.MaxDuration {
		return fmt.Errorf("%w: run duration", ErrBudget)
	}
	if phase == BudgetBeforeTool && s.Budget.MaxToolCalls > 0 && s.ToolAttempts >= s.Budget.MaxToolCalls {
		return fmt.Errorf("%w: tool dispatches", ErrBudget)
	}
	u, unknown := s.KnownUsage()
	if s.Budget.MaxTokens > 0 && (unknown > 0 || u.Total() > s.Budget.MaxTokens || phase == BudgetBeforeModel && u.Total() >= s.Budget.MaxTokens) {
		return fmt.Errorf("%w: reported tokens exceed limit or are unknown", ErrBudget)
	}
	cost, unknownCost := s.QuotedCost()
	if s.Budget.MaxCostMicros > 0 && (unknownCost > 0 || cost.Micros > s.Budget.MaxCostMicros || phase == BudgetBeforeModel && cost.Micros >= s.Budget.MaxCostMicros) {
		return fmt.Errorf("%w: quoted cost exceeds limit or is unknown", ErrBudget)
	}
	if phase == BudgetBeforeModel && len(s.Forecasts) > 0 {
		f := s.Forecasts[len(s.Forecasts)-1]
		if f.Turn == s.Turns+1 {
			if f.UsageKnown && s.Budget.MaxTokens > 0 && saturatedAdd(u.Total(), f.Usage.Total()) > s.Budget.MaxTokens {
				return fmt.Errorf("%w: forecast tokens", ErrBudget)
			}
			if f.CostKnown && s.Budget.MaxCostMicros > 0 && (f.Cost.Currency != s.Budget.Currency || saturatedAdd(cost.Micros, f.Cost.Micros) > s.Budget.MaxCostMicros) {
				return fmt.Errorf("%w: forecast cost", ErrBudget)
			}
		}
	}
	if r.cfg.BudgetPolicy != nil {
		input := BudgetContext{Snapshot: s.Clone(), Phase: phase}
		if request != nil {
			value := request.Clone()
			input.Request = &value
		}
		if tool != nil {
			value := tool.Clone()
			input.Tool = &value
		}
		if e := r.cfg.BudgetPolicy.CheckBudget(ctx, input); e != nil {
			return e
		}
	}
	return nil
}
func (r *Runtime) forecast(ctx context.Context, s Snapshot, request ModelRequest) (BudgetForecast, error) {
	f := BudgetForecast{Turn: s.Turns + 1}
	if r.cfg.BudgetEstimator == nil {
		return f, nil
	}
	usage, e := r.cfg.BudgetEstimator.EstimateUsage(ctx, request.Clone())
	if e != nil {
		return f, e
	}
	if !usage.Valid() {
		return f, ErrInvalidInput
	}
	f.Usage = usage
	f.UsageKnown = true
	if r.cfg.CostEstimator != nil {
		info := ModelInfo{}
		if m, ok := r.cfg.Model.(ModelDescriber); ok {
			info = m.Info()
		}
		quote, e := r.cfg.CostEstimator.Quote(ctx, s.Scope, info, usage)
		if e != nil {
			return f, e
		}
		if quote.Micros < 0 || quote.Currency == "" || s.Budget.Currency != "" && quote.Currency != s.Budget.Currency {
			return f, ErrInvalidInput
		}
		f.Cost = quote
		f.CostKnown = true
	}
	return f, nil
}
func (r *Runtime) recordCost(ctx context.Context, s Snapshot, msg Message) (Snapshot, error) {
	if r.cfg.CostEstimator == nil {
		return s, nil
	}
	record := CostRecord{Turn: s.Turns, Source: "unknown"}
	var err error
	if msg.Usage != nil {
		info := ModelInfo{}
		if msg.Model != nil {
			info = *msg.Model
		} else if m, ok := r.cfg.Model.(ModelDescriber); ok {
			info = m.Info()
		}
		quote, e := r.cfg.CostEstimator.Quote(ctx, s.Scope, info, *msg.Usage)
		err = e
		if e == nil && quote.Micros >= 0 && quote.Currency != "" && (s.Budget.Currency == "" || s.Budget.Currency == quote.Currency) {
			record.Quote = quote
			record.Known = true
			record.Source = "reported_usage_quote"
		} else if err == nil {
			err = ErrInvalidInput
		}
	}
	s.Costs = append(s.Costs, record)
	return s, err
}
func validateBudgetState(s Snapshot) error {
	if e := validateBudget(s.Budget); e != nil {
		return e
	}
	if s.ToolAttempts < 0 {
		return ErrInvalidState
	}
	last := 0
	for _, f := range s.Forecasts {
		if f.Turn <= last || f.Turn > s.Turns+1 || f.UsageKnown && !f.Usage.Valid() || f.CostKnown && (f.Cost.Micros < 0 || f.Cost.Currency == "") {
			return ErrInvalidState
		}
		last = f.Turn
	}
	last = 0
	for _, cost := range s.Costs {
		if cost.Turn <= last || cost.Turn > s.Turns || cost.Known && (cost.Quote.Micros < 0 || cost.Quote.Currency == "") {
			return ErrInvalidState
		}
		last = cost.Turn
	}
	return nil
}
