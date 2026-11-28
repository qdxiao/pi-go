package pi

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
)

const CurrentSnapshotVersion uint = 7
const CurrentMessageVersion uint = 2

type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

type RunStatus string

const (
	RunReady     RunStatus = "ready"
	RunRunning   RunStatus = "running"
	RunSuspended RunStatus = "suspended"
	RunWaiting   RunStatus = "waiting"
	// Interrupted is recoverable. Cancelling an invocation does not cancel the
	// durable task permanently. Resume requires a fresh, live context.
	RunInterrupted RunStatus = "interrupted"
	RunCompleted   RunStatus = "completed"
	// Failed and Canceled are reserved terminal states for explicit host control;
	// current Run/Resume do not produce them automatically.
	RunFailed   RunStatus = "failed"
	RunCanceled RunStatus = "canceled"
)

func (s RunStatus) Terminal() bool { return s == RunCompleted || s == RunFailed || s == RunCanceled }
func (s RunStatus) Valid() bool {
	switch s {
	case RunReady, RunRunning, RunSuspended, RunInterrupted, RunCompleted, RunFailed, RunCanceled, RunWaiting:
		return true
	}
	return false
}
func CanTransitionRun(from, to RunStatus) bool {
	if !from.Valid() || !to.Valid() || from.Terminal() {
		return false
	}
	if from == to {
		return true
	}
	if to == RunReady {
		return false
	}
	return true
}

type ToolStatus string

const (
	ToolPending ToolStatus = "pending"
	ToolRunning ToolStatus = "running"
	ToolDone    ToolStatus = "done"
	ToolReady   ToolStatus = "result_ready"
)

func CanTransitionTool(from, to ToolStatus) bool {
	return (from == ToolPending && (to == ToolPending || to == ToolRunning)) || (from == ToolRunning && (to == ToolRunning || to == ToolReady || to == ToolDone)) || (from == ToolReady && (to == ToolReady || to == ToolDone)) || (from == ToolDone && to == ToolDone)
}

type EventType string

const (
	EventTextDelta    EventType = "text_delta"
	EventToolStart    EventType = "tool_start"
	EventToolEnd      EventType = "tool_end"
	EventCheckpoint   EventType = "checkpoint"
	EventModelDelta   EventType = "model_delta"
	EventToolRejected EventType = "tool_rejected"
)

// UpgradeSnapshot migrates known legacy envelopes in memory only.
// Unknown future versions are rejected; storage migration belongs to adapters.
func UpgradeSnapshot(s Snapshot) (Snapshot, error) {
	if s.Version > CurrentSnapshotVersion {
		return Snapshot{}, fmt.Errorf("%w: snapshot version %d", ErrUnsupported, s.Version)
	}
	s = s.Clone()
	if s.Version < 7 && s.Loop != nil {
		return Snapshot{}, errors.New("legacy snapshot contains loop fields")
	}
	if s.Version < 7 {
		if s.Prepared != nil && s.Prepared.Request.StepID != "" {
			return Snapshot{}, ErrInvalidState
		}
		for _, p := range s.ContextHistory {
			if p.Request.StepID != "" {
				return Snapshot{}, ErrInvalidState
			}
		}
		for _, event := range s.Journal {
			if event.StepID != "" || event.Type == EventStepPlanned || event.Type == EventStepStarted || event.Type == EventStepCompleted {
				return Snapshot{}, ErrInvalidState
			}
		}
	}
	if s.Version < 6 && (!s.StartedAt.IsZero() || s.Budget != (BudgetLimits{}) || s.ToolAttempts != 0 || len(s.Forecasts) > 0 || len(s.Costs) > 0) {
		return Snapshot{}, errors.New("legacy snapshot contains budget fields")
	}
	if s.Version < 6 && (len(s.Journal) > 0 || len(s.Approvals) > 0 || len(s.Decisions) > 0 || s.Status == RunWaiting) {
		return Snapshot{}, errors.New("legacy snapshot contains enterprise fields")
	}
	if s.Version < 5 && (s.Manifest != nil || len(s.SelectedSkills) > 0 || len(s.ResourceVariables) > 0) {
		return Snapshot{}, errors.New("legacy snapshot contains newer manifest fields")
	}
	if s.Version < 4 {
		for _, call := range s.Calls {
			if call.Status == ToolReady || call.Rejected {
				return Snapshot{}, errors.New("legacy snapshot contains newer tool fields")
			}
		}
	}
	if s.Version < 3 && (s.Prepared != nil || len(s.ContextHistory) > 0) {
		return Snapshot{}, errors.New("legacy snapshot has prepared contexts")
	}
	if s.Version < 2 && (s.SessionID != "" || s.BranchID != "") {
		return Snapshot{}, errors.New("legacy snapshot contains newer session fields")
	}
	if s.Version < CurrentSnapshotVersion {
		s.Version = CurrentSnapshotVersion
	}
	if err := ValidateSnapshot(s); err != nil {
		return Snapshot{}, err
	}
	return s, nil
}

