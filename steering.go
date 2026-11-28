package pi

import (
	"context"
	"reflect"
)

type InputMode string

const (
	InputFollowUp InputMode = "follow_up"
	InputSteer    InputMode = "steer"
)

func lateSteerRunID(scope Scope, sessionID, inputID string) string {
	return "followup-" + StorageKey(scope, StorageKey(Scope{ProjectID: sessionID}, inputID))
}

// Steer persists input targeting the active Run. It is consumed at the next
// model boundary after outstanding tools finish. If the Run finishes first,
// RunNext admits the same durable input as a new follow-up Run instead.
func (s *Sessions) Steer(ctx context.Context, scope Scope, id, branchID, inputID string, messages []Message) error {
	v, e := s.store.LoadSession(ctx, scope, id)
	if e != nil {
		return e
	}
	if branchID == "" {
		branchID = v.ActiveBranch
	}
	b, ok := v.Branches[branchID]
	if !ok {
		return ErrNotFound
	}
	if inputID == "" {
		return ErrInvalidInput
	}
	if e := validateSessionInput(messages); e != nil {
		return e
	}
	for _, input := range v.Inputs {
		if input.ID == inputID {
			if input.Mode == InputSteer && input.BranchID == branchID && reflect.DeepEqual(input.Request.Messages, messages) {
				return nil
			}
			return ErrConflict
		}
	}
	if b.ActiveRun == "" {
		return ErrNotFound
	}
	current, e := s.store.Load(ctx, scope, b.ActiveRun)
	if e != nil {
		return e
	}
	r := Request{ID: current.ID, ParentRunID: current.ID, Scope: scope, SessionID: id, BranchID: branchID, InputID: inputID, Instructions: current.Instructions, Messages: CloneMessages(messages), Tools: CloneTools(current.Tools), Metadata: current.Clone().Metadata, MaxTurns: current.MaxTurns}
	if inputID == "" {
		return ErrInvalidInput
	}
	if e = validateSessionInput(messages); e != nil {
		return e
	}
	for _, input := range v.Inputs {
		if input.ID == inputID {
			if input.Mode == InputSteer && reflect.DeepEqual(input.Request, r) {
				return nil
			}
			return ErrConflict
		}
	}
	v.Inputs = append(v.Inputs, QueuedInput{ID: inputID, BranchID: branchID, Mode: InputSteer, Status: InputQueued, Request: r})
	return s.store.UpdateSession(ctx, v, v.Revision)
}
func pendingSteering(snapshot Snapshot, session Session) (Snapshot, bool) {
	next := snapshot.Clone()
	found := false
	for _, input := range session.Inputs {
		if input.Status == InputQueued && input.Mode == InputSteer && input.BranchID == snapshot.BranchID && input.Request.ID == snapshot.ID {
			next.Messages = append(next.Messages, CloneMessages(input.Request.Messages)...)
			next.SteeredIDs = append(next.SteeredIDs, input.ID)
			found = true
		}
	}
	return next, found
}
func consumeSteering(session *Session, before, after Snapshot) error {
	if len(after.SteeredIDs) == len(before.SteeredIDs) {
		return nil
	}
	added := after.Messages[len(before.Messages):]
	offset := 0
	for _, id := range after.SteeredIDs[len(before.SteeredIDs):] {
		found := false
		for i, input := range session.Inputs {
			if input.ID == id {
				if input.Status != InputQueued || input.Mode != InputSteer || input.BranchID != after.BranchID || input.Request.ID != after.ID {
					return ErrConflict
				}
				end := offset + len(input.Request.Messages)
				if end > len(added) || !reflect.DeepEqual(added[offset:end], input.Request.Messages) {
					return ErrInvalidState
				}
				offset = end
				session.Inputs[i].Status = InputConsumed
				session.Inputs[i].RunID = after.ID
				found = true
				break
			}
		}
		if !found {
			return ErrNotFound
		}
	}
	if offset != len(added) {
		return ErrInvalidState
	}
	return nil
}
