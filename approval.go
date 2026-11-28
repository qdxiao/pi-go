package pi

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var ErrApprovalRequired = errors.New("host approval required")

type ApprovalRequest struct {
	ID, CallID, ToolVersion, ArgumentsHash, Reason string
	Time                                           time.Time
}
type ApprovalDecision struct {
	RequestID, Actor, Reason string
	Allow                    bool
	Time                     time.Time
}

func approvalID(s Snapshot, c CallState) string {
	return StorageKey(s.Scope, s.ID+"/approval/"+c.Call.ID)
}
func approvalGranted(s Snapshot, call CallState) error {
	id := approvalID(s, call)
	for _, decision := range s.Decisions {
		if decision.RequestID == id {
			if decision.Allow {
				return nil
			}
			return fmt.Errorf("%w: host denied approval", ErrPermission)
		}
	}
	return ErrApprovalRequired
}
func waitApproval(s *Snapshot, callID string, save func(Snapshot) error) error {
	next := s.Clone()
	next.Status = RunWaiting
	for _, call := range s.Calls {
		if call.Call.ID != callID {
			continue
		}
		id := approvalID(*s, call)
		exists := false
		for _, request := range s.Approvals {
			if request.ID == id {
				exists = true
				break
			}
		}
		if !exists {
			definition, _ := findTool(*s, call.Call.Name)
			next.Approvals = append(next.Approvals, ApprovalRequest{ID: id, CallID: callID, ToolVersion: definition.Version, ArgumentsHash: argumentsHash(call.Call.Arguments), Reason: "tool policy requires host decision", Time: time.Now().UTC()})
		}
		break
	}
	if e := save(next); e != nil {
		return e
	}
	return wrap(KindPermission, "wait_approval", s.ID, callID, ErrApprovalRequired)
}

// DecideApproval records an authenticated host's decision. It does not execute
// the tool or start a worker; Resume remains an explicit host action.
func (r *Runtime) DecideApproval(ctx context.Context, scope Scope, id, requestID, actor, reason string, allow bool) (out Snapshot, err error) {
	if actor == "" || requestID == "" {
		return out, ErrInvalidInput
	}
	lease, e := r.cfg.Store.Acquire(ctx, scope, id)
	if e != nil {
		return out, e
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err = errors.Join(err, r.cfg.Store.Release(cleanup, scope, id, lease))
	}()
	loaded, e := r.cfg.Store.Load(ctx, scope, id)
	if e != nil {
		return out, e
	}
	if loaded.Scope != scope || loaded.ID != id {
		return out, ErrInvalidState
	}
	before, e := UpgradeSnapshot(loaded)
	if e != nil {
		return out, e
	}
	out = before.Clone()
	if before.Status.Terminal() {
		return out, ErrTerminal
	}
	found := false
	for _, request := range before.Approvals {
		if request.ID == requestID {
			found = true
			break
		}
	}
	if !found {
		return out, ErrNotFound
	}
	for _, decision := range before.Decisions {
		if decision.RequestID == requestID {
			return out, ErrConflict
		}
	}
	next := before.Clone()
	next.Decisions = append(next.Decisions, ApprovalDecision{RequestID: requestID, Actor: actor, Reason: reason, Allow: allow, Time: time.Now().UTC()})
	if next.Status == RunWaiting {
		next.Status = RunInterrupted
	}
	next = appendJournal(&before, next)
	if e = ValidateTransition(before, next); e != nil {
		return out, e
	}
	if h := r.cfg.Hooks.BeforeCommit; h != nil {
		if e = h(ctx, next.Clone()); e != nil {
			return out, wrap(KindHook, "before_commit", id, "", e)
		}
	}
	if e = r.cfg.Store.Save(ctx, next.Clone(), before.Revision, lease); e != nil {
		return out, e
	}
	next.Revision++
	out = next.Clone()
	if h := r.cfg.Hooks.AfterCommit; h != nil {
		h(ctx, next.Clone())
	}
	return out, r.deliverEvents(ctx, next, len(before.Journal))
}
func validateApprovals(s Snapshot) error {
	requests := map[string]bool{}
	for _, request := range s.Approvals {
		matched := false
		for _, m := range s.Messages {
			for _, c := range m.ToolCalls {
				if c.ID == request.CallID {
					definition, ok := findTool(s, c.Name)
					matched = ok && request.ID == approvalID(s, CallState{Call: c}) && request.ArgumentsHash == argumentsHash(c.Arguments) && request.ToolVersion == definition.Version
				}
			}
		}
		if !matched {
			return ErrInvalidState
		}
		if request.ID == "" || requests[request.ID] || request.CallID == "" || request.ArgumentsHash == "" || request.Time.IsZero() {
			return ErrInvalidState
		}
		requests[request.ID] = true
	}
	decided := map[string]bool{}
	for _, decision := range s.Decisions {
		if !requests[decision.RequestID] || decided[decision.RequestID] || decision.Actor == "" || decision.Time.IsZero() {
			return ErrInvalidState
		}
		decided[decision.RequestID] = true
	}
	if s.Status == RunWaiting {
		pending := false
		for _, request := range s.Approvals {
			if !decided[request.ID] {
				pending = true
			}
		}
		if !pending {
			return fmt.Errorf("%w: waiting without pending approval", ErrInvalidState)
		}
	}
	return nil
}
