package pi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
)

const MaxLoopStateBytes = 64 << 10
const MaxStepResultBytes = 256 << 10
const DefaultMaxSteps = 1000

// Loop is a versioned, host-owned decision strategy. Next receives detached
// state and can be called again if its plan was not committed. Perform external
// effects in a StepExecutor, never in Next or Info. Implementations are shared
// across Runs and must not keep per-Run progress in receiver fields.
type Loop interface {
	Info() LoopInfo
	Next(context.Context, LoopView) (Command, error)
}
type LoopInfo struct{ Name, Version string }
type LoopView struct{ Snapshot Snapshot }
type StepKind string

const (
	StepModel    StepKind = "model"
	StepTools    StepKind = "tools"
	StepCustom   StepKind = "custom"
	StepComplete StepKind = "complete"
	StepYield    StepKind = "yield"
)

// Command is saved before execution. State, when non-nil, replaces loop state
// only when the step completes. JSON null explicitly clears a prior state.
// FinishOnText lets a Loop opt into completing with a plain assistant response.
// Output is the optional final structured output of StepComplete.
type Command struct {
	StepID               string
	Kind                 StepKind
	Name, Version        string
	Input, State, Output json.RawMessage `json:",omitempty"`
	Recovery             Recovery
	FinishOnText         bool
}
type StepResult struct {
	Output  json.RawMessage `json:",omitempty"`
	IsError bool
}
type StepStatus string

const (
	StepPending StepStatus = "pending"
	StepRunning StepStatus = "running"
	StepDone    StepStatus = "done"
)

type StepRecord struct {
	Command  Command
	Status   StepStatus
	Result   *StepResult
	Attempts int
}
type LoopCheckpoint struct {
	Info          LoopInfo
	MaxSteps      int
	State, Result json.RawMessage `json:",omitempty"`
	Pending       *StepRecord
	History       []StepRecord
}
type StepContext struct {
	Scope    Scope
	RunID    string
	Metadata map[string]string
	Fence    uint64
	Command  Command
	State    json.RawMessage
}

// Non-nil errors leave a dispatched custom step's outcome unknown. Known
// failures should return StepResult{IsError:true}, nil. Resolver must query the
// original outcome rather than silently redispatching a side effect.
type StepExecutor interface {
	Execute(context.Context, StepContext) (StepResult, error)
}
type StepExecutorFunc func(context.Context, StepContext) (StepResult, error)

func (f StepExecutorFunc) Execute(ctx context.Context, s StepContext) (StepResult, error) {
	return f(ctx, s)
}

type StepBinding struct {
	Name, Version      string
	Executor, Resolver StepExecutor
	Timeout            time.Duration
	MaxResultBytes     int
}

// DefaultLoop preserves the historical model/tools behavior.
type DefaultLoop struct{}

