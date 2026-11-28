// Package contracts exports behavior suites for host-supplied SDK adapters.
package contracts

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	pi "github.com/qdxiao/pi-go"
)

func Ready(id string, scope pi.Scope) pi.Snapshot {
	return pi.Snapshot{Version: pi.CurrentSnapshotVersion, ID: id, Scope: scope, Status: pi.RunReady, MaxTurns: 5, Messages: []pi.Message{{Role: pi.RoleUser, Content: "original"}}, Metadata: map[string]string{"key": "value"}}
}

// State runs fresh subtests. Factory must return a separate empty store for each.
func State(t *testing.T, factory func(*testing.T) pi.StateStore) {
	t.Helper()
	ctx := context.Background()
	t.Run("isolation_and_copy", func(t *testing.T) {
		s := factory(t)
		a, b := pi.Scope{TenantID: "A", ProjectID: "x"}, pi.Scope{TenantID: "a", ProjectID: "x"}
		for _, scope := range []pi.Scope{a, b} {
			v := Ready("same", scope)
			if e := s.Create(ctx, v); e != nil {
				t.Fatal(e)
			}
			v.Messages[0].Content = "bad"
			v.Metadata["key"] = "bad"
		}
		v, e := s.Load(ctx, a, "same")
		if e != nil || v.Messages[0].Content != "original" || v.Metadata["key"] != "value" {
			t.Fatalf("%+v %v", v, e)
		}
		v.Messages[0].Content = "bad"
		fresh, _ := s.Load(ctx, a, "same")
		if fresh.Messages[0].Content != "original" {
			t.Fatal("load alias")
		}
		if _, e := s.Load(ctx, pi.Scope{TenantID: "A", ProjectID: "other"}, "same"); !errors.Is(e, pi.ErrNotFound) {
			t.Fatal(e)
		}
		if e := s.Create(ctx, Ready("same", a)); !errors.Is(e, pi.ErrConflict) {
			t.Fatal(e)
		}
	})
	t.Run("cas_fencing_and_atomicity", func(t *testing.T) {
		s := factory(t)
		v := Ready("r", pi.Scope{})
		if e := s.Create(ctx, v); e != nil {
			t.Fatal(e)
		}
		lease, e := s.Acquire(ctx, v.Scope, v.ID)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = s.Acquire(ctx, v.Scope, v.ID); !errors.Is(e, pi.ErrBusy) {
			t.Fatal(e)
		}
		next := v.Clone()
		next.ResourcesReady = true
		if e = s.Save(ctx, next, 0, "wrong"); !errors.Is(e, pi.ErrBusy) {
			t.Fatal(e)
		}
		if e = s.Save(ctx, next, 0, lease); e != nil {
			t.Fatal(e)
		}
		if e = s.Save(ctx, next, 0, lease); !errors.Is(e, pi.ErrConflict) {
			t.Fatal(e)
		}
		next, e = s.Load(ctx, v.Scope, v.ID)
		if e != nil {
			t.Fatal(e)
		}
		if next.Revision != 1 || !next.ResourcesReady {
			t.Fatal(next)
		}
		bad := next.Clone()
		bad.Messages[0].Content = "rewritten"
		if e = s.Save(ctx, bad, 1, lease); !errors.Is(e, pi.ErrInvalidState) {
			t.Fatal(e)
		}
		fresh, _ := s.Load(ctx, v.Scope, v.ID)
		if fresh.Revision != 1 || fresh.Messages[0].Content != "original" {
			t.Fatal("invalid write partially committed")
		}
		if e = s.Release(ctx, v.Scope, v.ID, lease); e != nil {
			t.Fatal(e)
		}
		newLease, e := s.Acquire(ctx, v.Scope, v.ID)
		if e != nil || newLease == lease {
			t.Fatal("lease not unique")
		}
		if e = s.Release(ctx, v.Scope, v.ID, lease); !errors.Is(e, pi.ErrBusy) {
			t.Fatal(e)
		}
		if e = s.Save(ctx, fresh, 1, lease); !errors.Is(e, pi.ErrBusy) {
			t.Fatal(e)
		}
		if e = s.Release(ctx, v.Scope, v.ID, newLease); e != nil {
			t.Fatal(e)
		}
	})
	t.Run("one_concurrent_owner", func(t *testing.T) {
		s := factory(t)
		v := Ready("concurrent", pi.Scope{})
		if e := s.Create(ctx, v); e != nil {
			t.Fatal(e)
		}
		var wg sync.WaitGroup
		var winners atomic.Int32
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, e := s.Acquire(ctx, v.Scope, v.ID)
				if e == nil {
					winners.Add(1)
				} else if !errors.Is(e, pi.ErrBusy) {
					t.Error(e)
				}
			}()
		}
		wg.Wait()
		if winners.Load() != 1 {
			t.Fatalf("owners=%d", winners.Load())
		}
	})
	t.Run("cancellation_and_future_versions", func(t *testing.T) {
		s := factory(t)
		c, cancel := context.WithCancel(ctx)
		cancel()
		v := Ready("canceled", pi.Scope{})
		if e := s.Create(c, v); !errors.Is(e, context.Canceled) {
			t.Fatal(e)
		}
		if _, e := s.Load(ctx, v.Scope, v.ID); !errors.Is(e, pi.ErrNotFound) {
			t.Fatal("canceled create wrote")
		}
		v.Version = pi.CurrentSnapshotVersion + 1
		if e := s.Create(ctx, v); !errors.Is(e, pi.ErrUnsupported) {
			t.Fatal(e)
		}
	})
}

