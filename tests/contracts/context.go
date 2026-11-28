package contracts

import (
	"context"
	"errors"
	pi "github.com/qdxiao/pi-go"
	"strings"
	"testing"
)

type compactFunc func(context.Context, pi.CompactionRequest) (pi.Summary, error)

func (f compactFunc) Compact(c context.Context, r pi.CompactionRequest) (pi.Summary, error) {
	return f(c, r)
}

type messageEstimator struct{}

func (messageEstimator) Estimate(r pi.ModelRequest) (int, error) { return len(r.Messages), nil }

func Contexts(t *testing.T, factory func(*testing.T) pi.StateStore) {
	t.Helper()
	ctx := context.Background()
	scope := pi.Scope{TenantID: "context"}
	t.Run("compaction_is_versioned_and_branch_local", func(t *testing.T) {
		store := factory(t).(pi.SessionStore)
		sessions, _ := pi.NewSessions(store)
		_, e := sessions.Create(ctx, scope, "s")
		if e != nil {
			t.Fatal(e)
		}
		var requests []pi.ModelRequest
		model := modelFunc(func(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
			requests = append(requests, r.Clone())
			return pi.Message{Role: pi.RoleAssistant, Content: "answer"}, nil
		})
		r, _ := pi.New(pi.Config{Store: store, Model: model})
		for _, id := range []string{"one", "two"} {
			if _, e = r.Run(ctx, pi.Request{ID: id, Scope: scope, SessionID: "s", Messages: []pi.Message{{Role: pi.RoleUser, Content: id}}}); e != nil {
				t.Fatal(e)
			}
		}
		before, _ := sessions.Load(ctx, scope, "s")
		head := before.Branches["main"].Head
		if _, e = sessions.Fork(ctx, scope, "s", "other", head); e != nil {
			t.Fatal(e)
		}
		summary, e := sessions.Compact(ctx, scope, "s", "main", head, compactFunc(func(_ context.Context, r pi.CompactionRequest) (pi.Summary, error) {
			r.Entries[0].ID = "mutated"
			r.Entries[0].Message.Content = "mutated"
			return pi.Summary{Content: "trusted history summary", Source: "test-compactor", Version: "v1"}, nil
		}))
		if e != nil {
			t.Fatal(e)
		}
		after, _ := sessions.Load(ctx, scope, "s")
		if len(after.Entries) != len(before.Entries) || after.Entries[0].Message.Content != "one" || summary.Covered[0] != before.Entries[0].ID {
			t.Fatal("compaction mutated originals")
		}
		r, _ = pi.New(pi.Config{Store: store, Model: model, ContextBuilder: pi.DefaultContextBuilder{MaxInputTokens: 3, Estimator: messageEstimator{}}})
		out, e := r.Run(ctx, pi.Request{ID: "three", Scope: scope, SessionID: "s", Messages: []pi.Message{{Role: pi.RoleUser, Content: "three"}}})
		if e != nil {
			t.Fatal(e)
		}
		if len(out.ContextHistory) != 1 || len(out.ContextHistory[0].Sources) != 1 || out.ContextHistory[0].Sources[0].ID != summary.ID || !strings.Contains(requests[len(requests)-1].Messages[0].Content, "trusted history summary") {
			t.Fatal("summary not used", out.ContextHistory)
		}
		out, e = r.Run(ctx, pi.Request{ID: "other", Scope: scope, SessionID: "s", BranchID: "other", Messages: []pi.Message{{Role: pi.RoleUser, Content: "other"}}})
		if e != nil {
			t.Fatal(e)
		}
		if len(out.ContextHistory[0].Sources) != 0 || len(requests[len(requests)-1].Messages) > 3 {
			t.Fatal("summary crossed branch or trim failed")
		}
	})
	t.Run("prepared_request_is_reused_after_failure", func(t *testing.T) {
		store := factory(t)
		count := 0
		r, _ := pi.New(pi.Config{Store: store, Model: modelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
			count++
			return pi.Message{}, errors.New("provider down")
		})})
		input := pi.Request{ID: "pinned", Scope: scope, Messages: []pi.Message{{Role: pi.RoleUser, Content: "original"}}}
		first, e := r.Run(ctx, input)
		if !errors.Is(e, pi.ErrModel) || first.Prepared == nil {
			t.Fatalf("%+v %v", first, e)
		}
		fingerprint := first.Prepared.Fingerprint
		r, _ = pi.New(pi.Config{Store: store, Model: modelFunc(func(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
			if r.Messages[0].Content != "original" {
				t.Fatal(r.Messages)
			}
			return pi.Message{Role: pi.RoleAssistant, Content: "ok"}, nil
		}), ContextBuilder: rejectBuilder{}})
		last, e := r.Resume(ctx, scope, input.ID)
		if e != nil || last.Prepared != nil || len(last.ContextHistory) != 1 || last.ContextHistory[0].Fingerprint != fingerprint || count != 1 {
			t.Fatalf("%+v %v", last, e)
		}
	})
	t.Run("required_input_is_not_silently_trimmed", func(t *testing.T) {
		store := factory(t)
		calls := 0
		r, _ := pi.New(pi.Config{Store: store, ContextBuilder: pi.DefaultContextBuilder{MaxInputTokens: 1}, Model: modelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
			calls++
			return pi.Message{}, nil
		})})
		_, e := r.Run(ctx, pi.Request{ID: "oversize", Scope: scope, Messages: []pi.Message{{Role: pi.RoleUser, Content: "protected input"}}})
		if !errors.Is(e, pi.ErrBudget) || calls != 0 {
			t.Fatal(e, calls)
		}
	})
	t.Run("automatic_compaction_is_explicit", func(t *testing.T) {
		store := factory(t).(pi.SessionStore)
		sessions, _ := pi.NewSessions(store)
		_, e := sessions.Create(ctx, scope, "auto")
		if e != nil {
			t.Fatal(e)
		}
		model := modelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
			return pi.Message{Role: pi.RoleAssistant, Content: "answer"}, nil
		})
		r, _ := pi.New(pi.Config{Store: store, Model: model})
		for _, id := range []string{"a", "b", "c"} {
			if _, e = r.Run(ctx, pi.Request{ID: id, Scope: scope, SessionID: "auto", Messages: []pi.Message{{Role: pi.RoleUser, Content: id}}}); e != nil {
				t.Fatal(e)
			}
		}
		count := 0
		r, e = pi.New(pi.Config{Store: store, Model: model, AutoCompact: &pi.AutoCompactionConfig{ThresholdTokens: 1, KeepRecentMessages: 2, Compactor: compactFunc(func(context.Context, pi.CompactionRequest) (pi.Summary, error) {
			count++
			return pi.Summary{Content: "auto summary", Source: "test", Version: "v1"}, nil
		})}})
		if e != nil {
			t.Fatal(e)
		}
		out, e := r.Run(ctx, pi.Request{ID: "d", Scope: scope, SessionID: "auto", Messages: []pi.Message{{Role: pi.RoleUser, Content: "d"}}})
		if e != nil || count != 1 || len(out.ContextHistory[0].Sources) != 1 {
			t.Fatalf("%+v %v count=%d", out, e, count)
		}
	})
}

type rejectBuilder struct{}

func (rejectBuilder) Build(context.Context, pi.ContextInput) (pi.PreparedContext, error) {
	return pi.PreparedContext{}, errors.New("must not rebuild pinned request")
}
