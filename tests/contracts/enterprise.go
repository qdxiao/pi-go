package contracts

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	pi "github.com/qdxiao/pi-go"
)

type approvalPolicy struct{}

func (approvalPolicy) Authorize(context.Context, pi.ToolContext) error { return pi.ErrApprovalRequired }
func Enterprise(t *testing.T, factory func(*testing.T) pi.StateStore) {
	t.Helper()
	ctx := context.Background()
	store := factory(t)
	scope := pi.Scope{TenantID: "enterprise-contract"}
	sessions, e := pi.NewSessions(store.(pi.SessionStore))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = sessions.Create(ctx, scope, "s"); e != nil {
		t.Fatal(e)
	}
	count := 0
	cfg := pi.Config{Store: store, Model: toolModel{}, Policy: approvalPolicy{}, Executor: toolExecutor(func(context.Context, pi.ToolContext) (pi.ToolResult, error) {
		count++
		return pi.ToolResult{Content: "known"}, nil
	})}
	r, e := pi.New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	req := requestForEnterprise(scope)
	s, e := r.Run(ctx, req)
	if !errors.Is(e, pi.ErrApprovalRequired) || s.Status != pi.RunWaiting || count != 0 {
		t.Fatalf("%s count=%d %v", s.Status, count, e)
	}
	for len(s.Decisions) < 2 {
		if len(s.Approvals) == 0 {
			t.Fatal("no approval checkpoint")
		}
		pending := s.Approvals[len(s.Approvals)-1]
		r, e = pi.New(cfg)
		if e != nil {
			t.Fatal(e)
		}
		s, e = r.DecideApproval(ctx, scope, s.ID, pending.ID, "host-reviewer", "approved", true)
		if e != nil {
			t.Fatal(e)
		}
		s, e = r.Resume(ctx, scope, s.ID)
		if e != nil && !errors.Is(e, pi.ErrApprovalRequired) {
			t.Fatal(e)
		}
	}
	if s.Status != pi.RunCompleted || count != 2 {
		t.Fatalf("status=%s count=%d", s.Status, count)
	}
	session, e := sessions.Load(ctx, scope, "s")
	if e != nil || session.Branches["main"].ActiveRun != "" {
		t.Fatal("waiting/completion projection", e)
	}
	journal := pi.Journal{Store: store}
	page, e := journal.Replay(ctx, scope, s.ID, 0, 1000)
	if e != nil || len(page.Events) != len(s.Journal) {
		t.Fatal("journal not durably readable", e)
	}
	requested, decided := 0, 0
	for _, event := range page.Events {
		if event.Type == pi.EventApprovalRequested {
			requested++
		}
		if event.Type == pi.EventApprovalDecided {
			decided++
		}
	}
	if requested != 2 || decided != 2 {
		t.Fatalf("approval audit=%d/%d", requested, decided)
	}
	if _, e = journal.Replay(ctx, pi.Scope{TenantID: "other"}, s.ID, 0, 100); !errors.Is(e, pi.ErrNotFound) {
		t.Fatal("cross scope journal", e)
	}
	// Post-commit delivery failure must not undo the known SQL tool result.
	previous := count
	cfg.Policy = nil
	cfg.DurableEvents = pi.DurableEventSinkFunc(func(_ context.Context, event pi.DurableEvent) error {
		if event.Type == pi.EventToolEnd {
			return errors.New("injected bus failure")
		}
		return nil
	})
	r, e = pi.New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	req.ID = "outbox"
	req.SessionID = ""
	s, e = r.Run(ctx, req)
	if e == nil || s.Calls[0].Status != pi.ToolDone {
		t.Fatal("known result lost after delivery failure", e)
	}
	page, e = journal.Replay(ctx, scope, s.ID, 0, 1000)
	if e != nil {
		t.Fatal(e)
	}
	hasEnd := false
	for _, event := range page.Events {
		hasEnd = hasEnd || event.Type == pi.EventToolEnd
	}
	if !hasEnd {
		t.Fatal("SQL committed state missing durable event")
	}
	cfg.DurableEvents = nil
	r, e = pi.New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	s, e = r.Resume(ctx, scope, s.ID)
	if e != nil || s.Status != pi.RunCompleted || count != previous+2 {
		t.Fatalf("SQL replay repeated external action: count=%d %v", count, e)
	}
}

func requestForEnterprise(scope pi.Scope) pi.Request {
	return pi.Request{ID: "enterprise", Scope: scope, SessionID: "s", Messages: []pi.Message{{Role: pi.RoleUser, Content: "test"}}, Tools: []pi.Tool{{Name: "f", Version: "1", Parameters: json.RawMessage(`{"type":"object"}`)}}}
}
