// Package memory provides a concurrency-safe, process-local reference StateStore.
package memory

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	pi "github.com/qdxiao/pi-go"
)

type key struct {
	Scope pi.Scope
	ID    string
}
type record struct {
	snapshot   pi.Snapshot
	lease      string
	generation uint64
	acquiredAt time.Time
}
type Store struct {
	mu       sync.Mutex
	records  map[key]record
	sessions map[key]pi.Session
}

func New() *Store { return &Store{records: make(map[key]record), sessions: make(map[key]pi.Session)} }
func (s *Store) Create(ctx context.Context, v pi.Snapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if v.SessionID != "" {
		return pi.ErrUnsupported
	}
	return s.createLocked(v)
}
func (s *Store) createLocked(v pi.Snapshot) error {
	k := key{v.Scope, v.ID}
	if _, exists := s.records[k]; exists {
		return pi.ErrConflict
	}
	if v.Revision != 0 {
		return pi.ErrConflict
	}
	if v.Version > 0 {
		upgraded, err := pi.UpgradeSnapshot(v)
		if err != nil {
			return errors.Join(pi.ErrInvalidState, err)
		}
		v = upgraded
	}
	copy := v.Clone()
	s.records[k] = record{snapshot: copy}
	return nil
}
func (s *Store) Load(ctx context.Context, scope pi.Scope, id string) (pi.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return pi.Snapshot{}, err
	}
	r, ok := s.records[key{scope, id}]
	if !ok {
		return pi.Snapshot{}, pi.ErrNotFound
	}
	return r.snapshot.Clone(), nil
}
func (s *Store) Acquire(ctx context.Context, scope pi.Scope, id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	k := key{scope, id}
	r, ok := s.records[k]
	if !ok {
		return "", pi.ErrNotFound
	}
	if r.lease != "" {
		return "", pi.ErrBusy
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", err
	}
	r.lease = hex.EncodeToString(token[:])
	r.generation++
	r.acquiredAt = time.Now().UTC()
	s.records[k] = r
	return r.lease, nil
}
func (s *Store) Save(ctx context.Context, v pi.Snapshot, revision uint64, lease string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	k := key{v.Scope, v.ID}
	r, ok := s.records[k]
	if !ok {
		return pi.ErrNotFound
	}
	if lease == "" || lease != r.lease {
		return pi.ErrBusy
	}
	if r.snapshot.Revision != revision || v.Revision != revision {
		return pi.ErrConflict
	}
	if r.snapshot.Version > 0 || v.Version > 0 {
		if err := pi.ValidateTransition(r.snapshot, v); err != nil {
			return errors.Join(pi.ErrInvalidState, err)
		}
	}
	var projected pi.Session
	var sessionKey key
	if v.SessionID != "" {
		sessionKey = key{v.Scope, v.SessionID}
		session, ok := s.sessions[sessionKey]
		if !ok {
			return pi.ErrNotFound
		}
		var err error
		projected, err = pi.ProjectSessionRun(session, r.snapshot, v)
		if err != nil {
			return err
		}
	}
	v.Revision = revision + 1
	copy := v.Clone()
	r.snapshot = copy
	s.records[k] = r
	if v.SessionID != "" {
		s.sessions[sessionKey] = projected
	}
	return nil
}
func (s *Store) Release(ctx context.Context, scope pi.Scope, id, lease string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	k := key{scope, id}
	r, ok := s.records[k]
	if !ok {
		return pi.ErrNotFound
	}
	if lease == "" || lease != r.lease {
		return pi.ErrBusy
	}
	r.lease = ""
	r.acquiredAt = time.Time{}
	s.records[k] = r
	return nil
}

var _ pi.StateStore = (*Store)(nil)
