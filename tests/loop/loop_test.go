package loop_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
)

type loop struct {
	info pi.LoopInfo
	next func(context.Context, pi.LoopView) (pi.Command, error)
}

func (l loop) Info() pi.LoopInfo                                         { return l.info }
func (l loop) Next(c context.Context, v pi.LoopView) (pi.Command, error) { return l.next(c, v) }
func strategy(next func(context.Context, pi.LoopView) (pi.Command, error)) pi.Loop {
	return loop{info: pi.LoopInfo{Name: "test", Version: "1"}, next: next}
}
func newRuntime(t *testing.T, c pi.Config) *pi.Runtime {
	t.Helper()
	r, e := pi.New(c)
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func textModel(_ context.Context, _ pi.ModelRequest, _ func(string)) (pi.Message, error) {
	return pi.Message{Role: pi.RoleAssistant, Content: "candidate"}, nil
}
func request(id string) pi.Request {
	return pi.Request{ID: id, Scope: pi.Scope{TenantID: "tenant"}, Messages: []pi.Message{{Role: pi.RoleUser, Content: "question"}}}
}

func TestCustomOrderContextAndPlainTextContinuation(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	var order []string
	plans := 0
	l := strategy(func(_ context.Context, v pi.LoopView) (pi.Command, error) {
		plans++
		h := v.Snapshot.Loop.History
		switch len(h) {
		case 0:
			return pi.Command{StepID: "retrieve", Kind: pi.StepCustom, Name: "lookup", Version: "1", State: json.RawMessage(`{"phase":"model"}`)}, nil
		case 1:
			if string(v.Snapshot.Loop.State) != `{"phase":"model"}` {
				t.Fatal("state not committed")
			}
			return pi.Command{StepID: "draft", Kind: pi.StepModel}, nil
		case 2:
			return pi.Command{StepID: "review", Kind: pi.StepCustom, Name: "review", Version: "1"}, nil
		default:
			return pi.Command{StepID: "finish", Kind: pi.StepComplete, Output: json.RawMessage(`{"accepted":true}`)}, nil
		}
	})
	r := newRuntime(t, pi.Config{Store: store, Loop: l, Model: pi.ModelFunc(func(_ context.Context, req pi.ModelRequest, _ func(string)) (pi.Message, error) {
		order = append(order, "model")
		if req.Instructions != "fact=42" {
			t.Fatal(req.Instructions)
		}
		return pi.Message{Role: pi.RoleAssistant, Content: "intermediate"}, nil
	}), ContextBuilder: builder{}, Steps: []pi.StepBinding{
		{Name: "lookup", Version: "1", Executor: pi.StepExecutorFunc(func(_ context.Context, c pi.StepContext) (pi.StepResult, error) {
			order = append(order, "lookup")
			if c.Scope.TenantID != "tenant" || c.Command.StepID != "retrieve" {
				t.Fatal(c)
			}
			return pi.StepResult{Output: json.RawMessage(`{"fact":42}`)}, nil
		})},
		{Name: "review", Version: "1", Executor: pi.StepExecutorFunc(func(context.Context, pi.StepContext) (pi.StepResult, error) {
			order = append(order, "review")
			return pi.StepResult{}, nil
		})},
	}})
	s, e := r.Run(ctx, request("order"))
	if e != nil || s.Status != pi.RunCompleted || plans != 4 || s.Turns != 1 || len(s.Loop.History) != 4 {
		t.Fatalf("%+v %v plans=%d", s, e, plans)
	}
	if !reflect.DeepEqual(order, []string{"lookup", "model", "review"}) || string(s.Loop.Result) != `{"accepted":true}` {
		t.Fatalf("%v %+v", order, s.Loop)
	}
	s.Loop.History[0].Result.Output[0] = 'X'
	loaded, _ := store.Load(ctx, s.Scope, s.ID)
	if !json.Valid(loaded.Loop.History[0].Result.Output) {
		t.Fatal("loop history alias")
	}
	events, _ := (pi.Journal{Store: store}).Replay(ctx, s.Scope, s.ID, 0, 100)
	found := false
	for _, event := range events.Events {
		if event.Type == pi.EventStepCompleted && event.StepID == "review" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing durable step event")
	}
}

type builder struct{}

func (builder) Build(ctx context.Context, in pi.ContextInput) (pi.PreparedContext, error) {
	if in.Loop == nil || len(in.Loop.History) != 1 {
		return pi.PreparedContext{}, errors.New("missing loop context")
	}
	var record struct {
		Fact int `json:"fact"`
	}
	if err := json.Unmarshal(in.Loop.History[0].Result.Output, &record); err != nil {
		return pi.PreparedContext{}, err
	}
	in.Request.Instructions = fmt.Sprintf("fact=%d", record.Fact)
	return (pi.DefaultContextBuilder{}).Build(ctx, in)
}

type failResultStore struct {
	pi.StateStore
	fail bool
}

var diskError = errors.New("disk error")

func (s *failResultStore) Save(ctx context.Context, v pi.Snapshot, rev uint64, lease string) error {
	if s.fail && v.Loop != nil && len(v.Loop.History) > 0 && v.Loop.History[len(v.Loop.History)-1].Command.Kind == pi.StepCustom {
		s.fail = false
		return diskError
	}
	return s.StateStore.Save(ctx, v, rev, lease)
}
func customStrategy(recovery pi.Recovery) pi.Loop {
	return strategy(func(_ context.Context, v pi.LoopView) (pi.Command, error) {
		if len(v.Snapshot.Loop.History) == 0 {
			return pi.Command{StepID: "effect", Kind: pi.StepCustom, Name: "effect", Version: "1", Recovery: recovery}, nil
		}
		return pi.Command{StepID: "end", Kind: pi.StepComplete}, nil
	})
}
func TestUnknownCustomStepRecovery(t *testing.T) {
	for _, mode := range []pi.Recovery{pi.Suspend, pi.Retry, pi.Resolve} {
		t.Run(string(mode), func(t *testing.T) {
			ctx := context.Background()
			store := &failResultStore{StateStore: memory.New(), fail: true}
			executions, resolutions := 0, 0
			cfg := pi.Config{Store: store, Model: pi.ModelFunc(textModel), Loop: customStrategy(mode), Steps: []pi.StepBinding{{Name: "effect", Version: "1", Executor: pi.StepExecutorFunc(func(context.Context, pi.StepContext) (pi.StepResult, error) {
				executions++
				return pi.StepResult{Output: json.RawMessage(`{"created":true}`)}, nil
			}), Resolver: pi.StepExecutorFunc(func(_ context.Context, c pi.StepContext) (pi.StepResult, error) {
				resolutions++
				if c.Command.StepID != "effect" {
					t.Fatal(c)
				}
				return pi.StepResult{Output: json.RawMessage(`{"created":true}`)}, nil
			})}}}
			r := newRuntime(t, cfg)
			s, e := r.Run(ctx, request("recover"))
			if !errors.Is(e, diskError) || executions != 1 || s.Loop.Pending.Status != pi.StepRunning || len(s.Loop.History) != 0 {
				t.Fatalf("%+v %v executions=%d", s, e, executions)
			}
			r = newRuntime(t, cfg)
			s, e = r.Resume(ctx, s.Scope, s.ID)
			if mode == pi.Suspend {
				if !errors.Is(e, pi.ErrSuspended) || s.Status != pi.RunSuspended || executions != 1 {
					t.Fatalf("%+v %v", s, e)
				}
			} else {
				if e != nil || s.Status != pi.RunCompleted {
					t.Fatalf("%+v %v", s, e)
				}
				if mode == pi.Retry && executions != 2 || mode == pi.Resolve && (executions != 1 || resolutions != 1) {
					t.Fatalf("executions=%d resolutions=%d", executions, resolutions)
				}
			}
		})
	}
}

func TestYieldResumeVersionAndNoReplanning(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	plans := 0
	l := strategy(func(_ context.Context, v pi.LoopView) (pi.Command, error) {
		plans++
		if len(v.Snapshot.Loop.History) == 0 {
			return pi.Command{StepID: "pause", Kind: pi.StepYield, State: json.RawMessage(`{"ready":true}`)}, nil
		}
		return pi.Command{StepID: "done", Kind: pi.StepComplete}, nil
	})
	cfg := pi.Config{Store: store, Model: pi.ModelFunc(textModel), Loop: l}
	r := newRuntime(t, cfg)
	s, e := r.Run(ctx, request("yield"))
	if e != nil || s.Status != pi.RunInterrupted || plans != 1 {
		t.Fatalf("%+v %v", s, e)
	}
	cfg.Loop = loop{info: pi.LoopInfo{Name: "test", Version: "2"}, next: l.(loop).next}
	wrong := newRuntime(t, cfg)
	if _, e = wrong.Resume(ctx, s.Scope, s.ID); !errors.Is(e, pi.ErrUnsupported) {
		t.Fatal(e)
	}
	loaded, _ := store.Load(ctx, s.Scope, s.ID)
	if loaded.Revision != s.Revision {
		t.Fatal("wrong loop mutated run")
	}
	s, e = r.Resume(ctx, s.Scope, s.ID)
	if e != nil || s.Status != pi.RunCompleted || plans != 2 {
		t.Fatalf("%+v %v", s, e)
	}
}

func TestGuards(t *testing.T) {
	t.Run("serialized_state_limit", func(t *testing.T) {
		r := newRuntime(t, pi.Config{Store: memory.New(), Model: pi.ModelFunc(textModel)})
		req := request("escaped-state")
		req.LoopState = json.RawMessage(`"` + strings.Repeat("<", pi.MaxLoopStateBytes/2) + `"`)
		if len(req.LoopState) >= pi.MaxLoopStateBytes {
			t.Fatal("fixture is not below the raw limit")
		}
		if _, err := r.Run(context.Background(), req); !errors.Is(err, pi.ErrInvalidInput) {
			t.Fatal(err)
		}
	})
	for _, tc := range []struct {
		name  string
		cmd   pi.Command
		tools bool
		want  error
	}{
		{"missing_binding", pi.Command{StepID: "a", Kind: pi.StepCustom, Name: "missing", Version: "1"}, false, pi.ErrUnsupported},
		{"bad_json", pi.Command{StepID: "a", Kind: pi.StepYield, State: json.RawMessage(`{`)}, false, pi.ErrInvalidInput},
		{"unknown_kind", pi.Command{StepID: "a", Kind: "unsafe"}, false, pi.ErrInvalidInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRuntime(t, pi.Config{Store: memory.New(), Model: pi.ModelFunc(textModel), Loop: strategy(func(context.Context, pi.LoopView) (pi.Command, error) { return tc.cmd, nil })})
			if _, e := r.Run(context.Background(), request(tc.name)); !errors.Is(e, tc.want) {
				t.Fatal(e)
			}
		})
	}
	t.Run("step_budget", func(t *testing.T) {
		r := newRuntime(t, pi.Config{Store: memory.New(), Model: pi.ModelFunc(textModel), Loop: strategy(func(_ context.Context, v pi.LoopView) (pi.Command, error) {
			return pi.Command{StepID: fmt.Sprint(len(v.Snapshot.Loop.History)), Kind: pi.StepTools}, nil
		})})
		req := request("limit")
		req.MaxSteps = 2
		s, e := r.Run(context.Background(), req)
		if !errors.Is(e, pi.ErrBudget) || len(s.Loop.History) != 2 {
			t.Fatalf("%+v %v", s, e)
		}
	})
	t.Run("duplicate_id", func(t *testing.T) {
		r := newRuntime(t, pi.Config{Store: memory.New(), Model: pi.ModelFunc(textModel), Loop: strategy(func(context.Context, pi.LoopView) (pi.Command, error) {
			return pi.Command{StepID: "same", Kind: pi.StepTools}, nil
		})})
		if _, e := r.Run(context.Background(), request("duplicate")); !errors.Is(e, pi.ErrConflict) {
			t.Fatal(e)
		}
	})
}

