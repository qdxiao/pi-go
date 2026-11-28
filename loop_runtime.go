package pi

import (
	"context"
	"errors"
	"maps"
	"slices"
)

type stepKey struct{ name, version string }

func makeStepBindings(bindings []StepBinding) (map[stepKey]StepBinding, error) {
	out := map[stepKey]StepBinding{}
	for _, binding := range bindings {
		key := stepKey{binding.Name, binding.Version}
		if binding.Name == "" || len(binding.Name) > 128 || binding.Version == "" || len(binding.Version) > 128 || nilInterface(binding.Executor) || binding.Timeout < 0 || binding.MaxResultBytes < 0 || binding.MaxResultBytes > MaxStepResultBytes {
			return nil, ErrInvalidInput
		}
		if _, ok := out[key]; ok {
			return nil, ErrConflict
		}
		if nilInterface(binding.Resolver) {
			binding.Resolver = nil
		}
		if binding.MaxResultBytes == 0 {
			binding.MaxResultBytes = MaxStepResultBytes
		}
		out[key] = binding
	}
	return out, nil
}
func (r *Runtime) validateAction(s Snapshot, c Command) error {
	if e := validateCommand(c); e != nil {
		return e
	}
	if c.Kind != StepModel && s.Prepared != nil {
		return ErrInvalidState
	}
	switch c.Kind {
	case StepModel:
		if nilInterface(r.cfg.Model) {
			return ErrUnsupported
		}
		if !stepsDone(s) {
			return ErrInvalidState
		}
		if s.Turns >= s.MaxTurns {
			return ErrBudget
		}
	case StepComplete:
		if !stepsDone(s) {
			return ErrInvalidState
		}
	case StepCustom:
		b, ok := r.steps[stepKey{c.Name, c.Version}]
		if !ok {
			return ErrUnsupported
		}
		if c.Recovery == Resolve && b.Resolver == nil {
			return ErrUnsupported
		}
	}
	return nil
}
func (r *Runtime) driveLoop(ctx context.Context, s *Snapshot, fence uint64, save func(Snapshot) error, emit func(Event)) (Snapshot, error) {
	for {
		if e := ctx.Err(); e != nil {
			return *s, wrap(KindState, "loop", s.ID, "", e)
		}
		if s.Status.Terminal() {
			return *s, nil
		}
		if s.Loop.Pending == nil {
			if len(s.Loop.History) >= s.Loop.MaxSteps {
				return *s, wrap(KindBudget, "step_budget", s.ID, "", ErrBudget)
			}
			command, e := r.cfg.Loop.Next(ctx, LoopView{Snapshot: s.Clone()})
			if e != nil {
				return *s, wrap(KindLoop, "loop_next", s.ID, "", e)
			}
			command = command.Clone()
			if e = r.validateAction(*s, command); e != nil {
				return *s, wrapLoopAction("loop_plan", s.ID, command.StepID, e)
			}
			for _, done := range s.Loop.History {
				if done.Command.StepID == command.StepID {
					return *s, wrap(KindLoop, "duplicate_step", s.ID, command.StepID, ErrConflict)
				}
			}
			next := s.Clone()
			next.Loop.Pending = &StepRecord{Command: command, Status: StepPending}
			next.Status = RunRunning
			if e = save(next); e != nil {
				return *s, e
			}
		}
		command := s.Loop.Pending.Command.Clone()
		if e := r.validateAction(*s, command); e != nil {
			return *s, wrapLoopAction("loop_execute", s.ID, command.StepID, e)
		}
		switch command.Kind {
		case StepModel:
			if e := r.runModelStep(ctx, s, save, emit); e != nil {
				return *s, e
			}
		case StepTools:
			if e := r.runTools(ctx, s, fence, save, emit); e != nil {
				return *s, e
			}
			next := finishLoopStep(*s, nil)
			next.Status = RunRunning
			if e := save(next); e != nil {
				return *s, e
			}
		case StepCustom:
			if e := r.runCustomStep(ctx, s, fence, save); e != nil {
				return *s, e
			}
		case StepComplete, StepYield:
			if e := r.checkBudget(ctx, *s, BudgetBeforeStep, nil, nil); e != nil {
				return *s, wrap(KindBudget, "before_step", s.ID, command.StepID, e)
			}
			next := finishLoopStep(*s, nil)
			if command.Kind == StepComplete {
				next.Status = RunCompleted
			} else {
				next.Status = RunInterrupted
			}
			if e := save(next); e != nil {
				return *s, e
			}
			emit(Event{Type: EventCheckpoint, RunID: s.ID, Status: s.Status})
			return *s, nil
		}
	}
}

func wrapLoopAction(op, runID, stepID string, err error) error {
	kind := KindLoop
	if errors.Is(err, ErrBudget) {
		kind = KindBudget
	}
	return wrap(kind, op, runID, stepID, err)
}
func (r *Runtime) runCustomStep(ctx context.Context, s *Snapshot, fence uint64, save func(Snapshot) error) error {
	record := s.Loop.Pending.Clone()
	command := record.Command
	binding := r.steps[stepKey{command.Name, command.Version}]
	executor := binding.Executor
	if record.Status == StepRunning {
		switch command.Recovery {
		case "", Suspend:
			next := s.Clone()
			next.Status = RunSuspended
			if e := save(next); e != nil {
				return e
			}
			return wrap(KindStep, "recover_step", s.ID, command.StepID, ErrSuspended)
		case Resolve:
			executor = binding.Resolver
		case Retry:
		default:
			return ErrInvalidState
		}
	}
	if e := r.checkBudget(ctx, *s, BudgetBeforeStep, nil, nil); e != nil {
		return wrap(KindBudget, "before_step", s.ID, command.StepID, e)
	}
	next := s.Clone()
	next.Status = RunRunning
	next.Loop.Pending.Status = StepRunning
	next.Loop.Pending.Attempts++
	if e := save(next); e != nil {
		return e
	}
	if binding.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, binding.Timeout)
		defer cancel()
	}
	sc := StepContext{Scope: s.Scope, RunID: s.ID, Metadata: maps.Clone(s.Metadata), Fence: fence, Command: command.Clone(), State: slices.Clone(s.Loop.State)}
	result, e := executor.Execute(ctx, sc.Clone())
	if e != nil {
		return wrap(KindStep, "execute_step", s.ID, command.StepID, e)
	}
	if e = ctx.Err(); e != nil {
		return wrap(KindStep, "execute_step", s.ID, command.StepID, e)
	}
	result.Output = slices.Clone(result.Output)
	if !validLoopJSON(result.Output, binding.MaxResultBytes) {
		return wrap(KindStep, "step_result", s.ID, command.StepID, errors.New("invalid or oversized step result"))
	}
	next = finishLoopStep(*s, &result)
	next.Status = RunRunning
	return save(next)
}
