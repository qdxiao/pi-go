package pi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"time"
)

type Runtime struct {
	cfg      Config
	loopInfo LoopInfo
	steps    map[stepKey]StepBinding
}

func New(cfg Config) (*Runtime, error) {
	if nilInterface(cfg.Loop) {
		cfg.Loop = DefaultLoop{}
	}
	info := cfg.Loop.Info()
	if !validLoopInfo(info) {
		return nil, ErrInvalidInput
	}
	bindings, e := makeStepBindings(cfg.Steps)
	if e != nil {
		return nil, e
	}
	cfg.Steps = append([]StepBinding(nil), cfg.Steps...)
	if nilInterface(cfg.Store) || nilInterface(cfg.Model) && info == (DefaultLoop{}).Info() {
		return nil, wrap(KindInput, "configure", "", "", errors.New("state store and a model for DefaultLoop are required"))
	}
	if nilInterface(cfg.Executor) {
		cfg.Executor = nil
	}
	if nilInterface(cfg.Policy) {
		cfg.Policy = nil
	}
	if nilInterface(cfg.Resources) {
		cfg.Resources = nil
	}
	if nilInterface(cfg.Resolver) {
		cfg.Resolver = nil
	}
	if nilInterface(cfg.RecoveryDecider) {
		cfg.RecoveryDecider = nil
	}
	if nilInterface(cfg.ContextBuilder) {
		cfg.ContextBuilder = DefaultContextBuilder{}
	}
	if cfg.Memory != nil {
		copy := *cfg.Memory
		cfg.Memory = &copy
		if nilInterface(copy.Store) {
			return nil, wrap(KindInput, "configure", "", "", errors.New("memory store required"))
		}
		if copy.Limit == 0 {
			cfg.Memory.Limit = 5
		}
		if copy.MaxBytes == 0 {
			cfg.Memory.MaxBytes = 16384
		}
		if cfg.Memory.Limit < 1 || cfg.Memory.Limit > 1000 || cfg.Memory.MaxBytes < 1 {
			return nil, wrap(KindInput, "configure", "", "", ErrInvalidInput)
		}
	}
	if cfg.AutoCompact != nil {
		copy := *cfg.AutoCompact
		cfg.AutoCompact = &copy
		if nilInterface(copy.Compactor) || copy.ThresholdTokens < 1 || copy.KeepRecentMessages < 0 {
			return nil, wrap(KindInput, "configure", "", "", ErrInvalidInput)
		}
		if copy.KeepRecentMessages == 0 {
			cfg.AutoCompact.KeepRecentMessages = 4
		}
	}
	if nilInterface(cfg.Validator) {
		cfg.Validator = nil
	}
	if nilInterface(cfg.DurableEvents) {
		cfg.DurableEvents = nil
	}
	if nilInterface(cfg.BudgetEstimator) {
		cfg.BudgetEstimator = nil
	}
	if nilInterface(cfg.CostEstimator) {
		cfg.CostEstimator = nil
	}
	if nilInterface(cfg.BudgetPolicy) {
		cfg.BudgetPolicy = nil
	}
	if cfg.MaxParallelTools == 0 {
		cfg.MaxParallelTools = 1
	}
	if cfg.MaxParallelTools < 1 || cfg.MaxParallelTools > 256 {
		return nil, wrap(KindInput, "configure", "", "", ErrInvalidInput)
	}
	if cfg.MaxResourceBytes == 0 {
		cfg.MaxResourceBytes = 256 << 10
	}
	if cfg.MaxInstructionBytes == 0 {
		cfg.MaxInstructionBytes = 1 << 20
	}
	if cfg.MaxResourceBytes < 1 || cfg.MaxInstructionBytes < 1 {
		return nil, wrap(KindInput, "configure", "", "", ErrInvalidInput)
	}
	if cfg.Recovery == "" {
		cfg.Recovery = Suspend
	}
	if cfg.Recovery != Suspend && cfg.Recovery != Retry && cfg.Recovery != Resolve {
		return nil, wrap(KindInput, "configure", "", "", errors.New("invalid recovery policy"))
	}
	if cfg.Recovery == Resolve && cfg.Resolver == nil {
		return nil, wrap(KindInput, "configure", "", "", errors.New("resolve recovery requires resolver"))
	}
	return &Runtime{cfg: cfg, loopInfo: info, steps: bindings}, nil
}