func ValidateSnapshot(s Snapshot) error {
	if e := validateLoop(s.Loop); e != nil {
		return e
	}
	if e := validateBudgetState(s); e != nil {
		return e
	}
	if e := validateJournal(s); e != nil {
		return e
	}
	if e := validateApprovals(s); e != nil {
		return e
	}
	if s.Version != CurrentSnapshotVersion {
		return fmt.Errorf("%w: snapshot version %d", ErrUnsupported, s.Version)
	}
	if e := validateManifest(s.Manifest, s.SelectedSkills); e != nil {
		return e
	}
	if s.ID == "" || !s.Status.Valid() || s.MaxTurns < 1 || s.Turns < 0 || s.Turns > s.MaxTurns {
		return errors.New("invalid snapshot identity, status or budget")
	}
	if s.SessionID == "" && (s.BranchID != "" || s.BaseHead != "" || s.InputID != "" || len(s.SteeredIDs) > 0) {
		return errors.New("session metadata without session")
	}
	seenInputs := map[string]bool{}
	for _, id := range s.SteeredIDs {
		if id == "" || seenInputs[id] {
			return errors.New("duplicate or empty steering input")
		}
		seenInputs[id] = true
	}
	if s.SessionID != "" && s.BranchID == "" {
		return errors.New("session run requires branch")
	}
	if s.StopReason != "" && s.Status != RunCanceled && s.Status != RunFailed {
		return errors.New("stop reason outside explicit terminal state")
	}
	if s.Prepared != nil {
		if s.Loop != nil && (s.Loop.Pending == nil || s.Loop.Pending.Command.Kind != StepModel || s.Prepared.Request.StepID != "" && s.Prepared.Request.StepID != s.Loop.Pending.Command.StepID) {
			return ErrInvalidState
		}
		if !s.ResourcesReady || s.Prepared.Turn != s.Turns+1 || s.Status == RunCompleted {
			return errors.New("invalid prepared context position")
		}
		if e := validatePrepared(s, *s.Prepared); e != nil {
			return e
		}
		for _, c := range s.Calls {
			if c.Status != ToolDone {
				return errors.New("context prepared before tools completed")
			}
		}
	}
	lastContext := 0
	for _, p := range s.ContextHistory {
		if p.Turn <= lastContext || p.Turn > s.Turns {
			return errors.New("invalid context history turn")
		}
		if e := validatePrepared(s, p); e != nil {
			return e
		}
		lastContext = p.Turn
	}
	if s.Status == RunReady && (s.Turns != 0 || len(s.Calls) != 0) {
		return errors.New("ready run has execution progress")
	}
	if s.Status == RunReady && s.Loop != nil && (s.Loop.Pending != nil || len(s.Loop.History) > 0) {
		return ErrInvalidState
	}
	if err := validateMessages(s.Messages); err != nil {
		return err
	}
	if err := validateTools(s.Tools); err != nil {
		return err
	}
	declared := map[string]bool{}
	for _, t := range s.Tools {
		declared[t.Name] = true
	}
	ids := map[string]bool{}
	var lastCalls []ToolCall
	for _, m := range s.Messages {
		if m.Role == RoleAssistant {
			lastCalls = m.ToolCalls
		}
	}
	if len(lastCalls) != len(s.Calls) {
		return errors.New("snapshot checkpoint does not match latest assistant calls")
	}
	explicitComplete := s.Loop != nil && len(s.Loop.History) > 0 && s.Loop.History[len(s.Loop.History)-1].Command.Kind == StepComplete
	if explicitComplete && s.Status != RunCompleted {
		return ErrInvalidState
	}
	if s.Status == RunCompleted && s.Loop != nil {
		if s.Loop.Pending != nil || len(s.Loop.History) == 0 {
			return ErrInvalidState
		}
		last := s.Loop.History[len(s.Loop.History)-1].Command
		if !explicitComplete && (last.Kind != StepModel || !last.FinishOnText) {
			return ErrInvalidState
		}
	}
	if s.Status == RunCompleted && !explicitComplete && (len(s.Messages) == 0 || s.Messages[len(s.Messages)-1].Role != RoleAssistant || len(lastCalls) != 0) {
		return errors.New("completed run requires final assistant response")
	}
	if s.Status == RunSuspended {
		unknown := s.Loop != nil && s.Loop.Pending != nil && s.Loop.Pending.Status == StepRunning
		for _, c := range s.Calls {
			if c.Status == ToolRunning {
				unknown = true
			}
		}
		if !unknown {
			return errors.New("suspended run requires unknown tool outcome")
		}
	}
	results := map[string]Message{}
	for _, m := range s.Messages {
		if m.Role == RoleTool {
			results[m.ToolCallID] = m
		}
	}
	for i, c := range s.Calls {
		if c.Call.ID == "" || ids[c.Call.ID] || !declared[c.Call.Name] || !sameCall(c.Call, lastCalls[i]) {
			return errors.New("invalid checkpoint tool identity")
		}
		ids[c.Call.ID] = true
		msg, hasResult := results[c.Call.ID]
		switch c.Status {
		case ToolPending, ToolRunning:
			if c.Result != nil || hasResult {
				return errors.New("unfinished tool has result")
			}
		case ToolReady:
			if c.Result == nil || hasResult {
				return errors.New("ready result missing or already published")
			}
		case ToolDone:
			if c.Result == nil || !hasResult || msg.Content != c.Result.Content || msg.IsError != c.Result.IsError {
				return errors.New("completed tool result missing or inconsistent")
			}
		default:
			return errors.New("invalid checkpoint tool status")
		}
		if c.Rejected && (c.Result == nil || !c.Result.IsError || (c.Status != ToolReady && c.Status != ToolDone)) {
			return errors.New("invalid tool rejection state")
		}
		if s.Status == RunCompleted && c.Status != ToolDone {
			return errors.New("completed run has unfinished calls")
		}
	}
	pendingPrefix := false
	for _, c := range s.Calls {
		if c.Status == ToolDone {
			if pendingPrefix {
				return errors.New("tool results published out of source order")
			}
		} else {
			pendingPrefix = true
		}
	}
	return nil
}

