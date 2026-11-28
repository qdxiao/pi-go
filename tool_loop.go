package pi

import (
	"context"
	"errors"
	"fmt"
	"maps"
)

type toolWork struct {
	index      int
	context    ToolContext
	definition Tool
	recovery   Recovery
	unknown    bool
	rejection  *ToolResult
}

func (r *Runtime) preflightTool(ctx context.Context, s Snapshot, index int, fence uint64) (toolWork, error) {
	call := s.Calls[index]
	definition, ok := findTool(s, call.Call.Name)
	if !ok {
		return toolWork{}, wrap(KindState, "tool_definition", s.ID, call.Call.ID, ErrNotFound)
	}
	tc := ToolContext{Scope: s.Scope, RunID: s.ID, Metadata: maps.Clone(s.Metadata), Fence: fence, Definition: definition, Call: call.Call.Clone()}
	w := toolWork{index: index, context: tc, definition: definition, unknown: call.Status == ToolRunning, recovery: r.cfg.Recovery}
	if definition.Recovery != "" {
		w.recovery = definition.Recovery
	}
	if w.unknown && r.cfg.RecoveryDecider != nil {
		var e error
		w.recovery, e = r.cfg.RecoveryDecider.DecideRecovery(ctx, tc.Clone())
		if e != nil {
			return w, wrap(KindTool, "decide_recovery", s.ID, call.Call.ID, e)
		}
	}
	if w.recovery != Suspend && w.recovery != Retry && w.recovery != Resolve {
		return w, wrap(KindTool, "decide_recovery", s.ID, call.Call.ID, ErrInvalidInput)
	}
	if w.unknown && w.recovery == Suspend {
		return w, ErrSuspended
	}
	if !w.unknown && r.cfg.Validator != nil {
		if e := r.cfg.Validator.Validate(ctx, tc.Clone()); e != nil {
			if ctx.Err() != nil {
				return w, wrap(KindTool, "validate_arguments", s.ID, call.Call.ID, ctx.Err())
			}
			if !errors.Is(e, ErrInvalidInput) {
				return w, wrap(KindTool, "validate_arguments", s.ID, call.Call.ID, e)
			}
			result := ToolResult{Content: "argument validation rejected: " + e.Error(), IsError: true}
			w.rejection = &result
			return w, nil
		}
	}
	// A persisted host decision remains binding even if a resumed Runtime is
	// accidentally configured without the original Policy implementation.
	for _, request := range s.Approvals {
		if request.ID == approvalID(s, call) {
			if e := approvalGranted(s, call); e != nil {
				return w, wrap(KindPermission, "approval", s.ID, call.Call.ID, e)
			}
		}
	}
	if r.cfg.Policy != nil {
		if e := r.cfg.Policy.Authorize(ctx, tc.Clone()); e != nil {
			if errors.Is(e, ErrApprovalRequired) {
				if decision := approvalGranted(s, call); decision == nil {
					e = nil
				} else {
					e = decision
				}
			}
			if e != nil {
				return w, wrap(KindPermission, "authorize_tool", s.ID, call.Call.ID, e)
			}
		}
	}
	if h := r.cfg.Hooks.BeforeTool; h != nil {
		if e := h(ctx, tc.Clone()); e != nil {
			return w, wrap(KindHook, "before_tool", s.ID, call.Call.ID, e)
		}
	}
	if w.unknown && w.recovery == Resolve && r.cfg.Resolver == nil {
		return w, wrap(KindTool, "resolve_tool", s.ID, call.Call.ID, errors.New("recovery resolver required"))
	}
	if (!w.unknown || w.recovery != Resolve) && r.cfg.Executor == nil {
		return w, wrap(KindTool, "execute_tool", s.ID, call.Call.ID, errors.New("tool executor unavailable"))
	}
	return w, nil
}
func (r *Runtime) executeTool(ctx context.Context, w toolWork) (ToolResult, error) {
	if w.definition.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, w.definition.Timeout)
		defer cancel()
	}
	if e := ctx.Err(); e != nil {
		return ToolResult{}, wrap(KindTool, "execute_tool", w.context.RunID, w.context.Call.ID, e)
	}
	var result ToolResult
	var e error
	if w.unknown && w.recovery == Resolve {
		result, e = r.cfg.Resolver.Resolve(ctx, w.context.Clone())
	} else {
		result, e = r.cfg.Executor.Execute(ctx, w.context.Clone())
	}
	if e != nil {
		return ToolResult{}, wrap(KindTool, "execute_tool", w.context.RunID, w.context.Call.ID, e)
	}
	if e = ctx.Err(); e != nil {
		return ToolResult{}, wrap(KindTool, "execute_tool", w.context.RunID, w.context.Call.ID, e)
	}
	limit := w.definition.MaxResultBytes
	if limit == 0 {
		limit = 1 << 20
	}
	if len(result.Content) > limit {
		result = ToolResult{Content: fmt.Sprintf("tool result exceeded %d bytes; use a bounded result or artifact reference", limit), IsError: true}
	}
	if h := r.cfg.Hooks.AfterTool; h != nil {
		if e := h(ctx, w.context.Clone(), result); e != nil {
			return ToolResult{}, wrap(KindHook, "after_tool", w.context.RunID, w.context.Call.ID, e)
		}
	}
	return result, nil
}
func publishToolResult(s Snapshot, index int, result ToolResult, rejected bool) Snapshot {
	next := s.Clone()
	next.Status = RunRunning
	next.Calls[index].Status = ToolDone
	next.Calls[index].Result = &result
	next.Calls[index].Rejected = rejected
	next.Messages = append(next.Messages, Message{Version: CurrentMessageVersion, Role: RoleTool, Content: result.Content, ToolCallID: next.Calls[index].Call.ID, IsError: result.IsError})
	return next
}
func finalizeReady(s *Snapshot, save func(Snapshot) error) error {
	for i, call := range s.Calls {
		if call.Status == ToolDone {
			continue
		}
		if call.Status != ToolReady {
			break
		}
		if e := save(publishToolResult(*s, i, *call.Result, call.Rejected)); e != nil {
			return e
		}
	}
	return nil
}
func suspendTools(s *Snapshot, callID string, save func(Snapshot) error) error {
	next := s.Clone()
	next.Status = RunSuspended
	if e := save(next); e != nil {
		return e
	}
	return wrap(KindState, "recover_tool", s.ID, callID, ErrSuspended)
}
func (r *Runtime) runTools(ctx context.Context, s *Snapshot, fence uint64, save func(Snapshot) error, emit func(Event)) error {
	parallel := r.cfg.MaxParallelTools > 1 && len(s.Calls) > 1
	for _, c := range s.Calls {
		if d, ok := findTool(*s, c.Call.Name); ok && d.ExecutionMode == ToolExecutionSequential {
			parallel = false
		}
	}
	if parallel {
		return r.runParallelTools(ctx, s, fence, save, emit)
	}
	for i := range s.Calls {
		call := s.Calls[i]
		if call.Status == ToolDone {
			continue
		}
		if call.Status == ToolReady {
			if e := finalizeReady(s, save); e != nil {
				return e
			}
			continue
		}
		w, e := r.preflightTool(ctx, *s, i, fence)
		if errors.Is(e, ErrApprovalRequired) {
			return waitApproval(s, call.Call.ID, save)
		}
		if errors.Is(e, ErrSuspended) {
			return suspendTools(s, call.Call.ID, save)
		}
		if e != nil {
			return e
		}
		if w.rejection != nil {
			if e = save(publishToolResult(*s, i, *w.rejection, true)); e != nil {
				return e
			}
			emit(Event{Type: EventToolRejected, RunID: s.ID, CallID: call.Call.ID})
			continue
		}
		if e = ctx.Err(); e != nil {
			return wrap(KindTool, "execute_tool", s.ID, call.Call.ID, e)
		}
		if e = r.checkBudget(ctx, *s, BudgetBeforeTool, nil, &w.context); e != nil {
			return wrap(KindBudget, "before_tool", s.ID, call.Call.ID, e)
		}
		next := s.Clone()
		next.Status = RunRunning
		next.Calls[i].Status = ToolRunning
		next.ToolAttempts++
		next.LastDispatchCallID = call.Call.ID
		if e = save(next); e != nil {
			return e
		}
		emit(Event{Type: EventToolStart, RunID: s.ID, CallID: call.Call.ID})
		result, e := r.executeTool(ctx, w)
		if e != nil {
			return e
		}
		if e = save(publishToolResult(*s, i, result, false)); e != nil {
			return e
		}
		emit(Event{Type: EventToolEnd, RunID: s.ID, CallID: call.Call.ID})
	}
	return nil
}