func TestModelCannotSkipPendingToolsAndToolPolicyStillApplies(t *testing.T) {
	for _, skip := range []bool{false, true} {
		t.Run(fmt.Sprint(skip), func(t *testing.T) {
			executions := 0
			store := memory.New()
			l := strategy(func(_ context.Context, v pi.LoopView) (pi.Command, error) {
				if len(v.Snapshot.Loop.History) == 0 {
					return pi.Command{StepID: "model", Kind: pi.StepModel}, nil
				}
				if skip {
					return pi.Command{StepID: "illegal-model", Kind: pi.StepModel}, nil
				}
				return pi.Command{StepID: "tools", Kind: pi.StepTools}, nil
			})
			model := pi.ModelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
				return pi.Message{Role: pi.RoleAssistant, ToolCalls: []pi.ToolCall{{ID: "call", Name: "write", Arguments: json.RawMessage(`{}`)}}}, nil
			})
			r := newRuntime(t, pi.Config{Store: store, Model: model, Loop: l, Policy: pi.PolicyFunc(func(context.Context, pi.ToolContext) error { return pi.ErrPermission }), Executor: pi.ToolExecutorFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) {
				executions++
				return pi.ToolResult{}, nil
			})})
			req := request("guard")
			req.Tools = []pi.Tool{{Name: "write", Parameters: json.RawMessage(`{"type":"object"}`)}}
			_, e := r.Run(context.Background(), req)
			if executions != 0 {
				t.Fatal("tool bypassed policy")
			}
			want := pi.ErrPermission
			if skip {
				want = pi.ErrInvalidState
			}
			if !errors.Is(e, want) {
				t.Fatal(e)
			}
		})
	}
}