func nilInterface(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return rv.IsNil()
	}
	return false
}

func (r *Runtime) Run(ctx context.Context, req Request) (Snapshot, error) {
	invalid := func(err error) (Snapshot, error) {
		return Snapshot{}, wrap(KindInput, "validate_request", req.ID, "", err)
	}
	if req.ID == "" {
		return invalid(errors.New("run ID required"))
	}
	if req.MaxSteps == 0 {
		req.MaxSteps = DefaultMaxSteps
	}
	if req.MaxSteps < 1 || req.MaxSteps > 100000 || !validLoopJSON(req.LoopState, MaxLoopStateBytes) {
		return invalid(ErrInvalidInput)
	}
	if req.MaxTurns < 0 {
		return invalid(errors.New("negative turn budget"))
	}
	if req.MaxTurns == 0 {
		req.MaxTurns = 20
	}
	if err := validateTools(req.Tools); err != nil {
		return invalid(err)
	}
	if e := validateBudget(req.Budget); e != nil {
		return invalid(e)
	}
	if req.Budget.MaxCostMicros > 0 && (r.cfg.BudgetEstimator == nil || r.cfg.CostEstimator == nil) {
		return invalid(errors.New("cost budget requires usage and cost estimators"))
	}
	if err := validateMessages(req.Messages); err != nil {
		return invalid(err)
	}
	if schemaValidator, ok := r.cfg.Validator.(ToolSchemaValidator); ok {
		for _, tool := range req.Tools {
			if e := schemaValidator.ValidateSchema(ctx, req.Scope, CloneTools([]Tool{tool})[0]); e != nil {
				return invalid(e)
			}
		}
	}
	if len(req.Tools) > 0 && r.cfg.Executor == nil {
		return invalid(errors.New("tools require executor"))
	}
	if len(req.Resources) > 0 && r.cfg.Resources == nil {
		return invalid(errors.New("resources require resolver"))
	}
	if err := validateManifest(req.Manifest, req.SelectedSkills); err != nil {
		return invalid(err)
	}
	if len(req.Instructions) > r.cfg.MaxInstructionBytes {
		return invalid(ErrBudget)
	}
	var attachErr error
	req.Messages, attachErr = attachManifest(req.Messages, req.Manifest)
	if attachErr != nil {
		return invalid(attachErr)
	}
	s := Snapshot{Version: CurrentSnapshotVersion, Scope: req.Scope, ID: req.ID, ParentRunID: req.ParentRunID, Status: RunReady, Metadata: maps.Clone(req.Metadata), Instructions: req.Instructions, Messages: CloneMessages(req.Messages), Tools: CloneTools(req.Tools), ResourceRefs: append([]ResourceRef(nil), req.Resources...), MaxTurns: req.MaxTurns}
	s.Loop = &LoopCheckpoint{Info: r.loopInfo, MaxSteps: req.MaxSteps, State: append(req.LoopState[:0:0], req.LoopState...)}
	s.StartedAt = time.Now().UTC()
	s.Budget = req.Budget
	if req.Manifest != nil {
		m := req.Manifest.Clone()
		s.Manifest = &m
	}
	s.SelectedSkills = append([]string(nil), req.SelectedSkills...)
	s.ResourceVariables = maps.Clone(req.ResourceVariables)
	var sessionStore SessionStore
	var sessionRevision uint64
	if req.SessionID != "" {
		var ok bool
		sessionStore, ok = r.cfg.Store.(SessionStore)
		if !ok {
			return invalid(ErrUnsupported)
		}
		if e := validateSessionInput(req.Messages); e != nil {
			return invalid(e)
		}
		session, e := sessionStore.LoadSession(ctx, req.Scope, req.SessionID)
		if e != nil {
			return Snapshot{}, wrap(KindStorage, "load_session", req.ID, "", e)
		}
		if req.BranchID == "" {
			req.BranchID = session.ActiveBranch
		}
		branch, ok := session.Branches[req.BranchID]
		if !ok {
			return invalid(ErrNotFound)
		}
		s.SessionID = req.SessionID
		s.BranchID = req.BranchID
		s.BaseHead = branch.Head
		s.InputID = req.InputID
		sessionRevision = session.Revision
	} else if req.BranchID != "" || req.InputID != "" {
		return invalid(errors.New("branch/input require session"))
	}
	s = appendJournal(nil, s)
	if err := ValidateSnapshot(s); err != nil {
		return invalid(err)
	}
	var createErr error
	if sessionStore != nil {
		createErr = sessionStore.CreateSessionRun(ctx, s.Clone(), sessionRevision)
	} else {
		createErr = r.cfg.Store.Create(ctx, s.Clone())
	}
	if err := createErr; err != nil {
		return Snapshot{}, wrap(KindStorage, "create", req.ID, "", err)
	}
	if e := r.deliverEvents(ctx, s, 0); e != nil {
		return s, e
	}
	return r.Resume(ctx, req.Scope, req.ID)
}