func (DefaultLoop) Info() LoopInfo { return LoopInfo{Name: "pi.default", Version: "1"} }
func (DefaultLoop) Next(ctx context.Context, v LoopView) (Command, error) {
	if e := ctx.Err(); e != nil {
		return Command{}, e
	}
	for _, call := range v.Snapshot.Calls {
		if call.Status != ToolDone {
			return Command{StepID: fmt.Sprintf("tools-%d", v.Snapshot.Turns), Kind: StepTools}, nil
		}
	}
	return Command{StepID: fmt.Sprintf("model-%d", v.Snapshot.Turns+1), Kind: StepModel, FinishOnText: true}, nil
}
func (c Command) Clone() Command {
	c.Input = slices.Clone(c.Input)
	c.State = slices.Clone(c.State)
	c.Output = slices.Clone(c.Output)
	return c
}
func (r StepRecord) Clone() StepRecord {
	r.Command = r.Command.Clone()
	if r.Result != nil {
		v := *r.Result
		v.Output = slices.Clone(v.Output)
		r.Result = &v
	}
	return r
}
func (l *LoopCheckpoint) Clone() *LoopCheckpoint {
	if l == nil {
		return nil
	}
	v := *l
	v.State = slices.Clone(v.State)
	v.Result = slices.Clone(v.Result)
	if l.Pending != nil {
		p := l.Pending.Clone()
		v.Pending = &p
	}
	v.History = slices.Clone(v.History)
	for i := range v.History {
		v.History[i] = v.History[i].Clone()
	}
	return &v
}
func (c StepContext) Clone() StepContext {
	c.Command = c.Command.Clone()
	c.State = slices.Clone(c.State)
	c.Metadata = maps.Clone(c.Metadata)
	return c
}
func validLoopInfo(i LoopInfo) bool {
	return i.Name != "" && len(i.Name) <= 128 && i.Version != "" && len(i.Version) <= 128
}
func validLoopJSON(b json.RawMessage, max int) bool {
	if b == nil {
		return true
	}
	if len(b) > max {
		return false
	}
	// encoding/json compacts RawMessage and escapes HTML on persistence. Bound
	// that representation too, so a successful write cannot become unreadable.
	encoded, err := json.Marshal(b)
	return err == nil && len(encoded) <= max
}
func validateCommand(c Command) error {
	if c.StepID == "" || len(c.StepID) > 256 || !validLoopJSON(c.Input, MaxLoopStateBytes) || !validLoopJSON(c.State, MaxLoopStateBytes) || !validLoopJSON(c.Output, MaxLoopStateBytes) {
		return ErrInvalidInput
	}
	if c.Kind != StepCustom && (c.Name != "" || c.Version != "" || c.Input != nil || c.Recovery != "") {
		return ErrInvalidInput
	}
	if c.Kind != StepModel && c.FinishOnText || c.Kind != StepComplete && c.Output != nil {
		return ErrInvalidInput
	}
	switch c.Kind {
	case StepModel, StepTools, StepComplete, StepYield:
	case StepCustom:
		if c.Name == "" || len(c.Name) > 128 || c.Version == "" || len(c.Version) > 128 || c.Recovery != "" && c.Recovery != Suspend && c.Recovery != Retry && c.Recovery != Resolve {
			return ErrInvalidInput
		}
	default:
		return ErrInvalidInput
	}
	return nil
}
func validateLoop(l *LoopCheckpoint) error {
	if l == nil {
		return nil
	}
	if !validLoopInfo(l.Info) || l.MaxSteps < 1 || l.MaxSteps > 100000 || len(l.History) > l.MaxSteps || !validLoopJSON(l.State, MaxLoopStateBytes) || !validLoopJSON(l.Result, MaxLoopStateBytes) {
		return ErrInvalidState
	}
	seen := map[string]bool{}
	check := func(record StepRecord, pending bool) error {
		if e := validateCommand(record.Command); e != nil {
			return e
		}
		if seen[record.Command.StepID] {
			return ErrInvalidState
		}
		seen[record.Command.StepID] = true
		if record.Attempts < 0 {
			return ErrInvalidState
		}
		if pending {
			if record.Status != StepPending && record.Status != StepRunning || record.Result != nil {
				return ErrInvalidState
			}
			if record.Status == StepRunning && (record.Command.Kind != StepCustom || record.Attempts < 1) {
				return ErrInvalidState
			}
			if record.Status == StepPending && record.Attempts != 0 {
				return ErrInvalidState
			}
		} else if record.Status != StepDone {
			return ErrInvalidState
		}
		if record.Command.Kind != StepCustom && record.Attempts != 0 {
			return ErrInvalidState
		}
		if record.Command.Kind != StepCustom && record.Result != nil {
			return ErrInvalidState
		}
		if record.Command.Kind == StepCustom && !pending && (record.Result == nil || record.Attempts < 1) {
			return ErrInvalidState
		}
		if record.Result != nil && !validLoopJSON(record.Result.Output, MaxStepResultBytes) {
			return ErrInvalidState
		}
		return nil
	}
	for i, r := range l.History {
		if r.Command.Kind == StepComplete && (i != len(l.History)-1 || l.Pending != nil) {
			return ErrInvalidState
		}
		if e := check(r, false); e != nil {
			return e
		}
	}
	if l.Result != nil {
		if len(l.History) == 0 || l.History[len(l.History)-1].Command.Kind != StepComplete || !EqualJSON(l.Result, l.History[len(l.History)-1].Command.Output) {
			return ErrInvalidState
		}
	}
	if l.Pending != nil {
		if len(l.History) >= l.MaxSteps {
			return ErrInvalidState
		}
		return check(*l.Pending, true)
	}
	return nil
}
func validateLoopTransition(before, after Snapshot) error {
	a, b := before.Loop, after.Loop
	if a == nil {
		if b == nil {
			return nil
		}
		if !EqualJSON(b, legacyLoopCheckpoint(before)) {
			return ErrInvalidState
		}
		return nil
	}
	if b == nil || a.Info != b.Info || a.MaxSteps != b.MaxSteps || len(b.History) < len(a.History) || len(b.History) > len(a.History)+1 {
		return ErrInvalidState
	}
	for i := range a.History {
		if !EqualJSON(a.History[i], b.History[i]) {
			return errors.New("committed loop history changed")
		}
	}
	completed := len(b.History) == len(a.History)+1
	if completed {
		last := b.History[len(b.History)-1]
		if a.Pending == nil || b.Pending != nil || !EqualJSON(a.Pending.Command, last.Command) || last.Attempts < a.Pending.Attempts || last.Attempts > a.Pending.Attempts+1 {
			return ErrInvalidState
		}
		if last.Command.Kind == StepCustom && (a.Pending.Status != StepRunning || last.Attempts != a.Pending.Attempts) {
			return ErrInvalidState
		}
		if last.Command.Kind != StepCustom && last.Result != nil {
			return ErrInvalidState
		}
		if last.Command.Kind == StepTools && !stepsDone(after) {
			return ErrInvalidState
		}
		expected := a.State
		if last.Command.State != nil {
			expected = last.Command.State
		}
		if !EqualJSON(expected, b.State) {
			return ErrInvalidState
		}
		if last.Command.Kind != StepComplete && !EqualJSON(a.Result, b.Result) || last.Command.Kind == StepComplete && !EqualJSON(last.Command.Output, b.Result) {
			return ErrInvalidState
		}
	} else {
		if !EqualJSON(a.State, b.State) || !EqualJSON(a.Result, b.Result) {
			return ErrInvalidState
		}
		if a.Pending != nil {
			if b.Pending == nil || !EqualJSON(a.Pending.Command, b.Pending.Command) || b.Pending.Attempts < a.Pending.Attempts || b.Pending.Attempts > a.Pending.Attempts+1 || a.Pending.Status == StepRunning && b.Pending.Status != StepRunning {
				return ErrInvalidState
			}
		} else if b.Pending != nil && (b.Pending.Status != StepPending || b.Pending.Attempts != 0) {
			return ErrInvalidState
		}
	}
	// A recorded model action can only complete together with its response.
	if before.Turns != after.Turns && (a.Pending == nil || a.Pending.Command.Kind != StepModel || !completed) {
		return ErrInvalidState
	}
	if completed && a.Pending.Command.Kind == StepModel && after.Turns != before.Turns+1 {
		return ErrInvalidState
	}
	if completed && a.Pending.Command.Kind != StepModel && after.Turns != before.Turns {
		return ErrInvalidState
	}
	return nil
}

