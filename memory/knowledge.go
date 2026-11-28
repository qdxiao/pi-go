package memory

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	pi "github.com/qdxiao/pi-go"
	"sort"
	"strings"
	"sync"
	"time"
)

// Knowledge is an explicit process-local MemoryStore, independent of Run state.
// Versions are opaque CAS tokens; recreating a deleted ID never reuses a token.
type Knowledge struct {
	mu      sync.Mutex
	records map[key]pi.Memory
}

func NewKnowledge() *Knowledge { return &Knowledge{records: map[key]pi.Memory{}} }
func (s *Knowledge) Search(ctx context.Context, scope pi.Scope, query string, limit int) ([]pi.Memory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if limit < 1 || limit > 1000 {
		return nil, pi.ErrInvalidInput
	}
	var result []pi.Memory
	now := time.Now()
	query = strings.ToLower(query)
	for k, m := range s.records {
		if k.Scope == scope && (m.ExpiresAt.IsZero() || now.Before(m.ExpiresAt)) && strings.Contains(strings.ToLower(m.Content), query) {
			result = append(result, m)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	if len(result) > limit {
		result = result[:limit]
	}
	return result, nil
}
func (s *Knowledge) Put(ctx context.Context, scope pi.Scope, v pi.Memory) (pi.Memory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return pi.Memory{}, e
	}
	if v.ID == "" || v.Content == "" || v.Source == "" {
		return pi.Memory{}, pi.ErrInvalidInput
	}
	k := key{scope, v.ID}
	old, exists := s.records[k]
	if (exists && old.Version != v.Version) || (!exists && v.Version != "") {
		return pi.Memory{}, pi.ErrConflict
	}
	var token [16]byte
	if _, e := rand.Read(token[:]); e != nil {
		return pi.Memory{}, e
	}
	v.Version = hex.EncodeToString(token[:])
	s.records[k] = v
	return v, nil
}
func (s *Knowledge) Delete(ctx context.Context, scope pi.Scope, id, version string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return e
	}
	k := key{scope, id}
	old, ok := s.records[k]
	if !ok {
		return pi.ErrNotFound
	}
	if old.Version != version {
		return pi.ErrConflict
	}
	delete(s.records, k)
	return nil
}

var _ pi.MemoryStore = (*Knowledge)(nil)