func TestPreparedModelRequestResumesWithoutReplanning(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	plans, calls := 0, 0
	modelError := errors.New("model unavailable")
	l := strategy(func(_ context.Context, v pi.LoopView) (pi.Command, error) {
		plans++
		if len(v.Snapshot.Loop.History) == 0 {
			return pi.Command{StepID: "model", Kind: pi.StepModel}, nil
		}
		return pi.Command{StepID: "end", Kind: pi.StepComplete}, nil
	})
	model := pi.ModelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
		calls++
		if calls == 1 {
			return pi.Message{}, modelError
		}
		return pi.Message{Role: pi.RoleAssistant, Content: "ok"}, nil
	})
	cfg := pi.Config{Store: store, Loop: l, Model: model}
	r := newRuntime(t, cfg)
	s, e := r.Run(ctx, request("model-resume"))
	if !errors.Is(e, modelError) || s.Prepared == nil || plans != 1 {
		t.Fatalf("%+v %v plans=%d", s, e, plans)
	}
	fingerprint := s.Prepared.Fingerprint
	r = newRuntime(t, cfg)
	s, e = r.Resume(ctx, s.Scope, s.ID)
	if e != nil || plans != 2 || calls != 2 || s.ContextHistory[0].Fingerprint != fingerprint {
		t.Fatalf("%+v %v plans=%d calls=%d", s, e, plans, calls)
	}
}

