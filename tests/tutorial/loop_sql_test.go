package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/adapters/gormstore"
)

type sqlLoop struct{}

func (sqlLoop) Info() pi.LoopInfo { return pi.LoopInfo{Name: "sql-loop", Version: "1"} }
func (sqlLoop) Next(_ context.Context, v pi.LoopView) (pi.Command, error) {
	switch len(v.Snapshot.Loop.History) {
	case 0:
		return pi.Command{StepID: "lookup", Kind: pi.StepCustom, Name: "lookup", Version: "1", State: json.RawMessage("{\n \"phase\": \"yield\"\n}")}, nil
	case 1:
		return pi.Command{StepID: "yield", Kind: pi.StepYield}, nil
	default:
		return pi.Command{StepID: "complete", Kind: pi.StepComplete, Output: v.Snapshot.Loop.History[0].Result.Output}, nil
	}
}
func TestCustomLoopSQLiteCloseReopenAndImmutableHistory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "loop.db")
	open := func() *gormstore.Store {
		s, e := gormstore.Open("sqlite", path)
		if e != nil {
			t.Fatal(e)
		}
		if e = s.Migrate(ctx); e != nil {
			t.Fatal(e)
		}
		return s
	}
	store := open()
	executions := 0
	cfg := pi.Config{Store: store, Loop: sqlLoop{}, Steps: []pi.StepBinding{{Name: "lookup", Version: "1", Executor: pi.StepExecutorFunc(func(_ context.Context, c pi.StepContext) (pi.StepResult, error) {
		executions++
		return pi.StepResult{Output: json.RawMessage("{\n \"value\": \"<ok>&\"\n}")}, nil
	})}}}
	r, e := pi.New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	scope := pi.Scope{TenantID: "sql"}
	s, e := r.Run(ctx, pi.Request{ID: "loop", Scope: scope})
	if e != nil || s.Status != pi.RunInterrupted || executions != 1 {
		t.Fatalf("%+v %v", s, e)
	}
	db, _ := store.DB().DB()
	if e = db.Close(); e != nil {
		t.Fatal(e)
	}
	store = open()
	defer func() { db, _ := store.DB().DB(); _ = db.Close() }()
	cfg.Store = store
	r, e = pi.New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	s, e = r.Resume(ctx, scope, "loop")
	if e != nil || s.Status != pi.RunCompleted || executions != 1 || !pi.EqualJSON(s.Loop.Result, json.RawMessage(`{"value":"<ok>&"}`)) {
		t.Fatalf("%+v %v executions=%d", s, e, executions)
	}
	// A mutation of the persisted history must be rejected by the SQL adapter.
	// Use a nonterminal checkpoint to test the loop invariant itself.
	s, e = r.Run(ctx, pi.Request{ID: "tamper", Scope: scope})
	if e != nil {
		t.Fatal(e)
	}
	lease, e := store.Acquire(ctx, scope, s.ID)
	if e != nil {
		t.Fatal(e)
	}
	s.Loop.History[0].Result.Output = json.RawMessage(`{"changed":true}`)
	if e = store.Save(ctx, s, s.Revision, lease); e == nil {
		t.Fatal("committed step history was rewritten")
	}
	if e = store.Release(ctx, scope, s.ID, lease); e != nil {
		t.Fatal(e)
	}
	if _, e = store.Load(ctx, pi.Scope{TenantID: "other"}, s.ID); !errors.Is(e, pi.ErrNotFound) {
		t.Fatal(e)
	}
}
