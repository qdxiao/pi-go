package contracts

import (
	"context"
	"encoding/json"
	"errors"
	pi "github.com/qdxiao/pi-go"
	"testing"
)

type executorFunc func(context.Context, pi.ToolContext) (pi.ToolResult, error)

func (f executorFunc) Execute(c context.Context, t pi.ToolContext) (pi.ToolResult, error) {
	return f(c, t)
}

func SessionControl(t *testing.T, factory func(*testing.T) pi.StateStore) {
	t.Helper()
	ctx := context.Background()
	scope := pi.Scope{TenantID: "session-control"}
	t.Run("steering_at_model_boundary", func(t *testing.T) {
		store := factory(t).(pi.SessionStore)
		service, _ := pi.NewSessions(store)
		if _, e := service.Create(ctx, scope, "steer"); e != nil {
			t.Fatal(e)
		}
		turns := 0
		r, e := pi.New(pi.Config{Store: store, Model: modelFunc(func(_ context.Context, req pi.ModelRequest, _ func(string)) (pi.Message, error) {
			turns++
			if turns == 1 {
				return pi.Message{Role: pi.RoleAssistant, ToolCalls: []pi.ToolCall{{ID: "tool-call", Name: "tool", Arguments: json.RawMessage(`{}`)}}}, nil
			}
			if len(req.Messages) != 4 || req.Messages[3].Role != pi.RoleUser || req.Messages[3].Content != "redirect" {
				t.Fatal("steering not consumed before next model", req.Messages)
			}
			return pi.Message{Role: pi.RoleAssistant, Content: "redirected"}, nil
		}), Executor: executorFunc(func(_ context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
			if e := service.Steer(ctx, scope, "steer", "", "control-1", []pi.Message{{Role: pi.RoleUser, Content: "redirect"}}); e != nil {
				t.Fatal(e)
			}
			// Forking an unresolved tool batch must not create malformed history.
			if _, e := service.Fork(ctx, scope, "steer", "bad", ""); !errors.Is(e, pi.ErrInvalidState) {
				t.Fatal(e)
			}
			return pi.ToolResult{Content: "tool done"}, nil
		})})
		if e != nil {
			t.Fatal(e)
		}
		s, e := r.Run(ctx, pi.Request{ID: "steered-run", Scope: scope, SessionID: "steer", Messages: []pi.Message{{Role: pi.RoleUser, Content: "start"}}, Tools: []pi.Tool{{Name: "tool", Parameters: json.RawMessage(`{"type":"object"}`)}}})
		if e != nil || s.Status != pi.RunCompleted || len(s.SteeredIDs) != 1 || len(s.Messages) != 5 {
			t.Fatalf("%+v %v", s, e)
		}
		v, _ := service.Load(ctx, scope, "steer")
		if len(v.Entries) != 5 || v.Inputs[0].Status != pi.InputConsumed || v.Inputs[0].RunID != s.ID {
			t.Fatal(v)
		}
	})
	t.Run("late_steering_becomes_followup", func(t *testing.T) {
		store := factory(t).(pi.SessionStore)
		service, _ := pi.NewSessions(store)
		_, e := service.Create(ctx, scope, "late")
		if e != nil {
			t.Fatal(e)
		}
		r, _ := pi.New(pi.Config{Store: store, Model: modelFunc(func(_ context.Context, req pi.ModelRequest, _ func(string)) (pi.Message, error) {
			if req.RunID == "late-first" {
				if e := service.Steer(ctx, scope, "late", "", "late-input", []pi.Message{{Role: pi.RoleUser, Content: "late question"}}); e != nil {
					t.Fatal(e)
				}
			} else if req.Messages[len(req.Messages)-1].Content != "late question" {
				t.Fatal(req.Messages)
			}
			return pi.Message{Role: pi.RoleAssistant, Content: "answer"}, nil
		})})
		if _, e = r.Run(ctx, pi.Request{ID: "late-first", Scope: scope, SessionID: "late", Messages: []pi.Message{{Role: pi.RoleUser, Content: "first"}}}); e != nil {
			t.Fatal(e)
		}
		v, _ := service.Load(ctx, scope, "late")
		if v.Inputs[0].Status != pi.InputQueued {
			t.Fatal("late input lost")
		}
		next, e := r.RunNext(ctx, scope, "late", "")
		if e != nil || next.ID == "late-first" || next.ParentRunID != "late-first" {
			t.Fatalf("%+v %v", next, e)
		}
		v, _ = service.Load(ctx, scope, "late")
		if v.Inputs[0].Status != pi.InputConsumed || len(v.Entries) != 4 {
			t.Fatal(v)
		}
	})
	t.Run("termination_list_and_cascade_delete", func(t *testing.T) {
		store := factory(t).(pi.SessionStore)
		service, _ := pi.NewSessions(store)
		_, e := service.Create(ctx, scope, "delete")
		if e != nil {
			t.Fatal(e)
		}
		r, _ := pi.New(pi.Config{Store: store, Model: modelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
			return pi.Message{}, errors.New("transient")
		})})
		if _, e = r.Run(ctx, pi.Request{ID: "cancel-me", Scope: scope, SessionID: "delete", Messages: []pi.Message{{Role: pi.RoleUser, Content: "input"}}}); !errors.Is(e, pi.ErrModel) {
			t.Fatal(e)
		}
		if e = service.Close(ctx, scope, "delete"); !errors.Is(e, pi.ErrBusy) {
			t.Fatal(e)
		}
		stopped, e := r.Terminate(ctx, scope, "cancel-me", pi.RunCanceled, "host canceled")
		if e != nil || stopped.Status != pi.RunCanceled || stopped.StopReason != "host canceled" {
			t.Fatalf("%+v %v", stopped, e)
		}
		if e = service.Close(ctx, scope, "delete"); e != nil {
			t.Fatal(e)
		}
		admin, ok := store.(pi.SessionAdmin)
		if !ok {
			t.Fatal("SessionAdmin missing")
		}
		closed := true
		page, e := admin.ListSessions(ctx, scope, pi.SessionQuery{Closed: &closed, Limit: 1})
		if e != nil || len(page.Sessions) != 1 {
			t.Fatalf("%+v %v", page, e)
		}
		v := page.Sessions[0]
		if e = admin.DeleteSession(ctx, scope, v.ID, v.Revision+1); !errors.Is(e, pi.ErrConflict) {
			t.Fatal(e)
		}
		if e = admin.DeleteSession(ctx, scope, v.ID, v.Revision); e != nil {
			t.Fatal(e)
		}
		if _, e = store.LoadSession(ctx, scope, v.ID); !errors.Is(e, pi.ErrNotFound) {
			t.Fatal(e)
		}
		if _, e = store.Load(ctx, scope, "cancel-me"); !errors.Is(e, pi.ErrNotFound) {
			t.Fatal("run retained after explicit session cascade", e)
		}
	})
}
