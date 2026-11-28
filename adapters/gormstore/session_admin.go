package gormstore

import (
	"context"
	"encoding/json"
	pi "github.com/qdxiao/pi-go"
	"gorm.io/gorm"
)

func (s *Store) ListSessions(ctx context.Context, scope pi.Scope, q pi.SessionQuery) (pi.SessionPage, error) {
	normal, e := pi.NormalizeRunQuery(pi.RunQuery{After: q.After, Limit: q.Limit})
	if e != nil {
		return pi.SessionPage{}, e
	}
	q.Limit = normal.Limit
	db := s.db.WithContext(ctx).Where("scope_key = ? AND record_key > ?", pi.ScopeKey(scope), q.After)
	if q.Closed != nil {
		db = db.Where("closed = ?", *q.Closed)
	}
	var rows []sessionRow
	if e = db.Order("record_key ASC").Limit(q.Limit + 1).Find(&rows).Error; e != nil {
		return pi.SessionPage{}, e
	}
	page := pi.SessionPage{}
	if len(rows) > q.Limit {
		page.Next = rows[q.Limit-1].Key
		rows = rows[:q.Limit]
	}
	for _, row := range rows {
		var v pi.Session
		if e = json.Unmarshal([]byte(row.Payload), &v); e != nil {
			return pi.SessionPage{}, pi.ErrInvalidState
		}
		if v.Scope != scope || row.Key != pi.StorageKey(scope, v.ID) || v.Revision != row.Revision || v.Closed != row.Closed {
			return pi.SessionPage{}, pi.ErrInvalidState
		}
		if e = pi.ValidateSession(v); e != nil {
			return pi.SessionPage{}, e
		}
		page.Sessions = append(page.Sessions, v)
	}
	return page, nil
}
func (s *Store) DeleteSession(ctx context.Context, scope pi.Scope, id string, revision uint64) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		store := &Store{db: tx}
		v, e := store.LoadSession(ctx, scope, id)
		if e != nil {
			return e
		}
		if v.Revision != revision {
			return pi.ErrConflict
		}
		if !v.Closed {
			return pi.ErrInvalidState
		}
		var rows []runRow
		if e = tx.Where("scope_key = ? AND session_key = ?", pi.ScopeKey(scope), pi.StorageKey(scope, id)).Find(&rows).Error; e != nil {
			return e
		}
		for _, r := range rows {
			if r.Lease != "" {
				return pi.ErrBusy
			}
			if !pi.RunStatus(r.Status).Terminal() {
				return pi.ErrInvalidState
			}
		}
		for _, r := range rows {
			q := tx.Where("record_key = ? AND lease = ? AND revision = ? AND generation = ?", r.Key, "", r.Revision, r.Generation).Delete(&runRow{})
			if q.Error != nil {
				return q.Error
			}
			if q.RowsAffected != 1 {
				return pi.ErrConflict
			}
		}
		q := tx.Where("record_key = ? AND scope_key = ? AND revision = ? AND closed = ?", pi.StorageKey(scope, id), pi.ScopeKey(scope), revision, true).Delete(&sessionRow{})
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected != 1 {
			return pi.ErrConflict
		}
		return nil
	})
}

var _ pi.SessionAdmin = (*Store)(nil)
