package memory

import (
	"context"
	pi "github.com/qdxiao/pi-go"
)

func (s *Store) CreateSession(ctx context.Context, v pi.Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return e
	}
	k := key{v.Scope, v.ID}
	if _, ok := s.sessions[k]; ok {
		return pi.ErrConflict
	}
	if v.Revision != 0 {
		return pi.ErrConflict
	}
	if e := pi.ValidateNewSession(v); e != nil {
		return e
	}
	s.sessions[k] = v.Clone()
	return nil
}
func (s *Store) LoadSession(ctx context.Context, scope pi.Scope, id string) (pi.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return pi.Session{}, e
	}
	v, ok := s.sessions[key{scope, id}]
	if !ok {
		return pi.Session{}, pi.ErrNotFound
	}
	return v.Clone(), nil
}
func (s *Store) UpdateSession(ctx context.Context, v pi.Session, revision uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return e
	}
	k := key{v.Scope, v.ID}
	before, ok := s.sessions[k]
	if !ok {
		return pi.ErrNotFound
	}
	if before.Revision != revision || v.Revision != revision {
		return pi.ErrConflict
	}
	if e := pi.ValidateSessionUpdate(before, v); e != nil {
		return e
	}
	v = v.Clone()
	v.Revision++
	s.sessions[k] = v
	return nil
}
func (s *Store) CreateSessionRun(ctx context.Context, v pi.Snapshot, revision uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return e
	}
	k := key{v.Scope, v.SessionID}
	session, ok := s.sessions[k]
	if !ok {
		return pi.ErrNotFound
	}
	if session.Revision != revision {
		return pi.ErrConflict
	}
	updated, e := pi.AdmitSessionRun(session, v)
	if e != nil {
		return e
	}
	if e = s.createLocked(v); e != nil {
		return e
	}
	s.sessions[k] = updated
	return nil
}

var _ pi.SessionStore = (*Store)(nil)