func (r *Runtime) Resume(ctx context.Context, scope Scope, id string) (out Snapshot, err error) {
	lease, e := r.cfg.Store.Acquire(ctx, scope, id)
	if e != nil {
		return out, wrap(KindStorage, "acquire", id, "", e)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err = errors.Join(err, wrap(KindStorage, "release", id, "", r.cfg.Store.Release(cleanup, scope, id, lease)))
	}()
	loaded, e := r.cfg.Store.Load(ctx, scope, id)
	if e != nil {
		return out, wrap(KindStorage, "load", id, "", e)
	}
	if loaded.ID != id || loaded.Scope != scope {
		return loaded.Clone(), wrap(KindState, "load", id, "", errors.New("store returned wrong identity"))
	}
	s, e := UpgradeSnapshot(loaded)
	if e != nil {
		return loaded.Clone(), wrap(KindState, "load", id, "", e)
	}
	if s.Loop != nil && s.Loop.Info != r.loopInfo || s.Loop == nil && r.loopInfo != (DefaultLoop{}).Info() {
		return s, wrap(KindState, "loop_version", id, "", ErrUnsupported)
	}
	defer func() {
		// Diagnostic status commits intentionally bypass hooks: a failed hook must
		// not prevent recording interruption. They do not alter business history.
		if err != nil && !s.Status.Terminal() && !errors.Is(err, ErrSuspended) && !errors.Is(err, ErrApprovalRequired) && s.Status != RunInterrupted {
			next := s.Clone()
			next.Status = RunInterrupted
			next = appendJournal(&s, next)
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			if e := r.cfg.Store.Save(cleanup, next.Clone(), s.Revision, lease); e != nil {
				err = errors.Join(err, wrap(KindStorage, "interrupt", id, "", e))
			} else {
				next.Revision++
				s = next
			}
			cancel()
		}
		out = s.Clone()
	}()
	if s.Status.Terminal() {
		return s, wrap(KindState, "resume", id, "", ErrTerminal)
	}
	if s.Budget.MaxCostMicros > 0 && (r.cfg.BudgetEstimator == nil || r.cfg.CostEstimator == nil) {
		return s, wrap(KindBudget, "budget_configuration", id, "", ErrUnsupported)
	}
	if s.StartedAt.IsZero() {
		s.StartedAt = time.Now().UTC()
	}
	if s.Budget.MaxDuration > 0 {
		parent := ctx
		deadline := s.StartedAt.Add(s.Budget.MaxDuration)
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer func() {
			cancel()
			if err != nil && !time.Now().Before(deadline) && parent.Err() == nil {
				err = errors.Join(err, ErrBudget)
			}
		}()
	}
	var fence uint64
	if inspector, ok := r.cfg.Store.(LeaseInspector); ok {
		info, e := inspector.InspectLease(ctx, scope, id)
		if e != nil {
			return s, wrap(KindStorage, "inspect_lease", id, "", e)
		}
		if info.Token != lease {
			return s, wrap(KindStorage, "inspect_lease", id, "", ErrBusy)
		}
		fence = info.Generation
	}
	save := func(next Snapshot) error {
		next = appendJournal(&s, next)
		if e := ValidateTransition(s, next); e != nil {
			return wrap(KindState, "commit", id, "", e)
		}
		if h := r.cfg.Hooks.BeforeCommit; h != nil {
			if e := h(ctx, next.Clone()); e != nil {
				return wrap(KindHook, "before_commit", id, "", e)
			}
		}
		if e := r.cfg.Store.Save(ctx, next.Clone(), s.Revision, lease); e != nil {
			return wrap(KindStorage, "save", id, "", e)
		}
		previousEvents := len(s.Journal)
		next.Revision = s.Revision + 1
		s = next.Clone()
		if h := r.cfg.Hooks.AfterCommit; h != nil {
			h(ctx, s.Clone())
		}
		return r.deliverEvents(ctx, s, previousEvents)
	}
	emit := func(e Event) {
		e.Scope = scope
		if r.cfg.Events != nil {
			r.cfg.Events(e)
		}
	}
	if s.Loop == nil {
		next := s.Clone()
		next.Loop = legacyLoopCheckpoint(s)
		if next.Loop.Pending != nil && next.Status == RunReady {
			next.Status = RunRunning
		}
		if e := save(next); e != nil {
			return s, e
		}
	}
	if !s.ResourcesReady {
		next, e := r.resolveResources(ctx, s)
		if e != nil {
			return s, wrap(KindResource, "resolve_resource", id, "", e)
		}
		if e = save(next); e != nil {
			return s, e
		}
	}

	return r.driveLoop(ctx, &s, fence, save, emit)
}

