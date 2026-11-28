package memory

import (
	"context"
	"fmt"
	"sync"

	pi "github.com/qdxiao/pi-go"
)

type Resources struct {
	mu      sync.RWMutex
	records map[string]pi.Resource
	latest  map[string]string
}

func NewResources() *Resources {
	return &Resources{records: map[string]pi.Resource{}, latest: map[string]string{}}
}
func (s *Resources) Put(ctx context.Context, scope pi.Scope, r pi.Resource) (pi.Resource, error) {
	if e := ctx.Err(); e != nil {
		return pi.Resource{}, e
	}
	if r.Ref.URI == "" || len(r.Content) > 1<<20 {
		return pi.Resource{}, pi.ErrInvalidInput
	}
	hash := pi.ContentHash([]byte(r.Content))
	if r.Hash != "" && r.Hash != hash {
		return pi.Resource{}, pi.ErrInvalidInput
	}
	r.Hash = hash
	if r.Ref.Version == "" {
		r.Ref.Version = hash
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := pi.StorageKey(scope, pi.StorageKey(pi.Scope{ProjectID: r.Ref.Version}, r.Ref.URI))
	if old, ok := s.records[key]; ok && old != r {
		return pi.Resource{}, fmt.Errorf("%w: resource version immutable", pi.ErrConflict)
	}
	s.records[key] = r
	s.latest[pi.StorageKey(scope, r.Ref.URI)] = r.Ref.Version
	return r, nil
}
func (s *Resources) Resolve(ctx context.Context, scope pi.Scope, ref pi.ResourceRef) (pi.Resource, error) {
	if e := ctx.Err(); e != nil {
		return pi.Resource{}, e
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if ref.Version == "" {
		ref.Version = s.latest[pi.StorageKey(scope, ref.URI)]
	}
	r, ok := s.records[pi.StorageKey(scope, pi.StorageKey(pi.Scope{ProjectID: ref.Version}, ref.URI))]
	if !ok {
		return pi.Resource{}, pi.ErrNotFound
	}
	return r, nil
}
func (s *Resources) Delete(ctx context.Context, scope pi.Scope, ref pi.ResourceRef) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := pi.StorageKey(scope, pi.StorageKey(pi.Scope{ProjectID: ref.Version}, ref.URI))
	if _, ok := s.records[key]; !ok {
		return pi.ErrNotFound
	}
	delete(s.records, key)
	latest := pi.StorageKey(scope, ref.URI)
	if s.latest[latest] == ref.Version {
		delete(s.latest, latest)
	}
	return nil
}

var _ pi.ResourceResolver = (*Resources)(nil)
