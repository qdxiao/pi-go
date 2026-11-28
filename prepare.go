package pi

import (
	"context"
	"fmt"
	"time"
)

func (r *Runtime) prepare(ctx context.Context, s Snapshot, canonical []Message, session *Session) (PreparedContext, error) {
	request := ModelRequest{Scope: s.Scope, RunID: s.ID, Metadata: s.Clone().Metadata, Instructions: s.Instructions, Messages: CloneMessages(canonical), Tools: CloneTools(s.Tools)}
	if s.Loop != nil && s.Loop.Pending != nil {
		request.StepID = s.Loop.Pending.Command.StepID
	}
	var memories []Memory
	if cfg := r.cfg.Memory; cfg != nil {
		query := ""
		for i := len(canonical) - 1; i >= 0; i-- {
			if canonical[i].Role == RoleUser {
				query = canonical[i].Content
				break
			}
		}
		if cfg.Query != nil {
			var e error
			query, e = cfg.Query(ctx, request.Clone())
			if e != nil {
				return PreparedContext{}, e
			}
		}
		found, e := cfg.Store.Search(ctx, s.Scope, query, cfg.Limit)
		if e != nil {
			return PreparedContext{}, e
		}
		if len(found) > cfg.Limit {
			return PreparedContext{}, fmt.Errorf("%w: memory store exceeded limit", ErrInvalidState)
		}
		seen := map[string]bool{}
		size := 0
		for _, m := range found {
			if !m.ExpiresAt.IsZero() && !time.Now().Before(m.ExpiresAt) {
				continue
			}
			if m.ID == "" || m.Content == "" || m.Source == "" || m.Version == "" || seen[m.ID] {
				return PreparedContext{}, fmt.Errorf("%w: memory requires unique IDs, source and version", ErrInvalidState)
			}
			seen[m.ID] = true
			size += len(m.ID) + len(m.Content) + len(m.Source) + len(m.Version)
			if size > cfg.MaxBytes {
				return PreparedContext{}, ErrBudget
			}
			memories = append(memories, m)
		}
	}
	input := ContextInput{Request: request.Clone(), BranchID: s.BranchID, BaseHead: s.BaseHead, HistoryCount: len(canonical) - len(s.Messages), Memories: memories}
	input.Loop = s.Loop.Clone()
	if session != nil {
		copy := session.Clone()
		input.Session = &copy
	}
	p, e := r.cfg.ContextBuilder.Build(ctx, input)
	if e != nil {
		return PreparedContext{}, e
	}
	if e = ctx.Err(); e != nil {
		return PreparedContext{}, e
	}
	p = p.Clone()
	p.Turn = s.Turns + 1
	p.Fingerprint, e = contextFingerprint(p.Request)
	if e != nil {
		return PreparedContext{}, e
	}
	if e = validatePrepared(s, p); e != nil {
		return PreparedContext{}, e
	}
	return p, nil
}
