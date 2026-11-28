package pi

import (
	"context"
	"reflect"
	"slices"
)

type Compaction struct {
	ID, BranchID, Through, Content, Source, Version string
	Covered                                         []string
}
type CompactionRequest struct {
	Scope               Scope
	SessionID, BranchID string
	Entries             []Entry
}
type Summary struct{ Content, Source, Version string }
type Compactor interface {
	Compact(context.Context, CompactionRequest) (Summary, error)
}

func SessionEntries(s Session, head string) ([]Entry, error) {
	entries := map[string]Entry{}
	for _, e := range s.Entries {
		entries[e.ID] = e
	}
	seen := map[string]bool{}
	var result []Entry
	for head != "" {
		if seen[head] {
			return nil, ErrInvalidState
		}
		seen[head] = true
		e, ok := entries[head]
		if !ok {
			return nil, ErrInvalidState
		}
		e.Message = e.Message.Clone()
		result = append(result, e)
		head = e.ParentID
	}
	slices.Reverse(result)
	return result, nil
}
func (s *Sessions) Compact(ctx context.Context, scope Scope, id, branchID, through string, compactor Compactor) (Compaction, error) {
	if nilInterface(compactor) {
		return Compaction{}, ErrInvalidInput
	}
	v, e := s.store.LoadSession(ctx, scope, id)
	if e != nil {
		return Compaction{}, e
	}
	if branchID == "" {
		branchID = v.ActiveBranch
	}
	b, ok := v.Branches[branchID]
	if !ok {
		return Compaction{}, ErrNotFound
	}
	if through == "" {
		through = b.Head
	}
	path, e := SessionEntries(v, b.Head)
	if e != nil {
		return Compaction{}, e
	}
	end := -1
	for i, entry := range path {
		if entry.ID == through {
			end = i
			break
		}
	}
	if end < 0 {
		return Compaction{}, ErrNotFound
	}
	path = path[:end+1]
	var history []Message
	for _, entry := range path {
		history = append(history, entry.Message.Clone())
	}
	if e = validateMessages(append(history, Message{Role: RoleUser, Content: "boundary"})); e != nil {
		return Compaction{}, ErrInvalidState
	}
	detached := slices.Clone(path)
	for i := range detached {
		detached[i].Message = detached[i].Message.Clone()
	}
	summary, e := compactor.Compact(ctx, CompactionRequest{Scope: scope, SessionID: id, BranchID: branchID, Entries: detached})
	if e != nil {
		return Compaction{}, e
	}
	if summary.Content == "" || summary.Source == "" || summary.Version == "" {
		return Compaction{}, ErrInvalidInput
	}
	record := Compaction{BranchID: branchID, Through: through, Content: summary.Content, Source: summary.Source, Version: summary.Version}
	for _, entry := range path {
		record.Covered = append(record.Covered, entry.ID)
	}
	record.ID = StorageKey(scope, StorageKey(Scope{TenantID: id, UserID: branchID, ProjectID: through}, StorageKey(Scope{TenantID: summary.Source, UserID: summary.Version}, summary.Content)))
	for _, old := range v.Compactions {
		if old.ID == record.ID {
			return old, nil
		}
	}
	v.Compactions = append(v.Compactions, record)
	if e = s.store.UpdateSession(ctx, v, v.Revision); e != nil {
		return Compaction{}, e
	}
	return record, nil
}
func validateCompactions(s Session) error {
	ids := map[string]bool{}
	for _, c := range s.Compactions {
		if c.ID == "" || ids[c.ID] || c.Content == "" || c.Source == "" || c.Version == "" || len(c.Covered) == 0 || c.Through != c.Covered[len(c.Covered)-1] {
			return ErrInvalidState
		}
		ids[c.ID] = true
		b, ok := s.Branches[c.BranchID]
		if !ok {
			return ErrInvalidState
		}
		entries, e := SessionEntries(s, b.Head)
		if e != nil || len(c.Covered) > len(entries) {
			return ErrInvalidState
		}
		for i, id := range c.Covered {
			if entries[i].ID != id {
				return ErrInvalidState
			}
		}
		var history []Message
		for _, entry := range entries[:len(c.Covered)] {
			history = append(history, entry.Message.Clone())
		}
		if e := validateMessages(append(history, Message{Role: RoleUser, Content: "boundary"})); e != nil {
			return ErrInvalidState
		}
	}
	return nil
}
func immutableCompactions(before, after []Compaction) bool {
	if len(after) < len(before) {
		return false
	}
	for i, c := range before {
		if !reflect.DeepEqual(c, after[i]) {
			return false
		}
	}
	return true
}