func Administrative(t *testing.T, factory func(*testing.T) pi.StateStore) {
	t.Helper()
	ctx := context.Background()
	s := factory(t)
	admin, ok := s.(pi.StateAdmin)
	if !ok {
		t.Fatal("StateAdmin missing")
	}
	v := Ready("lease", pi.Scope{TenantID: "tenant"})
	if e := s.Create(ctx, v); e != nil {
		t.Fatal(e)
	}
	lease, e := s.Acquire(ctx, v.Scope, v.ID)
	if e != nil {
		t.Fatal(e)
	}
	info, e := admin.InspectLease(ctx, v.Scope, v.ID)
	if e != nil || info.Token != lease || info.Generation == 0 || info.AcquiredAt.IsZero() {
		t.Fatalf("%+v %v", info, e)
	}
	next := v.Clone()
	next.Status = pi.RunInterrupted
	if e = s.Save(ctx, next, 0, lease); e != nil {
		t.Fatal(e)
	}
	if e = admin.RevokeLease(ctx, v.Scope, v.ID, info); !errors.Is(e, pi.ErrConflict) {
		t.Fatal("stale admin revision revoked current worker", e)
	}
	info, _ = admin.InspectLease(ctx, v.Scope, v.ID)
	if e = admin.RevokeLease(ctx, v.Scope, v.ID, info); e != nil {
		t.Fatal(e)
	}
	newLease, e := s.Acquire(ctx, v.Scope, v.ID)
	if e != nil {
		t.Fatal(e)
	}
	newInfo, _ := admin.InspectLease(ctx, v.Scope, v.ID)
	if newInfo.Generation <= info.Generation {
		t.Fatal("fence did not advance")
	}
	if e = admin.RevokeLease(ctx, v.Scope, v.ID, info); !errors.Is(e, pi.ErrBusy) {
		t.Fatal(e)
	}
	if e = s.Release(ctx, v.Scope, v.ID, newLease); e != nil {
		t.Fatal(e)
	}
	if e = admin.DeleteRun(ctx, v.Scope, v.ID, 1); !errors.Is(e, pi.ErrInvalidState) {
		t.Fatal("deleted unfinished run", e)
	}
	for _, id := range []string{"a", "b", "c"} {
		r := Ready(id, v.Scope)
		r.Status = pi.RunCanceled
		if e = s.Create(ctx, r); e != nil {
			t.Fatal(e)
		}
	}
	seen := map[string]bool{}
	cursor := ""
	for {
		page, e := admin.ListRuns(ctx, v.Scope, pi.RunQuery{After: cursor, Limit: 1, Statuses: []pi.RunStatus{pi.RunCanceled}})
		if e != nil {
			t.Fatal(e)
		}
		for _, r := range page.Runs {
			if seen[r.ID] {
				t.Fatal("duplicate page entry")
			}
			seen[r.ID] = true
		}
		if page.Next == "" {
			break
		}
		if page.Next == cursor {
			t.Fatal("non-progressing cursor")
		}
		cursor = page.Next
	}
	if len(seen) != 3 {
		t.Fatal(seen)
	}
	if e = admin.DeleteRun(ctx, v.Scope, "a", 1); !errors.Is(e, pi.ErrConflict) {
		t.Fatal(e)
	}
	if e = admin.DeleteRun(ctx, v.Scope, "a", 0); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Load(ctx, v.Scope, "a"); !errors.Is(e, pi.ErrNotFound) {
		t.Fatal(e)
	}
}
