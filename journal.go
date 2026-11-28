package pi

import (
	"context"
	"fmt"
	"reflect"
	"time"
)

const (
	EventStepPlanned       EventType = "step_planned"
	EventStepStarted       EventType = "step_started"
	EventStepCompleted     EventType = "step_completed"
	EventRunCreated        EventType = "run_created"
	EventRunStatus         EventType = "run_status"
	EventModelCompleted    EventType = "model_completed"
	EventApprovalRequested EventType = "approval_requested"
	EventApprovalDecided   EventType = "approval_decided"
)

// DurableEvent intentionally excludes message bodies, tool arguments/results
// and credentials. IDs, ordering and state position survive process death.
type DurableEvent struct {
	StepID                            string `json:",omitempty"`
	Version                           uint
	ID                                string
	Sequence, Revision                uint64
	Scope                             Scope
	RunID, SessionID, CallID, TraceID string
	Type                              EventType
	Status                            RunStatus
	Turn                              int
	Time                              time.Time
}
type DurableEventSink interface {
	Deliver(context.Context, DurableEvent) error
}

// ProjectingSink redacts the exported view without rewriting stored history.
type ProjectingSink struct {
	Sink    DurableEventSink
	Project func(context.Context, DurableEvent) (DurableEvent, error)
}

func (s ProjectingSink) Deliver(ctx context.Context, event DurableEvent) error {
	if nilInterface(s.Sink) {
		return ErrInvalidInput
	}
	if s.Project != nil {
		projected, e := s.Project(ctx, event)
		if e != nil {
			return e
		}
		if projected.ID != event.ID || projected.Sequence != event.Sequence {
			return ErrInvalidInput
		}
		event = projected
	}
	return s.Sink.Deliver(ctx, event)
}

type EventPage struct {
	Events  []DurableEvent
	Next    uint64
	HasMore bool
}
type EventJournal interface {
	Replay(context.Context, Scope, string, uint64, int) (EventPage, error)
}
type Journal struct{ Store StateStore }

func (j Journal) Replay(ctx context.Context, scope Scope, id string, cursor uint64, limit int) (EventPage, error) {
	if nilInterface(j.Store) || limit < 1 || limit > 1000 {
		return EventPage{}, ErrInvalidInput
	}
	s, e := j.Store.Load(ctx, scope, id)
	if e != nil {
		return EventPage{}, e
	}
	if s.Scope != scope || s.ID != id {
		return EventPage{}, ErrInvalidState
	}
	s, e = UpgradeSnapshot(s)
	if e != nil {
		return EventPage{}, e
	}
	page := EventPage{Next: cursor}
	for _, event := range s.Journal {
		if event.Sequence <= cursor {
			continue
		}
		if len(page.Events) == limit {
			page.HasMore = true
			break
		}
		page.Events = append(page.Events, event)
		page.Next = event.Sequence
	}
	return page, nil
}
func appendJournal(before *Snapshot, next Snapshot) Snapshot {
	next = next.Clone()
	revision := next.Revision
	if before != nil {
		revision++
	}
	now := time.Now().UTC()
	add := func(kind EventType, call string) {
		seq := uint64(len(next.Journal) + 1)
		next.Journal = append(next.Journal, DurableEvent{Version: 1, ID: StorageKey(next.Scope, fmt.Sprintf("%s/%020d", next.ID, seq)), Sequence: seq, Revision: revision, Scope: next.Scope, RunID: next.ID, SessionID: next.SessionID, CallID: call, TraceID: next.Metadata["trace"], Type: kind, Status: next.Status, Turn: next.Turns, Time: now})
	}
	if before == nil {
		add(EventRunCreated, "")
		return next
	}
	if before.Status != next.Status {
		add(EventRunStatus, "")
	}
	if before.Turns != next.Turns {
		add(EventModelCompleted, "")
	}
	if next.ToolAttempts > before.ToolAttempts {
		add(EventToolStart, next.LastDispatchCallID)
	}
	if before.Turns == next.Turns {
		for i, call := range next.Calls {
			if i >= len(before.Calls) || before.Calls[i].Status == call.Status {
				continue
			}
			old := before.Calls[i]
			if call.Rejected && !old.Rejected {
				add(EventToolRejected, call.Call.ID)
			} else if old.Status == ToolRunning && (call.Status == ToolReady || call.Status == ToolDone) {
				add(EventToolEnd, call.Call.ID)
			}
		}
	}
	if len(next.Approvals) > len(before.Approvals) {
		add(EventApprovalRequested, next.Approvals[len(next.Approvals)-1].CallID)
	}
	if len(next.Decisions) > len(before.Decisions) {
		add(EventApprovalDecided, "")
	}
	if next.Loop != nil {
		stepEvent := func(kind EventType, id string) { add(kind, ""); next.Journal[len(next.Journal)-1].StepID = id }
		if next.Loop.Pending != nil && (before.Loop == nil || before.Loop.Pending == nil) {
			stepEvent(EventStepPlanned, next.Loop.Pending.Command.StepID)
		}
		if next.Loop.Pending != nil && next.Loop.Pending.Status == StepRunning && before.Loop != nil && before.Loop.Pending != nil && next.Loop.Pending.Attempts > before.Loop.Pending.Attempts {
			stepEvent(EventStepStarted, next.Loop.Pending.Command.StepID)
		}
		if before.Loop != nil && len(next.Loop.History) > len(before.Loop.History) {
			stepEvent(EventStepCompleted, next.Loop.History[len(next.Loop.History)-1].Command.StepID)
		}
	}
	add(EventCheckpoint, "")
	return next
}
func validateJournal(s Snapshot) error {
	for i, event := range s.Journal {
		if event.Version != 1 || event.ID != StorageKey(s.Scope, fmt.Sprintf("%s/%020d", s.ID, i+1)) || event.Sequence != uint64(i+1) || event.Scope != s.Scope || event.RunID != s.ID || event.SessionID != s.SessionID || event.Time.IsZero() || !event.Status.Valid() || event.Turn < 0 || event.Turn > s.Turns {
			return fmt.Errorf("%w: invalid event journal", ErrInvalidState)
		}
	}
	return nil
}
func validateJournalTransition(before, after Snapshot) error {
	if len(after.Journal) < len(before.Journal) {
		return ErrInvalidState
	}
	for i, event := range before.Journal {
		if !reflect.DeepEqual(event, after.Journal[i]) {
			return fmt.Errorf("%w: durable event changed", ErrInvalidState)
		}
	}
	// Once journaling starts, every commit must include an event at its revision.
	if len(before.Journal) > 0 && (len(after.Journal) == len(before.Journal) || after.Journal[len(after.Journal)-1].Revision != before.Revision+1) {
		return fmt.Errorf("%w: checkpoint missing atomic event", ErrInvalidState)
	}
	return nil
}
func (r *Runtime) deliverEvents(ctx context.Context, s Snapshot, from int) error {
	if r.cfg.DurableEvents == nil {
		return nil
	}
	for _, event := range s.Journal[from:] {
		if e := r.cfg.DurableEvents.Deliver(ctx, event); e != nil {
			return wrap(KindHook, "deliver_event", s.ID, event.CallID, e)
		}
	}
	return nil
}
