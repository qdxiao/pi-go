package gormstore_test

import (
	"context"
	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/adapters/gormstore"
	"testing"
)

func TestRunAndSessionRollbackTogether(t *testing.T) {
	ctx := context.Background()
	store := factory("sqlite", "")(t).(*gormstore.Store)
	scope := pi.Scope{TenantID: "atomic"}
	if e := store.CreateSession(ctx, pi.NewSession(scope, "session")); e != nil {
		t.Fatal(e)
	}
	run := pi.Snapshot{Version: pi.CurrentSnapshotVersion, ID: "run", Scope: scope, SessionID: "session", BranchID: "main", Status: pi.RunReady, MaxTurns: 2, Messages: []pi.Message{{Role: pi.RoleUser, Content: "start"}}}
	if e := store.CreateSessionRun(ctx, run, 0); e != nil {
		t.Fatal(e)
	}
	before, e := store.LoadSession(ctx, scope, "session")
	if e != nil {
		t.Fatal(e)
	}
	lease, e := store.Acquire(ctx, scope, "run")
	if e != nil {
		t.Fatal(e)
	}
	if e = store.DB().Exec(`CREATE TRIGGER fail_session_update BEFORE UPDATE ON pi_go_sessions BEGIN SELECT RAISE(ABORT, 'injected projection failure'); END`).Error; e != nil {
		t.Fatal(e)
	}
	next := run.Clone()
	next.ResourcesReady = true
	if e = store.Save(ctx, next, 0, lease); e == nil {
		t.Fatal("injected failure ignored")
	}
	loaded, e := store.Load(ctx, scope, "run")
	if e != nil || loaded.Revision != 0 || loaded.ResourcesReady {
		t.Fatalf("partial run commit: %+v %v", loaded, e)
	}
	after, e := store.LoadSession(ctx, scope, "session")
	if e != nil || after.Revision != before.Revision || after.Branches["main"].Head != before.Branches["main"].Head {
		t.Fatalf("partial session commit: %+v %v", after, e)
	}
	if e = store.DB().Exec("DROP TRIGGER fail_session_update").Error; e != nil {
		t.Fatal(e)
	}
	if e = store.Save(ctx, next, 0, lease); e != nil {
		t.Fatal(e)
	}
	if e = store.Release(ctx, scope, "run", lease); e != nil {
		t.Fatal(e)
	}
}
