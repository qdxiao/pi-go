package runtime_test

import (
	"context"
	"errors"
	"testing"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
)

type saveFailure struct {
	pi.StateStore
	failure error
}

func (s saveFailure) Save(context.Context, pi.Snapshot, uint64, string) error { return s.failure }

func TestInterruptedCommitFailurePreservesLastSnapshotAndCause(t *testing.T) {
	failure := errors.New("database offline")
	store := saveFailure{StateStore: memory.New(), failure: failure}
	r := newRuntime(t, pi.Config{Store: store, Model: modelFunc(answer)})
	s, err := r.Run(context.Background(), req())
	if !errors.Is(err, failure) || !errors.Is(err, pi.ErrStorage) || s.Revision != 0 || s.Status != pi.RunReady || s.ResourcesReady {
		t.Fatalf("%+v %v", s, err)
	}
	lease, e := store.Acquire(context.Background(), req().Scope, req().ID)
	if e != nil {
		t.Fatal("failed diagnostic commit leaked lease")
	}
	_ = store.Release(context.Background(), req().Scope, req().ID, lease)
}

func TestBeforeCommitVetoDoesNotCommitBusinessHistory(t *testing.T) {
	failure := errors.New("commit veto")
	store := memory.New()
	hookCalls := 0
	r := newRuntime(t, pi.Config{Store: store, Model: modelFunc(answer), Hooks: pi.Hooks{BeforeCommit: func(context.Context, pi.Snapshot) error { hookCalls++; return failure }}})
	s, err := r.Run(context.Background(), req())
	if !errors.Is(err, failure) || !errors.Is(err, pi.ErrHook) || hookCalls != 1 || len(s.Messages) != 1 || s.ResourcesReady || s.Status != pi.RunInterrupted {
		t.Fatalf("%+v %v calls=%d", s, err, hookCalls)
	}
}

func TestStateStoreRejectsVersionDowngrade(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	s := pi.Snapshot{Version: pi.CurrentSnapshotVersion, ID: "run", Status: pi.RunReady, MaxTurns: 1}
	if e := store.Create(ctx, s); e != nil {
		t.Fatal(e)
	}
	lease, e := store.Acquire(ctx, s.Scope, s.ID)
	if e != nil {
		t.Fatal(e)
	}
	s.Version = 0
	if e := store.Save(ctx, s, 0, lease); !errors.Is(e, pi.ErrInvalidState) || !errors.Is(e, pi.ErrUnsupported) {
		t.Fatal(e)
	}
	_ = store.Release(ctx, s.Scope, s.ID, lease)
}

func TestPermissionAndConcurrencyClassification(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	denied := errors.New("denied by host")
	r := newRuntime(t, pi.Config{Store: store, Model: modelFunc(toolModel), Executor: executorFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) {
		t.Fatal("denied tool executed")
		return pi.ToolResult{}, nil
	}), Policy: policyFunc(func(context.Context, pi.ToolContext) error { return denied })})
	s, err := r.Run(ctx, toolRequest())
	var classified *pi.RuntimeError
	if !errors.Is(err, pi.ErrPermission) || !errors.Is(err, denied) || !errors.As(err, &classified) || classified.Kind != pi.KindPermission || s.Calls[0].Status != pi.ToolPending {
		t.Fatalf("%+v %v", s, err)
	}
	lease, e := store.Acquire(ctx, s.Scope, s.ID)
	if e != nil {
		t.Fatal(e)
	}
	_, err = r.Resume(ctx, s.Scope, s.ID)
	if !errors.Is(err, pi.ErrBusy) || !errors.As(err, &classified) || classified.Kind != pi.KindConcurrency {
		t.Fatal(err)
	}
	_ = store.Release(ctx, s.Scope, s.ID, lease)
}