// An old pinned request must be resumed as the model action it already is;
// creating an empty loop cursor would invalidate that checkpoint or replan it.
func legacyLoopCheckpoint(s Snapshot) *LoopCheckpoint {
	l := &LoopCheckpoint{Info: (DefaultLoop{}).Info(), MaxSteps: DefaultMaxSteps}
	if s.Prepared != nil {
		l.Pending = &StepRecord{Command: Command{StepID: fmt.Sprintf("model-%d", s.Turns+1), Kind: StepModel, FinishOnText: true}, Status: StepPending}
	}
	return l
}
func finishLoopStep(s Snapshot, result *StepResult) Snapshot {
	next := s.Clone()
	record := next.Loop.Pending.Clone()
	record.Status = StepDone
	record.Result = result
	if result != nil {
		v := *result
		v.Output = slices.Clone(v.Output)
		record.Result = &v
	}
	if record.Command.State != nil {
		next.Loop.State = slices.Clone(record.Command.State)
	}
	if record.Command.Kind == StepComplete {
		next.Loop.Result = slices.Clone(record.Command.Output)
	}
	next.Loop.History = append(next.Loop.History, record)
	next.Loop.Pending = nil
	return next
}
func stepsDone(s Snapshot) bool {
	for _, call := range s.Calls {
		if call.Status != ToolDone {
			return false
		}
	}
	return true
}
