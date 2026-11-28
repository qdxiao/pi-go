package memory

import (
	"context"
	"sort"
	"time"

	pi "github.com/qdxiao/pi-go"
)

func (s *Store) Capabilities() pi.StoreCapabilities {
	return pi.StoreCapabilities{Administrative: true, FormatVersion: pi.CurrentSnapshotVersion}
}
func (s *Store) InspectLease(ctx context.Context, scope pi.Scope, id string) (pi.LeaseInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return pi.LeaseInfo{}, e
	}
	r, ok := s.records[key{scope, id}]
	if !ok {
		return pi.LeaseInfo{}, pi.ErrNotFound
	}
	return pi.LeaseInfo{Token: r.lease, Generation: r.generation, AcquiredAt: r.acquiredAt, Revision: r.snapshot.Revision}, nil
}
func (s *Store) RevokeLease(ctx context.Context, scope pi.Scope, id string, expected pi.LeaseInfo) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return e
	}
	k := key{scope, id}
	r, ok := s.records[k]
	if !ok {
		return pi.ErrNotFound
	}
	if expected.Token == "" {
		return pi.ErrInvalidInput
	}
	if r.lease != expected.Token || r.generation != expected.Generation {
		return pi.ErrBusy
	}
	if r.snapshot.Revision != expected.Revision {
		return pi.ErrConflict
	}
	r.lease = ""
	r.acquiredAt = time.Time{}
	s.records[k] = r
	return nil
}
func (s *Store) ListRuns(ctx context.Context, scope pi.Scope, q pi.RunQuery) (pi.RunPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return pi.RunPage{}, e
	}
	q, e := pi.NormalizeRunQuery(q)
	if e != nil {
		return pi.RunPage{}, e
	}
	var found []pi.Snapshot
	for k, r := range s.records {
		if k.Scope != scope || pi.StorageKey(scope, k.ID) <= q.After {
			continue
		}
		allowed := len(q.Statuses) == 0
		for _, status := range q.Statuses {
			if r.snapshot.Status == status {
				allowed = true
			}
		}
		if allowed {
			found = append(found, r.snapshot.Clone())
		}
	}
	sort.Slice(found, func(i, j int) bool { return pi.StorageKey(scope, found[i].ID) < pi.StorageKey(scope, found[j].ID) })
	page := pi.RunPage{Runs: found}
	if len(found) > q.Limit {
		page.Runs = found[:q.Limit]
		page.Next = pi.StorageKey(scope, page.Runs[len(page.Runs)-1].ID)
	}
	return page, nil
}
func (s *Store) DeleteRun(ctx context.Context, scope pi.Scope, id string, revision uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return e
	}
	k := key{scope, id}
	r, ok := s.records[k]
	if !ok {
		return pi.ErrNotFound
	}
	if r.lease != "" {
		return pi.ErrBusy
	}
	if r.snapshot.Revision != revision {
		return pi.ErrConflict
	}
	if !r.snapshot.Status.Terminal() {
		return pi.ErrInvalidState
	}
	delete(s.records, k)
	return nil
}

var _ pi.StateAdmin = (*Store)(nil)