func ValidateTransition(before, after Snapshot) error {
	if e := validateLoopTransition(before, after); e != nil {
		return e
	}
	if before.ToolAttempts == after.ToolAttempts && before.LastDispatchCallID != after.LastDispatchCallID {
		return ErrInvalidState
	}
	if after.ToolAttempts == before.ToolAttempts+1 {
		valid := false
		for _, c := range after.Calls {
			if c.Call.ID == after.LastDispatchCallID && c.Status == ToolRunning {
				valid = true
			}
		}
		if !valid {
			return ErrInvalidState
		}
	}
	if before.Budget != after.Budget || !before.StartedAt.IsZero() && !before.StartedAt.Equal(after.StartedAt) || after.ToolAttempts < before.ToolAttempts || after.ToolAttempts > before.ToolAttempts+1 {
		return ErrInvalidState
	}
	if len(after.Forecasts) < len(before.Forecasts) || len(after.Costs) < len(before.Costs) {
		return ErrInvalidState
	}
	for i, f := range before.Forecasts {
		if f != after.Forecasts[i] {
			return ErrInvalidState
		}
	}
	for i, c := range before.Costs {
		if c != after.Costs[i] {
			return ErrInvalidState
		}
	}
	if e := validateJournalTransition(before, after); e != nil {
		return e
	}
	if len(after.Approvals) < len(before.Approvals) || len(after.Decisions) < len(before.Decisions) {
		return ErrInvalidState
	}
	for i, a := range before.Approvals {
		if a != after.Approvals[i] {
			return ErrInvalidState
		}
	}
	for i, d := range before.Decisions {
		if d != after.Decisions[i] {
			return ErrInvalidState
		}
	}
	if err := ValidateSnapshot(after); err != nil {
		return err
	}
	if before.ID != after.ID || before.Scope != after.Scope || before.ParentRunID != after.ParentRunID || after.Revision != before.Revision {
		return errors.New("checkpoint identity or expected revision changed")
	}
	if before.SessionID != after.SessionID || before.BranchID != after.BranchID || before.BaseHead != after.BaseHead || before.InputID != after.InputID {
		return errors.New("session binding changed")
	}
	if !reflect.DeepEqual(before.Manifest, after.Manifest) || !reflect.DeepEqual(before.SelectedSkills, after.SelectedSkills) || !maps.Equal(before.ResourceVariables, after.ResourceVariables) {
		return errors.New("immutable resource manifest changed")
	}
	if !maps.Equal(before.Metadata, after.Metadata) || !EqualJSON(before.Tools, after.Tools) || !reflect.DeepEqual(before.ResourceRefs, after.ResourceRefs) {
		return errors.New("immutable runtime configuration changed")
	}
	if before.ResourcesReady && (!after.ResourcesReady || before.Instructions != after.Instructions || !reflect.DeepEqual(before.Resources, after.Resources)) {
		return errors.New("committed resources changed")
	}
	if len(after.Messages) < len(before.Messages) {
		return errors.New("history must be append-only")
	}
	for i, m := range before.Messages {
		if !EqualJSON(m, after.Messages[i]) {
			return errors.New("history must be append-only")
		}
	}
	if len(after.SteeredIDs) < len(before.SteeredIDs) {
		return errors.New("consumed inputs removed")
	}
	for i, id := range before.SteeredIDs {
		if after.SteeredIDs[i] != id {
			return errors.New("consumed input changed")
		}
	}
	if !CanTransitionRun(before.Status, after.Status) {
		return fmt.Errorf("invalid run transition %s -> %s", before.Status, after.Status)
	}
	if after.Turns < before.Turns || after.Turns > before.Turns+1 || after.MaxTurns != before.MaxTurns {
		return errors.New("invalid checkpoint turn progression")
	}
	if len(after.ContextHistory) < len(before.ContextHistory) {
		return errors.New("context history removed")
	}
	for i, p := range before.ContextHistory {
		if !EqualJSON(p, after.ContextHistory[i]) {
			return errors.New("context history changed")
		}
	}
	if after.Turns == before.Turns {
		if before.Prepared != nil && len(after.SteeredIDs) != len(before.SteeredIDs) {
			return errors.New("steering after request prepared")
		}
		if len(after.ContextHistory) != len(before.ContextHistory) {
			return errors.New("context history without response")
		}
		if before.Prepared != nil && !EqualJSON(before.Prepared, after.Prepared) {
			return errors.New("prepared context changed before response")
		}
	} else {
		if before.Prepared == nil || after.Prepared != nil || len(after.ContextHistory) != len(before.ContextHistory)+1 || !EqualJSON(*before.Prepared, after.ContextHistory[len(before.ContextHistory)]) {
			return errors.New("model response missing prepared context provenance")
		}
	}
	// With no new model turn, the checkpoint batch is stable and each call must
	// advance monotonically. New batches may replace only fully finished ones.
	if after.Turns == before.Turns {
		added := after.Messages[len(before.Messages):]
		if len(after.SteeredIDs) > len(before.SteeredIDs) {
			if len(added) < len(after.SteeredIDs)-len(before.SteeredIDs) {
				return errors.New("steering IDs without input")
			}
			for _, m := range added {
				if m.Role != RoleUser {
					return errors.New("steering must append user messages")
				}
			}
			for _, c := range before.Calls {
				if c.Status != ToolDone {
					return errors.New("steering while tools unfinished")
				}
			}
		} else if len(added) > 1 || (len(added) == 1 && added[0].Role != RoleTool) {
			return errors.New("only tool result may append without model turn")
		}

		if len(before.Calls) != len(after.Calls) {
			return errors.New("tool batch changed without model turn")
		}
		for i, c := range before.Calls {
			if (c.Status == ToolReady || c.Status == ToolDone) && !reflect.DeepEqual(c.Result, after.Calls[i].Result) {
				return errors.New("committed tool result changed")
			}
			if c.Rejected != after.Calls[i].Rejected && c.Status != ToolPending {
				return errors.New("tool rejection changed after dispatch")
			}
			if !sameCall(c.Call, after.Calls[i].Call) || !(CanTransitionTool(c.Status, after.Calls[i].Status) || (c.Status == ToolPending && after.Calls[i].Rejected && (after.Calls[i].Status == ToolReady || after.Calls[i].Status == ToolDone))) {
				return errors.New("invalid tool state transition")
			}
		}
	} else {
		if len(after.SteeredIDs) != len(before.SteeredIDs) {
			return errors.New("model response cannot consume input")
		}
		if len(after.Messages) != len(before.Messages)+1 || after.Messages[len(before.Messages)].Role != RoleAssistant {
			return errors.New("model turn must append one assistant response")
		}
		for _, c := range before.Calls {
			if c.Status != ToolDone {
				return errors.New("new model turn before tools completed")
			}
		}
	}
	return nil
}
