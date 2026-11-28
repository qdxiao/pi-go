package contracts

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	pi "github.com/qdxiao/pi-go"
)

type modelFunc func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error)

func (f modelFunc) Generate(c context.Context, r pi.ModelRequest, e func(string)) (pi.Message, error) {
	return f(c, r, e)
}
func Sessions(t *testing.T, factory func(*testing.T) pi.StateStore) {
	t.Helper()
	ctx := context.Background()
	scope := pi.Scope{TenantID: "sessions"}
	t.Run("history_fork_and_close", func(t *testing.T) {
		store, ok := factory(t).(pi.SessionStore)
		if !ok {
			t.Fatal("SessionStore missing")
		}
		service, _ := pi.NewSessions(store)
		if _, e := service.Create(ctx, scope, "conversation"); e != nil {
			t.Fatal(e)
		}
		var seen []pi.ModelRequest
		r, e := pi.New(pi.Config{Store: store, Model: modelFunc(func(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
			seen = append(seen, r.Clone())
			return pi.Message{Role: pi.RoleAssistant, Content: "reply:" + r.Messages[len(r.Messages)-1].Content}, nil
		})})
		if e != nil {
			t.Fatal(e)
		}
		run := func(id, branch, text string) pi.Snapshot {
			t.Helper()
			v, e := r.Run(ctx, pi.Request{ID: id, Scope: scope, SessionID: "conversation", BranchID: branch, Messages: []pi.Message{{Role: pi.RoleUser, Content: text}}})
			if e != nil {
				t.Fatal(e)
			}
			if len(v.Messages) != 2 {
				t.Fatal("run duplicated historical transcript", len(v.Messages))
			}
			return v
		}
		run("first", "", "first")
		first, _ := service.Load(ctx, scope, "conversation")
		firstHead := first.Branches["main"].Head
		run("second", "", "second")
		if len(seen[1].Messages) != 3 || seen[1].Messages[0].Content != "first" {
			t.Fatal("history missing")
		}
		if _, e = service.Fork(ctx, scope, "conversation", "alternative", firstHead); e != nil {
			t.Fatal(e)
		}
		if _, e = service.Select(ctx, scope, "conversation", "alternative"); e != nil {
			t.Fatal(e)
		}
		run("fork", "", "fork")
		if len(seen[2].Messages) != 3 || seen[2].Messages[2].Content != "fork" {
			t.Fatal("fork inherited unrelated branch")
		}
		s, _ := service.Load(ctx, scope, "conversation")
		if len(s.Entries) != 6 || s.Branches["main"].Head == s.Branches["alternative"].Head {
			t.Fatal(s)
		}
		history, e := pi.SessionHistory(s, s.Branches["main"].Head)
		if e != nil || len(history) != 4 || history[2].Content != "second" {
			t.Fatalf("%+v %v", history, e)
		}
		if _, e = service.Load(ctx, pi.Scope{TenantID: "other"}, "conversation"); !errors.Is(e, pi.ErrNotFound) {
			t.Fatal(e)
		}
		copy := s.Clone()
		copy.Entries[0].Message.Content = "rewritten"
		if e = store.UpdateSession(ctx, copy, copy.Revision); !errors.Is(e, pi.ErrInvalidState) {
			t.Fatal(e)
		}
		if e = service.Close(ctx, scope, "conversation"); e != nil {
			t.Fatal(e)
		}
		if _, e = r.Run(ctx, pi.Request{ID: "late", Scope: scope, SessionID: "conversation", Messages: []pi.Message{{Role: pi.RoleUser, Content: "late"}}}); !errors.Is(e, pi.ErrTerminal) {
			t.Fatal(e)
		}
	})
	t.Run("durable_queue_and_atomic_admission", func(t *testing.T) {
		store := factory(t).(pi.SessionStore)
		service, _ := pi.NewSessions(store)
		_, e := service.Create(ctx, scope, "queue")
		if e != nil {
			t.Fatal(e)
		}
		input := pi.Request{ID: "queued-run", Messages: []pi.Message{{Role: pi.RoleUser, Content: "queued"}}}
		if e = service.Enqueue(ctx, scope, "queue", "", "input-1", input); e != nil {
			t.Fatal(e)
		}
		if e = service.Enqueue(ctx, scope, "queue", "", "input-1", input); e != nil {
			t.Fatal("queue not idempotent", e)
		}
		before, _ := service.Load(ctx, scope, "queue")
		if len(before.Entries) != 0 || len(before.Inputs) != 1 {
			t.Fatal(before)
		}
		r, _ := pi.New(pi.Config{Store: store, Model: modelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
			return pi.Message{Role: pi.RoleAssistant, Content: "done"}, nil
		})})
		if _, e = r.RunNext(ctx, scope, "queue", ""); e != nil {
			t.Fatal(e)
		}
		after, _ := service.Load(ctx, scope, "queue")
		if after.Inputs[0].Status != pi.InputConsumed || after.Inputs[0].RunID != input.ID || len(after.Entries) != 2 {
			t.Fatal(after)
		}
		if _, e = r.RunNext(ctx, scope, "queue", ""); !errors.Is(e, pi.ErrNotFound) {
			t.Fatal(e)
		}
		if e = service.Enqueue(ctx, scope, "queue", "", "input-2", input); e != nil {
			t.Fatal(e)
		}
		before, _ = service.Load(ctx, scope, "queue")
		if _, e = r.RunNext(ctx, scope, "queue", ""); !errors.Is(e, pi.ErrConflict) {
			t.Fatal(e)
		}
		after, _ = service.Load(ctx, scope, "queue")
		if len(after.Entries) != len(before.Entries) || after.Revision != before.Revision || after.Inputs[1].Status != pi.InputQueued {
			t.Fatal("partial admission", after)
		}
	})
	t.Run("active_branch_and_followup", func(t *testing.T) {
		store := factory(t).(pi.SessionStore)
		service, _ := pi.NewSessions(store)
		_, e := service.Create(ctx, scope, "active")
		if e != nil {
			t.Fatal(e)
		}
		entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		var once sync.Once
		r, _ := pi.New(pi.Config{Store: store, Model: modelFunc(func(_ context.Context, req pi.ModelRequest, _ func(string)) (pi.Message, error) {
			if req.RunID == "active-first" {
				once.Do(func() { close(entered) })
				<-release
			}
			return pi.Message{Role: pi.RoleAssistant, Content: "ok"}, nil
		})})
		go func() {
			_, err := r.Run(ctx, pi.Request{ID: "active-first", Scope: scope, SessionID: "active", Messages: []pi.Message{{Role: pi.RoleUser, Content: "first"}}})
			done <- err
		}()
		<-entered
		_, e = r.Run(ctx, pi.Request{ID: "active-second", Scope: scope, SessionID: "active", Messages: []pi.Message{{Role: pi.RoleUser, Content: "second"}}})
		if !errors.Is(e, pi.ErrBusy) {
			close(release)
			t.Fatal(e)
		}
		if e = service.Enqueue(ctx, scope, "active", "", "later", pi.Request{ID: "followup", Messages: []pi.Message{{Role: pi.RoleUser, Content: "followup"}}}); e != nil {
			close(release)
			t.Fatal(e)
		}
		if e = service.Close(ctx, scope, "active"); !errors.Is(e, pi.ErrBusy) {
			close(release)
			t.Fatal(e)
		}
		close(release)
		if e = <-done; e != nil {
			t.Fatal(e)
		}
		if _, e = r.RunNext(ctx, scope, "active", ""); e != nil {
			t.Fatal(e)
		}
	})
	t.Run("entry_keys_are_unambiguous", func(t *testing.T) {
		store := factory(t).(pi.SessionStore)
		service, _ := pi.NewSessions(store)
		for _, id := range []string{"a:b", "a"} {
			if _, e := service.Create(ctx, scope, id); e != nil {
				t.Fatal(e)
			}
		}
		r, _ := pi.New(pi.Config{Store: store, Model: modelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
			return pi.Message{Role: pi.RoleAssistant, Content: "ok"}, nil
		})})
		for _, pair := range [][2]string{{"a:b", "c"}, {"a", "b:c"}} {
			if _, e := r.Run(ctx, pi.Request{ID: pair[1], Scope: scope, SessionID: pair[0], Messages: []pi.Message{{Role: pi.RoleUser, Content: strings.Join(pair[:], ":")}}}); e != nil {
				t.Fatal(e)
			}
		}
		a, _ := service.Load(ctx, scope, "a:b")
		b, _ := service.Load(ctx, scope, "a")
		if a.Entries[0].ID == b.Entries[0].ID {
			t.Fatal("ambiguous entry key")
		}
	})
}