func TestLoopStateIsolationAndVersionMigration(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	l := strategy(func(_ context.Context, v pi.LoopView) (pi.Command, error) {
		v.Snapshot.Scope.TenantID = "injected"
		v.Snapshot.Loop.State[0] = 'X'
		return pi.Command{StepID: "end", Kind: pi.StepComplete, Output: json.RawMessage(`{"ok":true}`)}, nil
	})
	r := newRuntime(t, pi.Config{Store: store, Loop: l})
	req := request("isolated")
	req.LoopState = json.RawMessage(`{"phase":1}`)
	s, e := r.Run(ctx, req)
	if e != nil || s.Scope.TenantID != "tenant" || !json.Valid(s.Loop.State) {
		t.Fatalf("%+v %v", s, e)
	}
	legacy := pi.Snapshot{Version: 6, ID: "legacy", Status: pi.RunReady, MaxTurns: 3, Messages: []pi.Message{{Role: pi.RoleUser, Content: "hello"}}}
	upgraded, e := pi.UpgradeSnapshot(legacy)
	if e != nil || upgraded.Version != 7 || upgraded.Loop != nil {
		t.Fatalf("%+v %v", upgraded, e)
	}
	legacy.Loop = &pi.LoopCheckpoint{Info: pi.DefaultLoop{}.Info(), MaxSteps: pi.DefaultMaxSteps}
	if _, e = pi.UpgradeSnapshot(legacy); e == nil {
		t.Fatal("new loop fields accepted in legacy envelope")
	}
	legacy.Loop = nil
	if e = store.Create(ctx, legacy); e != nil {
		t.Fatal(e)
	}
	def := newRuntime(t, pi.Config{Store: store, Model: pi.ModelFunc(textModel)})
	s, e = def.Resume(ctx, legacy.Scope, legacy.ID)
	if e != nil || s.Loop.Info != (pi.DefaultLoop{}).Info() || s.Status != pi.RunCompleted {
		t.Fatalf("%+v %v", s, e)
	}
}

func TestLegacyPreparedRequestKeepsFingerprint(t *testing.T) {
	ctx := context.Background()
	source := memory.New()
	unavailable := errors.New("provider down")
	r := newRuntime(t, pi.Config{Store: source, Model: pi.ModelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
		return pi.Message{}, unavailable
	})})
	old, e := r.Run(ctx, request("old-prepared"))
	if !errors.Is(e, unavailable) || old.Prepared == nil {
		t.Fatal(e)
	}
	old.Version = 6
	// v6 saved the first prepared request while the Run could still be ready.
	old.Status = pi.RunReady
	old.Loop = nil
	old.Journal = nil
	old.Revision = 0
	old.Prepared.Request.StepID = ""
	encoded, e := json.Marshal(old.Prepared.Request)
	if e != nil {
		t.Fatal(e)
	}
	hash := sha256.Sum256(encoded)
	old.Prepared.Fingerprint = hex.EncodeToString(hash[:])
	fingerprint := old.Prepared.Fingerprint
	store := memory.New()
	if e = store.Create(ctx, old); e != nil {
		t.Fatal(e)
	}
	r = newRuntime(t, pi.Config{Store: store, Model: pi.ModelFunc(func(_ context.Context, req pi.ModelRequest, _ func(string)) (pi.Message, error) {
		if req.StepID != "" {
			t.Fatal("legacy request rewritten")
		}
		return pi.Message{Role: pi.RoleAssistant, Content: "resumed"}, nil
	})})
	s, e := r.Resume(ctx, old.Scope, old.ID)
	if e != nil || s.Status != pi.RunCompleted || s.ContextHistory[0].Fingerprint != fingerprint || s.Loop.History[0].Command.StepID != "model-1" {
		t.Fatalf("%+v %v", s, e)
	}
	old.Prepared.Request.StepID = "new-field"
	if _, e = pi.UpgradeSnapshot(old); e == nil {
		t.Fatal("new request field accepted in v6")
	}
}

