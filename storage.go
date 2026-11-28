package pi

import (
	"context"
	"encoding/hex"
	"time"
)

// LeaseInfo is administrative state. Revoke only after the host has stopped the
// former worker. Generation fences state writes; remote effects need downstream
// cooperation and are never implicitly undone by revoking this lease.
type LeaseInfo struct {
	Token      string
	Generation uint64
	AcquiredAt time.Time
	Revision   uint64
}
type LeaseInspector interface {
	InspectLease(context.Context, Scope, string) (LeaseInfo, error)
}
type RunQuery struct {
	After    string
	Limit    int
	Statuses []RunStatus
}
type RunPage struct {
	Runs []Snapshot
	Next string
}

// StateAdmin is an optional extension. Cursor order is lexical StorageKey order.
// Deletion is restricted to terminal, unowned runs at an expected revision.
type StateAdmin interface {
	LeaseInspector
	RevokeLease(context.Context, Scope, string, LeaseInfo) error
	ListRuns(context.Context, Scope, RunQuery) (RunPage, error)
	DeleteRun(context.Context, Scope, string, uint64) error
}
type StoreCapabilities struct {
	Durable, MultiProcess, Administrative bool
	FormatVersion                         uint
}
type CapabilityReporter interface{ Capabilities() StoreCapabilities }
type RecoveryDecider interface {
	DecideRecovery(context.Context, ToolContext) (Recovery, error)
}

func NormalizeRunQuery(q RunQuery) (RunQuery, error) {
	if q.Limit == 0 {
		q.Limit = 100
	}
	if q.Limit < 1 || q.Limit > 1000 {
		return q, ErrInvalidInput
	}
	if q.After != "" {
		b, e := hex.DecodeString(q.After)
		if e != nil || len(b) != 32 {
			return q, ErrInvalidInput
		}
	}
	for _, s := range q.Statuses {
		if !s.Valid() {
			return q, ErrInvalidInput
		}
	}
	return q, nil
}
