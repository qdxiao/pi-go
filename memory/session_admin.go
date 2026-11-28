package memory

import (
	"context"
	pi "github.com/qdxiao/pi-go"
	"sort"
)

func (s *Store) ListSessions(ctx context.Context, scope pi.Scope, q pi.SessionQuery) (pi.SessionPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return pi.SessionPage{}, e
	}
	normal, e := pi.NormalizeRunQuery(pi.RunQuery{After: q.After, Limit: q.Limit})
	if e != nil {
		return pi.SessionPage{}, e
	}
	q.Limit = normal.Limit
	var all []pi.Session
	for k, v := range s.sessions {
		if k.Scope == scope && pi.StorageKey(scope, k.ID) > q.After && (q.Closed == nil || *q.Closed == v.Closed) {
			all = append(all, v.Clone())
		}
	}
	sort.Slice(all, func(i, j int) bool { return pi.StorageKey(scope, all[i].ID) < pi.StorageKey(scope, all[j].ID) })
	page := pi.SessionPage{Sessions: all}
	if len(all) > q.Limit {
		page.Sessions = all[:q.Limit]
		page.Next = pi.StorageKey(scope, page.Sessions[len(page.Sessions)-1].ID)
	}
	return page, nil
}
func (s *Store) DeleteSession(ctx context.Context, scope pi.Scope, id string, revision uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return e
	}
	k := key{scope, id}
	v, ok := s.sessions[k]
	if !ok {
		return pi.ErrNotFound
	}
	if v.Revision != revision {
		return pi.ErrConflict
	}
	if !v.Closed {
		return pi.ErrInvalidState
	}
	for rk, r := range s.records {
		if rk.Scope == scope && r.snapshot.SessionID == id {
			if r.lease != "" {
				return pi.ErrBusy
			}
			if !r.snapshot.Status.Terminal() {
				return pi.ErrInvalidState
			}
		}
	}
	for rk, r := range s.records {
		if rk.Scope == scope && r.snapshot.SessionID == id {
			delete(s.records, rk)
		}
	}
	delete(s.sessions, k)
	return nil
}

var _ pi.SessionAdmin = (*Store)(nil)
