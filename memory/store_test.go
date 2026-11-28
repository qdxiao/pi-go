package memory_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
)

func TestIsolationRevisionAndFencing(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	a := pi.Scope{TenantID: "a"}
	b := pi.Scope{TenantID: "b"}
	for _, scope := range []pi.Scope{a, b} {
		if err := store.Create(ctx, pi.Snapshot{Scope: scope, ID: "same", Messages: []pi.Message{{Content: scope.TenantID}}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Load(ctx, pi.Scope{TenantID: "c"}, "same"); !errors.Is(err, pi.ErrNotFound) {
		t.Fatal(err)
	}
	lease, err := store.Acquire(ctx, a, "same")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Acquire(ctx, a, "same"); !errors.Is(err, pi.ErrBusy) {
		t.Fatal(err)
	}
	s, _ := store.Load(ctx, a, "same")
	if err = store.Save(ctx, s, 0, "wrong"); !errors.Is(err, pi.ErrBusy) {
		t.Fatal(err)
	}
	if err = store.Save(ctx, s, 0, lease); err != nil {
		t.Fatal(err)
	}
	if err = store.Save(ctx, s, 0, lease); !errors.Is(err, pi.ErrConflict) {
		t.Fatal(err)
	}
	if err = store.Release(ctx, a, "same", lease); err != nil {
		t.Fatal(err)
	}
	newLease, _ := store.Acquire(ctx, a, "same")
	s, _ = store.Load(ctx, a, "same")
	if err = store.Save(ctx, s, s.Revision, lease); !errors.Is(err, pi.ErrBusy) {
		t.Fatal(err)
	}
	if err = store.Release(ctx, a, "same", lease); !errors.Is(err, pi.ErrBusy) {
		t.Fatal(err)
	}
	if err = store.Release(ctx, a, "same", newLease); err != nil {
		t.Fatal(err)
	}
	other, _ := store.Load(ctx, b, "same")
	if other.Revision != 0 || other.Messages[0].Content != "b" {
		t.Fatal(other)
	}
}

func TestConcurrentAcquireHasOneWinner(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	scope := pi.Scope{}
	if err := store.Create(ctx, pi.Snapshot{ID: "run"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var winners atomic.Int32
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := store.Acquire(ctx, scope, "run")
			if err == nil {
				winners.Add(1)
			} else if !errors.Is(err, pi.ErrBusy) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("winners=%d", winners.Load())
	}
}