func TestCommittedPlanIsResumedWithoutDecisionReplay(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	plans, effects := 0, 0
	deliveryError := errors.New("event sink down")
	l := strategy(func(_ context.Context, v pi.LoopView) (pi.Command, error) {
		plans++
		if len(v.Snapshot.Loop.History) == 0 {
			return pi.Command{StepID: "step", Kind: pi.StepCustom, Name: "step", Version: "1"}, nil
		}
		return pi.Command{StepID: "end", Kind: pi.StepComplete}, nil
	})
	cfg := pi.Config{Store: store, Loop: l, Steps: []pi.StepBinding{{Name: "step", Version: "1", Executor: pi.StepExecutorFunc(func(context.Context, pi.StepContext) (pi.StepResult, error) { effects++; return pi.StepResult{}, nil })}}, DurableEvents: pi.DurableEventSinkFunc(func(_ context.Context, e pi.DurableEvent) error {
		if e.Type == pi.EventStepPlanned {
			return deliveryError
		}
		return nil
	})}
	r := newRuntime(t, cfg)
	s, e := r.Run(ctx, request("plan"))
	if !errors.Is(e, deliveryError) || plans != 1 || effects != 0 || s.Loop.Pending.Status != pi.StepPending {
		t.Fatalf("%+v %v plans=%d effects=%d", s, e, plans, effects)
	}
	cfg.DurableEvents = nil
	r = newRuntime(t, cfg)
	s, e = r.Resume(ctx, s.Scope, s.ID)
	if e != nil || plans != 2 || effects != 1 || s.Status != pi.RunCompleted {
		t.Fatalf("%+v %v plans=%d effects=%d", s, e, plans, effects)
	}
}

func TestQueuedInputPreservesLoopState(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	sessions, _ := pi.NewSessions(store)
	scope := pi.Scope{TenantID: "tenant"}
	if _, e := sessions.Create(ctx, scope, "session"); e != nil {
		t.Fatal(e)
	}
	req := request("queued")
	req.LoopState = json.RawMessage(`{"phase":"initial"}`)
	req.MaxSteps = 3
	if e := sessions.Enqueue(ctx, scope, "session", "main", "input", req); e != nil {
		t.Fatal(e)
	}
	req.LoopState[0] = 'X'
	l := strategy(func(_ context.Context, v pi.LoopView) (pi.Command, error) {
		if string(v.Snapshot.Loop.State) != `{"phase":"initial"}` || v.Snapshot.Loop.MaxSteps != 3 {
			t.Fatal("queue lost initial configuration")
		}
		return pi.Command{StepID: "done", Kind: pi.StepComplete}, nil
	})
	r := newRuntime(t, pi.Config{Store: store, Loop: l})
	s, e := r.RunNext(ctx, scope, "session", "main")
	if e != nil || s.Status != pi.RunCompleted {
		t.Fatalf("%+v %v", s, e)
	}
	session, e := sessions.Load(ctx, scope, "session")
	if e != nil || session.Branches["main"].ActiveRun != "" || session.Inputs[0].Status != pi.InputConsumed {
		t.Fatalf("%+v %v", session, e)
	}
}

func TestModelTurnBudgetRetainsErrorCategory(t *testing.T) {
	l := strategy(func(_ context.Context, v pi.LoopView) (pi.Command, error) {
		return pi.Command{StepID: fmt.Sprintf("model-%d", v.Snapshot.Turns+1), Kind: pi.StepModel}, nil
	})
	r := newRuntime(t, pi.Config{Store: memory.New(), Model: pi.ModelFunc(textModel), Loop: l})
	req := request("turn-budget")
	req.MaxTurns = 1
	_, err := r.Run(context.Background(), req)
	var detail *pi.RuntimeError
	if !errors.Is(err, pi.ErrBudget) || !errors.As(err, &detail) || detail.Kind != pi.KindBudget {
		t.Fatal(err)
	}
}
