package gormstore

import (
	"context"
	"encoding/json"
	"errors"
	pi "github.com/qdxiao/pi-go"
	"gorm.io/gorm"
)

type sessionRow struct {
	Key      string `gorm:"column:record_key;primaryKey;size:64"`
	ScopeKey string `gorm:"size:64;index"`
	Closed   bool   `gorm:"index;not null;default:false"`
	Revision uint64
	Payload  document
}

func (sessionRow) TableName() string { return "pi_go_sessions" }
func (s *Store) CreateSession(ctx context.Context, v pi.Session) error {
	if v.Revision != 0 {
		return pi.ErrConflict
	}
	if e := pi.ValidateNewSession(v); e != nil {
		return e
	}
	payload, e := json.Marshal(v)
	if e != nil {
		return e
	}
	r := sessionRow{Key: pi.StorageKey(v.Scope, v.ID), ScopeKey: pi.ScopeKey(v.Scope), Payload: document(payload)}
	e = s.db.WithContext(ctx).Create(&r).Error
	if errors.Is(e, gorm.ErrDuplicatedKey) {
		return pi.ErrConflict
	}
	return e
}
func (s *Store) LoadSession(ctx context.Context, scope pi.Scope, id string) (pi.Session, error) {
	var r sessionRow
	e := s.db.WithContext(ctx).Where("record_key = ? AND scope_key = ?", pi.StorageKey(scope, id), pi.ScopeKey(scope)).First(&r).Error
	if errors.Is(e, gorm.ErrRecordNotFound) {
		return pi.Session{}, pi.ErrNotFound
	}
	if e != nil {
		return pi.Session{}, e
	}
	var v pi.Session
	if e = json.Unmarshal([]byte(r.Payload), &v); e != nil {
		return pi.Session{}, errors.Join(pi.ErrInvalidState, e)
	}
	if v.Scope != scope || v.ID != id || v.Revision != r.Revision || v.Closed != r.Closed {
		return pi.Session{}, pi.ErrInvalidState
	}
	if e = pi.ValidateSession(v); e != nil {
		return pi.Session{}, e
	}
	return v, nil
}
func (s *Store) casSession(ctx context.Context, v pi.Session, revision uint64) error {
	if v.Revision != revision+1 {
		return pi.ErrConflict
	}
	payload, e := json.Marshal(v)
	if e != nil {
		return e
	}
	q := s.db.WithContext(ctx).Model(&sessionRow{}).Where("record_key = ? AND scope_key = ? AND revision = ?", pi.StorageKey(v.Scope, v.ID), pi.ScopeKey(v.Scope), revision).Updates(map[string]any{"revision": v.Revision, "payload": document(payload), "closed": v.Closed})
	if q.Error != nil {
		return q.Error
	}
	if q.RowsAffected != 1 {
		return pi.ErrConflict
	}
	return nil
}
func (s *Store) UpdateSession(ctx context.Context, v pi.Session, revision uint64) error {
	before, e := s.LoadSession(ctx, v.Scope, v.ID)
	if e != nil {
		return e
	}
	if before.Revision != revision || v.Revision != revision {
		return pi.ErrConflict
	}
	if e = pi.ValidateSessionUpdate(before, v); e != nil {
		return e
	}
	v = v.Clone()
	v.Revision++
	return s.casSession(ctx, v, revision)
}
func (s *Store) CreateSessionRun(ctx context.Context, v pi.Snapshot, revision uint64) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		store := &Store{db: tx}
		session, e := store.LoadSession(ctx, v.Scope, v.SessionID)
		if e != nil {
			return e
		}
		if session.Revision != revision {
			return pi.ErrConflict
		}
		next, e := pi.AdmitSessionRun(session, v)
		if e != nil {
			return e
		}
		if e = store.createPlain(ctx, v); e != nil {
			return e
		}
		return store.casSession(ctx, next, revision)
	})
}
func (s *Store) Save(ctx context.Context, v pi.Snapshot, revision uint64, lease string) error {
	if v.SessionID == "" {
		return s.savePlain(ctx, v, revision, lease)
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		store := &Store{db: tx}
		raw, e := store.row(ctx, v.Scope, v.ID)
		if e != nil {
			return e
		}
		if lease == "" || raw.Lease != lease {
			return pi.ErrBusy
		}
		if raw.Revision != revision || v.Revision != revision {
			return pi.ErrConflict
		}
		before, e := decode(raw, v.Scope, v.ID)
		if e != nil {
			return e
		}
		session, e := store.LoadSession(ctx, v.Scope, v.SessionID)
		if e != nil {
			return e
		}
		next, e := pi.ProjectSessionRun(session, before, v)
		if e != nil {
			return e
		}
		if e = store.savePlain(ctx, v, revision, lease); e != nil {
			return e
		}
		return store.casSession(ctx, next, session.Revision)
	})
}

var _ pi.SessionStore = (*Store)(nil)
