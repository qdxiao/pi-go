// Package gormstore is an optional SQL StateStore adapter. The root SDK does not
// import GORM or any driver. Hosts own DB connection and migration lifecycles.
package gormstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	pi "github.com/qdxiao/pi-go"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

const SchemaVersion = 2

type document string

func (document) GormDataType() string { return "text" }
func (document) GormDBDataType(db *gorm.DB, _ *schema.Field) string {
	if db.Dialector.Name() == "mysql" {
		return "LONGTEXT"
	}
	return "TEXT"
}

type runRow struct {
	Key        string `gorm:"column:record_key;primaryKey;size:64"`
	ScopeKey   string `gorm:"size:64;index:pi_runs_scope_key"`
	SessionKey string `gorm:"size:64;index;not null;default:''"`
	Revision   uint64
	Status     string `gorm:"size:32;index"`
	Lease      string `gorm:"size:64;not null;default:''"`
	Generation uint64
	AcquiredAt int64
	Format     uint
	Payload    document
}

func (runRow) TableName() string { return "pi_go_runs" }

type schemaRow struct {
	ID      string `gorm:"primaryKey;size:32"`
	Version uint
}

func (schemaRow) TableName() string { return "pi_go_schema" }

type Store struct{ db *gorm.DB }

func New(db *gorm.DB) (*Store, error) {
	if db == nil {
		return nil, pi.ErrInvalidInput
	}
	clone := db.Session(&gorm.Session{NewDB: true})
	cfg := *clone.Config
	cfg.TranslateError = true
	clone.Config = &cfg
	return &Store{db: clone}, nil
}
func (s *Store) DB() *gorm.DB { return s.db }
func (s *Store) Capabilities() pi.StoreCapabilities {
	return pi.StoreCapabilities{Durable: true, MultiProcess: true, Administrative: true, FormatVersion: pi.CurrentSnapshotVersion}
}

