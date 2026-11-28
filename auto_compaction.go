package pi

import "context"

type AutoCompactionConfig struct {
	Compactor                           Compactor
	Estimator                           TokenEstimator
	ThresholdTokens, KeepRecentMessages int
}

func (r *Runtime) autoCompact(ctx context.Context, s Snapshot, session *Session, canonical []Message) (*Session, error) {
	cfg := r.cfg.AutoCompact
	if cfg == nil || session == nil {
		return session, nil
	}
	estimator := cfg.Estimator
	if nilInterface(estimator) {
		estimator = ByteEstimator{}
	}
	estimate, e := estimator.Estimate(ModelRequest{Scope: s.Scope, RunID: s.ID, Instructions: s.Instructions, Messages: CloneMessages(canonical), Tools: CloneTools(s.Tools)})
	if e != nil {
		return nil, e
	}
	if estimate <= cfg.ThresholdTokens {
		return session, nil
	}
	entries, e := SessionEntries(*session, s.BaseHead)
	if e != nil {
		return nil, e
	}
	desired := len(entries) - cfg.KeepRecentMessages
	if desired < 1 {
		return session, nil
	}
	cut := 0
	for i := 1; i <= desired; i++ {
		if i == len(entries) || entries[i].Message.Role == RoleUser {
			cut = i
		}
	}
	if cut == 0 {
		return session, nil
	}
	for _, old := range session.Compactions {
		if old.BranchID != s.BranchID || len(old.Covered) < cut || len(old.Covered) > len(entries) {
			continue
		}
		match := true
		for i, id := range old.Covered {
			if entries[i].ID != id {
				match = false
				break
			}
		}
		if match {
			return session, nil
		}
	}
	store, ok := r.cfg.Store.(SessionStore)
	if !ok {
		return nil, ErrUnsupported
	}
	service, _ := NewSessions(store)
	if _, e = service.Compact(ctx, s.Scope, s.SessionID, s.BranchID, entries[cut-1].ID, cfg.Compactor); e != nil {
		return nil, e
	}
	updated, e := store.LoadSession(ctx, s.Scope, s.SessionID)
	if e != nil {
		return nil, e
	}
	return &updated, nil
}