func (r *Runtime) runModelStep(ctx context.Context, s *Snapshot, save func(Snapshot) error, emit func(Event)) error {
	id, scope := s.ID, s.Scope
	if s.Turns >= s.MaxTurns {
		return wrap(KindBudget, "model_budget", id, "", ErrBudget)
	}
	if s.SessionID != "" && s.Prepared == nil {
		store, ok := r.cfg.Store.(SessionStore)
		if !ok {
			return wrap(KindStorage, "poll_input", id, "", ErrUnsupported)
		}
		session, e := store.LoadSession(ctx, scope, s.SessionID)
		if e != nil {
			return wrap(KindStorage, "poll_input", id, "", e)
		}
		if next, found := pendingSteering(*s, session); found {
			if e := save(next); e != nil {
				return e
			}
		}
	}

	var contextSession *Session
	canonicalMessages := CloneMessages(s.Messages)
	if s.SessionID != "" {
		store, ok := r.cfg.Store.(SessionStore)
		if !ok {
			return wrap(KindStorage, "session_context", id, "", ErrUnsupported)
		}
		session, e := store.LoadSession(ctx, scope, s.SessionID)
		if e != nil {
			return wrap(KindStorage, "session_context", id, "", e)
		}
		history, e := SessionHistory(session, s.BaseHead)
		if e != nil {
			return wrap(KindState, "session_context", id, "", e)
		}
		canonicalMessages = append(history, canonicalMessages...)
		contextSession = &session
	}
	if s.Prepared == nil {
		var compactErr error
		contextSession, compactErr = r.autoCompact(ctx, *s, contextSession, canonicalMessages)
		if compactErr != nil {
			return wrap(KindModel, "auto_compact", id, "", compactErr)
		}
		prepared, e := r.prepare(ctx, *s, canonicalMessages, contextSession)
		if e != nil {
			kind := KindModel
			if errors.Is(e, ErrBudget) {
				kind = KindBudget
			}
			return wrap(kind, "prepare_context", id, "", e)
		}
		next := s.Clone()
		next.Prepared = &prepared
		if e := save(next); e != nil {
			return e
		}
	}
	request := s.Prepared.Request.Clone()
	if len(s.Forecasts) == 0 || s.Forecasts[len(s.Forecasts)-1].Turn != s.Turns+1 {
		forecast, e := r.forecast(ctx, *s, request)
		if e != nil {
			return wrap(KindBudget, "forecast", id, "", e)
		}
		next := s.Clone()
		next.Forecasts = append(next.Forecasts, forecast)
		if e = save(next); e != nil {
			return e
		}
	}
	if e := r.checkBudget(ctx, *s, BudgetBeforeModel, &request, nil); e != nil {
		return wrap(KindBudget, "before_model", id, "", e)
	}
	if h := r.cfg.Hooks.BeforeModel; h != nil {
		if e := h(ctx, request.Clone()); e != nil {
			return wrap(KindHook, "before_model", id, "", e)
		}
	}
	if e := ctx.Err(); e != nil {
		return wrap(KindModel, "generate", id, "", e)
	}
	var msg Message
	var e error
	if detailed, ok := r.cfg.Model.(DetailedModel); ok {
		msg, e = detailed.GenerateDetailed(ctx, request.Clone(), func(d ModelDelta) {
			copy := d.Clone()
			if d.Kind == DeltaText {
				emit(Event{Type: EventTextDelta, RunID: id, Delta: d.Text})
			} else {
				emit(Event{Type: EventModelDelta, RunID: id, ModelDelta: &copy})
			}
		})
	} else {
		msg, e = r.cfg.Model.Generate(ctx, request.Clone(), func(delta string) { emit(Event{Type: EventTextDelta, RunID: id, Delta: delta}) })
	}
	if e != nil {
		return wrap(KindModel, "generate", id, "", e)
	}
	if e := ctx.Err(); e != nil {
		return wrap(KindModel, "generate", id, "", e)
	}
	msg = msg.Clone()
	validationView := s.Clone()
	validationView.Messages = canonicalMessages
	if e := validateResponse(validationView, msg); e != nil {
		return wrap(KindModel, "validate_response", id, "", e)
	}
	if h := r.cfg.Hooks.AfterModel; h != nil {
		if e := h(ctx, request.Clone(), msg.Clone()); e != nil {
			return wrap(KindHook, "after_model", id, "", e)
		}
	}
	next := s.Clone()
	next.Turns++
	next.ContextHistory = append(next.ContextHistory, s.Prepared.Clone())
	next.Prepared = nil
	next.Messages = append(next.Messages, msg)
	next.Calls = nil
	for _, c := range msg.ToolCalls {
		next.Calls = append(next.Calls, CallState{Call: c.Clone(), Status: ToolPending})
	}
	if len(next.Calls) == 0 && s.Loop.Pending.Command.FinishOnText {
		next.Status = RunCompleted
	} else {
		next.Status = RunRunning
	}
	next = finishLoopStep(next, nil)
	var costErr error
	next, costErr = r.recordCost(ctx, next, msg)
	if e := save(next); e != nil {
		return e
	}
	emit(Event{Type: EventCheckpoint, RunID: id, Status: s.Status})
	if costErr != nil {
		return wrap(KindBudget, "quote_reported_usage", id, "", costErr)
	}
	if e := r.checkBudget(ctx, *s, BudgetAfterModel, nil, nil); e != nil {
		return wrap(KindBudget, "after_model", id, "", e)
	}

	return nil
}

func validateResponse(s Snapshot, m Message) error {
	if e := ValidateMessage(m); e != nil {
		return e
	}
	if m.Role != RoleAssistant {
		return errors.New("model must return assistant message")
	}
	tools, ids := map[string]bool{}, map[string]bool{}
	for _, t := range s.Tools {
		tools[t.Name] = true
	}
	for _, msg := range s.Messages {
		for _, c := range msg.ToolCalls {
			ids[c.ID] = true
		}
	}
	for _, c := range m.ToolCalls {
		if ids[c.ID] || !tools[c.Name] {
			return fmt.Errorf("invalid tool call %s: duplicate ID or unregistered name", c.ID)
		}
		ids[c.ID] = true
	}
	return nil
}