// Migrate is explicit and additive. It rejects a future schema before DDL.
// Hosts should coordinate schema migrations separately from worker startup.
func (s *Store) Migrate(ctx context.Context) error {
	db := s.db.WithContext(ctx)
	if db.Migrator().HasTable(&schemaRow{}) {
		var row schemaRow
		err := db.Where("id = ?", "state").First(&row).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil && row.Version > SchemaVersion {
			return pi.ErrUnsupported
		}
	}
	if err := db.AutoMigrate(&schemaRow{}, &runRow{}, &sessionRow{}); err != nil {
		return err
	}
	var row schemaRow
	err := db.Where("id = ?", "state").First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = db.Create(&schemaRow{ID: "state", Version: SchemaVersion}).Error
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return s.checkSchema(ctx)
		}
		return err
	}
	if err != nil {
		return err
	}
	if row.Version > SchemaVersion {
		return pi.ErrUnsupported
	}
	return db.Model(&schemaRow{}).Where("id = ? AND version = ?", "state", row.Version).Update("version", SchemaVersion).Error
}
func (s *Store) checkSchema(ctx context.Context) error {
	var r schemaRow
	if e := s.db.WithContext(ctx).Where("id = ?", "state").First(&r).Error; e != nil {
		return e
	}
	if r.Version != SchemaVersion {
		return pi.ErrUnsupported
	}
	return nil
}
func (s *Store) query(ctx context.Context, scope pi.Scope, id string) *gorm.DB {
	return s.db.WithContext(ctx).Where("record_key = ? AND scope_key = ?", pi.StorageKey(scope, id), pi.ScopeKey(scope))
}
func (s *Store) row(ctx context.Context, scope pi.Scope, id string) (runRow, error) {
	var r runRow
	e := s.query(ctx, scope, id).First(&r).Error
	if errors.Is(e, gorm.ErrRecordNotFound) {
		e = pi.ErrNotFound
	}
	return r, e
}
func decode(r runRow, scope pi.Scope, id string) (pi.Snapshot, error) {
	if r.Format > pi.CurrentSnapshotVersion {
		return pi.Snapshot{}, pi.ErrUnsupported
	}
	var snapshot pi.Snapshot
	if err := json.Unmarshal([]byte(r.Payload), &snapshot); err != nil {
		return pi.Snapshot{}, errors.Join(pi.ErrInvalidState, err)
	}
	if snapshot.Version != r.Format || snapshot.Scope != scope || snapshot.ID != id || snapshot.Revision != r.Revision || string(snapshot.Status) != r.Status {
		return pi.Snapshot{}, pi.ErrInvalidState
	}
	expectedSession := ""
	if snapshot.SessionID != "" {
		expectedSession = pi.StorageKey(scope, snapshot.SessionID)
	}
	if r.SessionKey != expectedSession {
		return pi.Snapshot{}, pi.ErrInvalidState
	}
	u, e := pi.UpgradeSnapshot(snapshot)
	if e != nil {
		return pi.Snapshot{}, errors.Join(pi.ErrInvalidState, e)
	}
	return u, nil
}
func (s *Store) Create(ctx context.Context, v pi.Snapshot) error {
	if v.SessionID != "" {
		return pi.ErrUnsupported
	}
	return s.createPlain(ctx, v)
}
func (s *Store) createPlain(ctx context.Context, v pi.Snapshot) error {
	if v.Revision != 0 {
		return pi.ErrConflict
	}
	v, e := pi.UpgradeSnapshot(v)
	if e != nil {
		return errors.Join(pi.ErrInvalidState, e)
	}
	payload, e := json.Marshal(v)
	if e != nil {
		return e
	}
	r := runRow{Key: pi.StorageKey(v.Scope, v.ID), ScopeKey: pi.ScopeKey(v.Scope), Status: string(v.Status), Format: v.Version, Payload: document(payload)}
	if v.SessionID != "" {
		r.SessionKey = pi.StorageKey(v.Scope, v.SessionID)
	}
	e = s.db.WithContext(ctx).Create(&r).Error
	if errors.Is(e, gorm.ErrDuplicatedKey) {
		return pi.ErrConflict
	}
	return e
}
func (s *Store) Load(ctx context.Context, scope pi.Scope, id string) (pi.Snapshot, error) {
	r, e := s.row(ctx, scope, id)
	if e != nil {
		return pi.Snapshot{}, e
	}
	return decode(r, scope, id)
}
func (s *Store) Acquire(ctx context.Context, scope pi.Scope, id string) (string, error) {
	var bytes [24]byte
	if _, e := rand.Read(bytes[:]); e != nil {
		return "", e
	}
	token := hex.EncodeToString(bytes[:])
	q := s.query(ctx, scope, id).Model(&runRow{}).Where("lease = ?", "").Updates(map[string]any{"lease": token, "generation": gorm.Expr("generation + 1"), "acquired_at": time.Now().UTC().UnixNano()})
	if q.Error != nil {
		return "", q.Error
	}
	if q.RowsAffected == 1 {
		return token, nil
	}
	if _, e := s.row(ctx, scope, id); e != nil {
		return "", e
	}
	return "", pi.ErrBusy
}
func (s *Store) savePlain(ctx context.Context, v pi.Snapshot, revision uint64, lease string) error {
	r, e := s.row(ctx, v.Scope, v.ID)
	if e != nil {
		return e
	}
	if lease == "" || lease != r.Lease {
		return pi.ErrBusy
	}
	if r.Revision != revision || v.Revision != revision {
		return pi.ErrConflict
	}
	before, e := decode(r, v.Scope, v.ID)
	if e != nil {
		return e
	}
	if e = pi.ValidateTransition(before, v); e != nil {
		return errors.Join(pi.ErrInvalidState, e)
	}
	v = v.Clone()
	v.Revision++
	payload, e := json.Marshal(v)
	if e != nil {
		return e
	}
	q := s.query(ctx, v.Scope, v.ID).Model(&runRow{}).Where("lease = ? AND revision = ? AND generation = ?", lease, revision, r.Generation).Updates(map[string]any{"payload": document(payload), "format": v.Version, "revision": v.Revision, "status": string(v.Status)})
	if q.Error != nil {
		return q.Error
	}
	if q.RowsAffected == 1 {
		return nil
	}
	fresh, e := s.row(ctx, v.Scope, v.ID)
	if e != nil {
		return e
	}
	if fresh.Lease != lease || fresh.Generation != r.Generation {
		return pi.ErrBusy
	}
	return pi.ErrConflict
}
func (s *Store) Release(ctx context.Context, scope pi.Scope, id, lease string) error {
	if lease == "" {
		return pi.ErrBusy
	}
	q := s.query(ctx, scope, id).Model(&runRow{}).Where("lease = ?", lease).Updates(map[string]any{"lease": "", "acquired_at": 0})
	if q.Error != nil {
		return q.Error
	}
	if q.RowsAffected == 1 {
		return nil
	}
	if _, e := s.row(ctx, scope, id); e != nil {
		return e
	}
	return pi.ErrBusy
}
func (s *Store) InspectLease(ctx context.Context, scope pi.Scope, id string) (pi.LeaseInfo, error) {
	r, e := s.row(ctx, scope, id)
	if e != nil {
		return pi.LeaseInfo{}, e
	}
	info := pi.LeaseInfo{Token: r.Lease, Generation: r.Generation, Revision: r.Revision}
	if r.AcquiredAt != 0 {
		info.AcquiredAt = time.Unix(0, r.AcquiredAt).UTC()
	}
	return info, nil
}
func (s *Store) RevokeLease(ctx context.Context, scope pi.Scope, id string, expected pi.LeaseInfo) error {
	if expected.Token == "" {
		return pi.ErrInvalidInput
	}
	q := s.query(ctx, scope, id).Model(&runRow{}).Where("lease = ? AND generation = ? AND revision = ?", expected.Token, expected.Generation, expected.Revision).Updates(map[string]any{"lease": "", "acquired_at": 0})
	if q.Error != nil {
		return q.Error
	}
	if q.RowsAffected == 1 {
		return nil
	}
	r, e := s.row(ctx, scope, id)
	if e != nil {
		return e
	}
	if r.Lease != expected.Token || r.Generation != expected.Generation {
		return pi.ErrBusy
	}
	return pi.ErrConflict
}
func (s *Store) ListRuns(ctx context.Context, scope pi.Scope, q pi.RunQuery) (pi.RunPage, error) {
	q, e := pi.NormalizeRunQuery(q)
	if e != nil {
		return pi.RunPage{}, e
	}
	db := s.db.WithContext(ctx).Where("scope_key = ? AND record_key > ?", pi.ScopeKey(scope), q.After)
	if len(q.Statuses) > 0 {
		db = db.Where("status IN ?", q.Statuses)
	}
	var rows []runRow
	if e = db.Order("record_key ASC").Limit(q.Limit + 1).Find(&rows).Error; e != nil {
		return pi.RunPage{}, e
	}
	page := pi.RunPage{}
	if len(rows) > q.Limit {
		page.Next = rows[q.Limit-1].Key
		rows = rows[:q.Limit]
	}
	for _, r := range rows {
		var identity struct{ ID string }
		if e = json.Unmarshal([]byte(r.Payload), &identity); e != nil {
			return pi.RunPage{}, errors.Join(pi.ErrInvalidState, e)
		}
		v, e := decode(r, scope, identity.ID)
		if e != nil {
			return pi.RunPage{}, e
		}
		page.Runs = append(page.Runs, v)
	}
	return page, nil
}
func (s *Store) DeleteRun(ctx context.Context, scope pi.Scope, id string, revision uint64) error {
	r, e := s.row(ctx, scope, id)
	if e != nil {
		return e
	}
	if r.Lease != "" {
		return pi.ErrBusy
	}
	if r.Revision != revision {
		return pi.ErrConflict
	}
	v, e := decode(r, scope, id)
	if e != nil {
		return e
	}
	if !v.Status.Terminal() {
		return pi.ErrInvalidState
	}
	q := s.query(ctx, scope, id).Where("lease = ? AND revision = ? AND generation = ?", "", revision, r.Generation).Delete(&runRow{})
	if q.Error != nil {
		return q.Error
	}
	if q.RowsAffected != 1 {
		return pi.ErrConflict
	}
	return nil
}

var _ pi.StateStore = (*Store)(nil)
var _ pi.StateAdmin = (*Store)(nil)
