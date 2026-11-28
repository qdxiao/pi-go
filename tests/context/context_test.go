package context_test

import (
	"context"
	"encoding/json"
	"errors"
	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
	"strings"
	"testing"
	"time"
)

type modelFunc func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error)

func (f modelFunc) Generate(c context.Context, r pi.ModelRequest, e func(string)) (pi.Message, error) {
	return f(c, r, e)
}

type estimateMessages struct{}

func (estimateMessages) Estimate(r pi.ModelRequest) (int, error) { return len(r.Messages), nil }

type builderFunc func(context.Context, pi.ContextInput) (pi.PreparedContext, error)

func (f builderFunc) Build(c context.Context, r pi.ContextInput) (pi.PreparedContext, error) {
	return f(c, r)
}

func TestKnowledgeCASExpiryIsolationAndNoABA(t *testing.T) {
	ctx := context.Background()
	store := memory.NewKnowledge()
	a, b := pi.Scope{TenantID: "a"}, pi.Scope{TenantID: "b"}
	v, e := store.Put(ctx, a, pi.Memory{ID: "fact", Content: "Alice prefers tea", Source: "user"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = store.Put(ctx, a, pi.Memory{ID: "fact", Content: "overwrite", Source: "user"}); !errors.Is(e, pi.ErrConflict) {
		t.Fatal(e)
	}
	if found, e := store.Search(ctx, b, "", 10); e != nil || len(found) != 0 {
		t.Fatal("scope leak", found, e)
	}
	expired := pi.Memory{ID: "expired", Content: "old", Source: "user", ExpiresAt: time.Now().Add(-time.Hour)}
	if _, e = store.Put(ctx, a, expired); e != nil {
		t.Fatal(e)
	}
	found, e := store.Search(ctx, a, "", 10)
	if e != nil || len(found) != 1 || found[0].ID != "fact" {
		t.Fatal(found, e)
	}
	if e = store.Delete(ctx, a, "fact", v.Version); e != nil {
		t.Fatal(e)
	}
	newVersion, e := store.Put(ctx, a, pi.Memory{ID: "fact", Content: "new identity", Source: "user"})
	if e != nil || newVersion.Version == v.Version {
		t.Fatal(newVersion, e)
	}
	v.Content = "stale"
	if _, e = store.Put(ctx, a, v); !errors.Is(e, pi.ErrConflict) {
		t.Fatal("ABA overwrite", e)
	}
}

func TestMemoryPinnedOnResumeAndDeletionAffectsNewContext(t *testing.T) {
	ctx := context.Background()
	scope := pi.Scope{TenantID: "tenant"}
	knowledge := memory.NewKnowledge()
	states := memory.New()
	v, e := knowledge.Put(ctx, scope, pi.Memory{ID: "preference", Content: "old preference", Source: "user-confirmed"})
	if e != nil {
		t.Fatal(e)
	}
	attempts := 0
	var seen []pi.ModelRequest
	model := modelFunc(func(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
		attempts++
		seen = append(seen, r.Clone())
		if attempts == 1 {
			return pi.Message{}, errors.New("provider failure")
		}
		return pi.Message{Role: pi.RoleAssistant, Content: "answer"}, nil
	})
	r, e := pi.New(pi.Config{Store: states, Model: model, Memory: &pi.MemoryConfig{Store: knowledge, Query: func(context.Context, pi.ModelRequest) (string, error) { return "", nil }}})
	if e != nil {
		t.Fatal(e)
	}
	input := pi.Request{ID: "first", Scope: scope, Messages: []pi.Message{{Role: pi.RoleUser, Content: "question"}}}
	s, e := r.Run(ctx, input)
	if !errors.Is(e, pi.ErrModel) || s.Prepared == nil {
		t.Fatal(e)
	}
	oldVersion := v.Version
	v.Content = "new preference"
	v, e = knowledge.Put(ctx, scope, v)
	if e != nil {
		t.Fatal(e)
	}
	s, e = r.Resume(ctx, scope, input.ID)
	if e != nil || len(s.ContextHistory[0].Sources) != 1 || s.ContextHistory[0].Sources[0].Version != oldVersion || !strings.Contains(seen[1].Messages[0].Content, "old preference") {
		t.Fatalf("%+v %v", s, e)
	}
	input.ID = "second"
	s, e = r.Run(ctx, input)
	if e != nil || s.ContextHistory[0].Sources[0].Version != v.Version || !strings.Contains(seen[2].Messages[0].Content, "new preference") {
		t.Fatal(s, e)
	}
	if e = knowledge.Delete(ctx, scope, v.ID, v.Version); e != nil {
		t.Fatal(e)
	}
	input.ID = "third"
	s, e = r.Run(ctx, input)
	if e != nil || len(s.ContextHistory[0].Sources) != 0 || len(seen[3].Messages) != 1 {
		t.Fatal(s, e)
	}
	copy := s.Clone()
	copy.ContextHistory[0].Request.Messages[0].Content = "changed"
	if s.ContextHistory[0].Request.Messages[0].Content != "question" {
		t.Fatal("context audit alias")
	}
}

func TestTrimNeverOrphansToolResults(t *testing.T) {
	messages := []pi.Message{
		{Role: pi.RoleUser, Content: "old"},
		{Role: pi.RoleAssistant, ToolCalls: []pi.ToolCall{{ID: "call", Name: "tool", Arguments: json.RawMessage(`{}`)}}},
		{Role: pi.RoleTool, ToolCallID: "call", Content: "result"},
		{Role: pi.RoleAssistant, Content: "old answer"},
		{Role: pi.RoleUser, Content: "recent"}, {Role: pi.RoleAssistant, Content: "recent answer"},
		{Role: pi.RoleUser, Content: "current"},
	}
	p, e := (pi.DefaultContextBuilder{MaxInputTokens: 3, Estimator: estimateMessages{}}).Build(context.Background(), pi.ContextInput{Request: pi.ModelRequest{Messages: messages}, HistoryCount: 6})
	if e != nil || len(p.Request.Messages) != 3 || p.Request.Messages[0].Content != "recent" {
		t.Fatal(p, e)
	}
}

func TestContextBuilderCannotChangeToolAuthorizationOrScope(t *testing.T) {
	for _, change := range []func(*pi.ModelRequest){func(r *pi.ModelRequest) { r.Scope.TenantID = "other" }, func(r *pi.ModelRequest) {
		r.Tools = []pi.Tool{{Name: "unauthorized", Parameters: json.RawMessage(`{}`)}}
	}} {
		calls := 0
		r, e := pi.New(pi.Config{Store: memory.New(), Model: modelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
			calls++
			return pi.Message{}, nil
		}), ContextBuilder: builderFunc(func(_ context.Context, input pi.ContextInput) (pi.PreparedContext, error) {
			change(&input.Request)
			return pi.PreparedContext{Request: input.Request}, nil
		})})
		if e != nil {
			t.Fatal(e)
		}
		_, e = r.Run(context.Background(), pi.Request{ID: "invalid", Messages: []pi.Message{{Role: pi.RoleUser, Content: "hello"}}})
		if !errors.Is(e, pi.ErrInvalidState) || calls != 0 {
			t.Fatal(e, calls)
		}
	}
}

func TestModelCompactorUsesInjectedModelAndRejectsTools(t *testing.T) {
	compactor := pi.ModelCompactor{Version: "summary-v1", Model: modelFunc(func(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
		if len(r.Tools) != 0 || !strings.Contains(r.Messages[0].Content, "original") {
			t.Fatal(r)
		}
		return pi.Message{Role: pi.RoleAssistant, Content: "summary"}, nil
	})}
	result, e := compactor.Compact(context.Background(), pi.CompactionRequest{SessionID: "s", BranchID: "main", Entries: []pi.Entry{{ID: "e", RunID: "r", Message: pi.Message{Role: pi.RoleUser, Content: "original"}}}})
	if e != nil || result.Content != "summary" || result.Version != "summary-v1" {
		t.Fatal(result, e)
	}
	compactor.Model = modelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
		return pi.Message{Role: pi.RoleAssistant, ToolCalls: []pi.ToolCall{{ID: "bad", Name: "shell", Arguments: json.RawMessage(`{}`)}}}, nil
	})
	if _, e = compactor.Compact(context.Background(), pi.CompactionRequest{}); !errors.Is(e, pi.ErrInvalidState) {
		t.Fatal(e)
	}
}