type toolCompletion struct {
	work   toolWork
	result ToolResult
	err    error
}

func (r *Runtime) runParallelTools(ctx context.Context, s *Snapshot, fence uint64, save func(Snapshot) error, emit func(Event)) error {
	if e := finalizeReady(s, save); e != nil {
		return e
	}
	var work []toolWork
	// Preflight is serial and completes before any new external action starts.
	for i, call := range s.Calls {
		if call.Status == ToolDone || call.Status == ToolReady {
			continue
		}
		w, e := r.preflightTool(ctx, *s, i, fence)
		if errors.Is(e, ErrApprovalRequired) {
			return waitApproval(s, call.Call.ID, save)
		}
		if errors.Is(e, ErrSuspended) {
			return suspendTools(s, call.Call.ID, save)
		}
		if e != nil {
			return e
		}
		if w.rejection != nil {
			next := s.Clone()
			next.Status = RunRunning
			next.Calls[i].Status = ToolReady
			next.Calls[i].Rejected = true
			result := *w.rejection
			next.Calls[i].Result = &result
			if e = save(next); e != nil {
				return e
			}
			emit(Event{Type: EventToolRejected, RunID: s.ID, CallID: call.Call.ID})
		} else {
			work = append(work, w)
		}
	}
	workerCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan toolCompletion, r.cfg.MaxParallelTools)
	active, nextWork := 0, 0
	stopped := false
	failures := map[int]error{}
	for active > 0 || (!stopped && nextWork < len(work)) {
		for !stopped && active < r.cfg.MaxParallelTools && nextWork < len(work) {
			w := work[nextWork]
			if e := ctx.Err(); e != nil {
				failures[w.index] = wrap(KindTool, "execute_tool", s.ID, w.context.Call.ID, e)
				stopped = true
				cancel()
				break
			}
			if e := r.checkBudget(ctx, *s, BudgetBeforeTool, nil, &w.context); e != nil {
				failures[w.index] = wrap(KindBudget, "before_tool", s.ID, w.context.Call.ID, e)
				stopped = true
				break
			}
			next := s.Clone()
			next.Status = RunRunning
			next.Calls[w.index].Status = ToolRunning
			next.ToolAttempts++
			next.LastDispatchCallID = w.context.Call.ID
			if e := save(next); e != nil {
				failures[w.index] = e
				stopped = true
				cancel()
				break
			}
			emit(Event{Type: EventToolStart, RunID: s.ID, CallID: w.context.Call.ID})
			active++
			nextWork++
			go func(w toolWork) {
				result, e := r.executeTool(workerCtx, w)
				results <- toolCompletion{work: w, result: result, err: e}
			}(w)
		}
		if active == 0 {
			break
		}
		completed := <-results
		active--
		if completed.err != nil {
			failures[completed.work.index] = completed.err
			stopped = true
			continue
		}
		next := s.Clone()
		next.Calls[completed.work.index].Status = ToolReady
		result := completed.result
		next.Calls[completed.work.index].Result = &result
		if e := save(next); e != nil {
			failures[completed.work.index] = e
			stopped = true
			cancel()
			continue
		}
		emit(Event{Type: EventToolEnd, RunID: s.ID, CallID: completed.work.context.Call.ID})
		if e := finalizeReady(s, save); e != nil {
			failures[completed.work.index] = e
			stopped = true
			cancel()
		}
	}
	if e := finalizeReady(s, save); e != nil {
		failures[-1] = e
	}
	var joined []error
	if e := failures[-1]; e != nil {
		joined = append(joined, e)
	}
	for i := range s.Calls {
		if e := failures[i]; e != nil {
			joined = append(joined, e)
		}
	}
	return errors.Join(joined...)
}
